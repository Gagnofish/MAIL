package main

import (
	"slices"
	"time"

	"github.com/emersion/go-imap/v2"
)

// Keep the current page and its neighbors in this authenticated connection
// only. Search results and manual/background refresh always consult iCloud.
func (q request) paging() bool {
	return q.Op == "list" && q.Page && q.Validity != 0 && !q.filtered() && q.Offset%pageSize == 0
}

func (m *mailbox) recentPage(q request) bool {
	return len(m.folders) > 0 && m.selected(q) && time.Now().Before(m.cache.page.until)
}

// A slow preview on the independent reader must not hold up an explicit
// request for an uncached page. Only reuse the current selection. Finish
// outstanding flag changes and primary work before issuing a sequence FETCH.
func (m *mailbox) pageDuringPreview(q request) bool {
	if m.warmSource == nil || m.warmSource == m || m.pending == nil || m.warmed == nil ||
		m.direct != nil || m.afterTask != nil || m.tail != nil || m.applyFolders != nil ||
		len(m.cache.structures) != 0 || !m.recentPage(q) {
		return false
	}
	m.reconcileSeen()
	return len(m.acknowledgements) == 0
}

func listOptions(full bool) *imap.FetchOptions {
	opt := &imap.FetchOptions{UID: true, Flags: true, RFC822Size: full, Envelope: full, InternalDate: full}
	if full {
		opt.BodyStructure = &imap.FetchItemBodyStructure{Extended: true}
	}
	return opt
}

func newPage(next imap.UID, total, offset uint32, rows []summary) summaryPage {
	p := summaryPage{next: next, total: total, offset: offset, until: time.Now().Add(60 * time.Second), messages: rows, rows: make(map[uint32]summary, len(rows))}
	for _, row := range rows {
		p.rows[row.UID] = row
	}
	return p
}

func (c *readingCache) keepPage(p summaryPage) {
	if p.offset >= p.total || len(p.messages) != int(min(pageSize, p.total-p.offset)) || len(p.rows) != len(p.messages) {
		return
	}
	// An in-flight helper belongs to the visible page only. Never
	// restore an old job after moving to another page and back.
	p.helperPeek = nil
	pages := []summaryPage{p}
	for _, old := range c.pages {
		if old.offset != p.offset && old.total == p.total && old.next == p.next && time.Now().Before(old.until) && len(pages) < 3 {
			pages = append(pages, old)
		}
	}
	c.pages = pages
}

func (c *readingCache) updateFlag(uid uint32, flag string, value bool) {
	if c.page.partial {
		updatePageFlag(c.page, uid, flag, value)
	}
	for _, p := range c.pages {
		updatePageFlag(p, uid, flag, value)
	}
}
func updatePageFlag(p summaryPage, uid uint32, flag string, value bool) {
	if _, ok := p.rows[uid]; !ok {
		return
	}
	for i := range p.messages {
		row := &p.messages[i]
		if row.UID != uid {
			continue
		}
		if flag == "read" {
			row.Unread = !value
		} else {
			row.Starred = value
		}
		p.rows[uid] = *row
		return
	}
}

func (m *mailbox) pageFor(q request) (summaryPage, bool) {
	cur := m.c.Mailbox()
	if cur == nil || cur.Name != q.Folder || q.Folder != m.cache.folder || q.Validity == 0 || q.Validity != m.cache.validity {
		return summaryPage{}, false
	}
	for _, p := range m.cache.pages {
		if p.offset == q.Offset && p.total == cur.NumMessages && time.Now().Before(p.until) {
			return p, true
		}
	}
	return summaryPage{}, false
}

