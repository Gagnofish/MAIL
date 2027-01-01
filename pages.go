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
	m.cache.page = p
	m.cache.keepPage(p)
	r := m.listResponse(box, p.total)
	r.Messages = slices.Clone(p.messages)
	r.Cached = true
	r.Partial = q.Offset == 0 && (len(m.cache.structures) > 0 || m.applyFolders != nil)
	m.activate(r.Messages, false)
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