// A UID SEARCH identifies the matching messages but returns no flags. While
// it runs, check at most one recent first page with a disjoint response type.
// Only a complete server-confirmed snapshot can supply immutable fields or
// restore the unfiltered page. Never retain the query or its result set.
func (m *mailbox) searchWithPage(q request, criteria *imap.SearchCriteria, reuse bool) ([]imap.UID, summaryPage, error) {
	search := m.c.UIDSearch(criteria, nil)
	var checked summaryPage
	if reuse && q.Offset == 0 {
		if p, ok := m.pageFor(q); ok && !p.partial && p.next != 0 && p.total != 0 &&
			len(p.messages) == len(p.rows) && len(p.rows) == int(min(pageSize, p.total)) {
			var ids imap.UIDSet
			for _, row := range p.messages {
				ids.AddNum(imap.UID(row.UID))
			}
			flags, err := collectFlags(m.c.Fetch(ids, listOptions(false)))
			if err == nil && m.validSnapshot(p, flags) && time.Now().Before(p.until) {
				checked = newPage(p.next, p.total, 0, decodeRows(flags, p, true))
				checked.until = p.until
			}
		}
	}
	result, err := search.Wait()
	if err != nil {
		return nil, summaryPage{}, err
	}
	ids := result.AllUIDs()
	if len(checked.messages) > 0 {
		// SEARCH may finish after the flag reply. Any newer or replaced
		// UID in this range disproves the snapshot, including on Back.
		oldest := checked.messages[len(checked.messages)-1].UID
		for _, uid := range ids[max(0, len(ids)-int(pageSize)):] {
			if _, ok := checked.rows[uint32(uid)]; !ok && (uint32(uid) >= oldest || checked.total <= pageSize) {
				return ids, summaryPage{}, nil
			}
		}
	}
	return ids, checked, nil
}

func (p summaryPage) matching(ids []imap.UID) []summary {
	if len(p.rows) == 0 || len(ids) == 0 {
		return nil
	}
	rows := make([]summary, len(ids))
	for i, uid := range ids {
		row, ok := p.rows[uint32(uid)]
		if !ok || i > 0 && ids[i-1] >= uid {
			return nil
		}
		rows[len(ids)-1-i] = row
	}
	return rows
}

// A search spanning older pages does a later full FETCH. Its flags win
// over the pipelined flag check for any UID shared with the first page.
func (p summaryPage) reconcileRows(rows []summary) {
	for _, row := range rows {
		if _, ok := p.rows[row.UID]; ok {
			p.rows[row.UID] = row
		}
	}
	for i, row := range p.messages {
		p.messages[i] = p.rows[row.UID]
	}
}

func (m *mailbox) cachedPage(q request) (response, bool) {
	m.mergeStructures()
	p, ok := m.pageFor(q)
	if !ok {
		return response{}, false
	}
	box, err := m.selectFolder(q.Folder, false)
	if err != nil || box.UIDValidity != q.Validity || box.NumMessages != p.total {
		return response{}, false
	}
	// A later expansion can publish folders or paperclips after a
	// foreground PEEK has started. Returning the exact same snapshot
	// must preserve that job and must not start a second warm batch.
	visible := m.cache.page.messages
	same := len(visible) != 0 && len(visible) == len(p.messages) && &visible[0] == &p.messages[0]
	if !same {
		m.cache.page = p
		m.cache.keepPage(p)
	}
	r := m.listResponse(box, p.total)
	r.Messages = slices.Clone(p.messages)
	r.Cached = true
	r.Partial = q.Offset == 0 && (len(m.cache.structures) > 0 || m.applyFolders != nil)
	if !same {
		m.activate(r.Messages, false)
	}
	return r, true
}

// One speculative metadata FETCH at most. Never change the selected folder,
// replace the visible page's section plans, set Seen or fetch external images.
func (m *mailbox) prefetchPage(q request) bool {
	if !m.idle() {
		return false
	}
	p := m.cache.page
	if q.filtered() || q.Offset != p.offset+pageSize || q.Offset >= p.total || !time.Now().Before(p.until) {
		return true
	}
	if next, ok := m.pageFor(q); ok {
		if q.Background && m.cacheableFolder(q.Folder) {
			m.warm(next.messages[:min(3, len(next.messages))])
		}
		return true
	}
	current := q
	current.Offset = p.offset
	if _, ok := m.pageFor(current); !ok {
		return true
	}
	end := p.total - q.Offset
	var set imap.SeqSet
	set.AddRange(end-min(end, pageSize)+1, end)
	cmd := m.c.Fetch(set, listOptions(true))
	var candidate summaryPage
	m.pending = m.background(func() error {
		items, err := cmd.Collect()
		if err == nil {
			candidate = newPage(p.next, p.total, q.Offset, decodeRows(items, summaryPage{}, false))
		}
		return err
	})
	m.afterTask = func() {
		if _, ok := m.pageFor(current); ok && candidate.total == p.total {
			m.cache.keepPage(candidate)
		}
	}
	return true
}
