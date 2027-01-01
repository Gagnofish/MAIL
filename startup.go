package main

import (
	"errors"
	"slices"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

const (
	firstRows   uint32 = 10
	aheadBudget int64  = 2 << 20
)

func sequence(first, last uint32) imap.SeqSet {
	var set imap.SeqSet
	set.AddRange(first, last)
	return set
}

type inboxTail struct {
	task *imapTask
	rows []summary
}

// The newest ten and the remaining rows use disjoint sequence numbers.
// Issue both before waiting for the first result, so opening a message or
// sending a Seen receipt can never delay the request for rows 11 to 30.
func (m *mailbox) firstScreen(box *imap.SelectData) (response, error) {
	total := box.NumMessages
	count := min(firstRows, total)
	options := listOptions(true)
	options.BodyStructure = nil
	head := m.c.Fetch(sequence(total-count+1, total), options)
	if total > count {
		rest := m.c.Fetch(sequence(total-min(pageSize, total)+1, total-count), listOptions(true))
		tail := &inboxTail{}
		tail.task = m.background(func() error {
			items, err := rest.Collect()
			if err == nil {
				tail.rows = decodeRows(items, summaryPage{}, false)
			}
			return err
		})
		m.tail = tail
	}
	items, err := head.Collect()
	var status *imap.Error
	if err != nil && !errors.As(err, &status) {
		return response{}, err
	}
	rows := decodeRows(items, summaryPage{}, false)
	if err != nil || len(rows) != int(count) {
		// A malformed envelope or changed range needs a fresh selection.
		m.finish()
		return m.query(request{Op: "list", Folder: "INBOX"})
	}
	m.cache.pages = nil
	m.cache.page = newPage(box.UIDNext, total, 0, slices.Clone(rows))
	m.cache.page.partial = m.tail != nil
	if m.tail == nil {
		m.cache.keepPage(m.cache.page)
	}
	if m.tail != nil && completed(m.tail.task.done) {
		m.finishTail()
	}
	r := m.listResponse(box, total)
	r.Messages = slices.Clone(m.cache.page.messages)
	trees := m.activateRows(r.Messages, true, true)
	// A serial server must see both ranges and the newest PEEK before
	// enumerating folders. Do not block the first screen on the LIST write.
	queued := make(chan struct{})
	m.applyFolders, m.foldersDone = m.startDiscovery(queued)
	m.startStructures(rows, trees, queued)
	r.Partial = true
	return r, nil
}

func (m *mailbox) startupReady() bool {
	return m.rowsReady() && !m.structuresPending()
}

func (m *mailbox) rowsReady() bool {
	if m.foldersDone != nil {
		select {
		case <-m.foldersDone:
		default:
			return false
		}
	}
	if m.tail != nil {
		select {
		case <-m.tail.task.done:
		default:
			return false
		}
	}
	return true
}

// Only the mailbox owner merges the older rows. A changed count or an
// incomplete response must be refreshed before the page can be reused.
func (m *mailbox) finishTail() {
	tail := m.tail
	if tail == nil {
		return
	}
	m.tail = nil
	<-tail.task.done
	p := m.cache.page
	cur := m.c.Mailbox()
	if tail.task.err != nil || !p.partial || cur == nil || cur.Name != "INBOX" ||
		cur.NumMessages != p.total || len(p.messages)+len(tail.rows) != int(min(pageSize, p.total)) {
		return
	}
	rows := append(slices.Clone(p.messages), tail.rows...)
	for i := 1; i < len(rows); i++ {
		if rows[i].UID >= rows[i-1].UID {
			return
		}
	}
	m.cache.page = newPage(p.next, p.total, 0, rows)
	// Completing the initial page keeps its original head and selection.
	m.cache.page.helperPeek = p.helperPeek
	m.cache.keepPage(m.cache.page)
}

func (m *mailbox) expand(q request) response {
	if q.Folder != "INBOX" || q.Validity == 0 || q.Validity != m.cache.validity || q.Folder != m.cache.folder || q.Offset != 0 || m.cache.page.offset != 0 {
		return response{Warning: "refresh"}
	}
	if (m.tail != nil && !completed(m.tail.task.done)) || (q.Background && !m.startupReady()) {
		return response{Warning: "busy"}
	}
	if m.rowsReady() {
		m.finishDiscovery()
	} else {
		m.finishTail()
	}
	if r, ok := m.cachedPage(q); ok {
		return r
	}
	return response{Warning: "refresh"}
}

// The first PEEK asks for its own MIME trees in the same command. Other
// UIDs can be fetched immediately. Retry missing trees only once both
// PEEK commands have finished, so FETCH responses are never ambiguous.
type structureBatch struct {
	ids   imap.UIDSet
	task  *imapTask
	items []*imapclient.FetchMessageBuffer
}

func (m *mailbox) startStructures(rows []summary, trees warmTrees, foldersQueued <-chan struct{}) {
	var cold, warming imap.UIDSet
	for _, row := range rows {
		if row.parts != nil {
			continue
		}
		uid := imap.UID(row.UID)
		if slices.Contains(m.warming, uid) {
			warming.AddNum(uid)
		} else {
			cold.AddNum(uid)
		}
	}
	start := func(ids imap.UIDSet, after *imapTask) {
		if len(ids) == 0 {
			return
		}
		b := &structureBatch{ids: ids}
		b.task = m.background(func() error {
			<-foldersQueued
			if after != nil {
				<-after.done
				var missing imap.UIDSet
				uids, _ := ids.Nums()
				for _, uid := range uids {
					if item := trees[uid]; after.err == nil && item != nil && item.BodyStructure != nil {
						b.items = append(b.items, item)
					} else {
						missing.AddNum(uid)
					}
				}
				if len(missing) == 0 {
					return nil
				}
				ids = missing
			}
			items, err := m.c.Fetch(ids, &imap.FetchOptions{
				UID: true, BodyStructure: &imap.FetchItemBodyStructure{Extended: true},
			}).Collect()
			if err == nil {
				b.items = append(b.items, items...)
			}
			return err
		})
		m.cache.structures = append(m.cache.structures, b)
	}
	start(cold, nil)
	start(warming, m.pending)
}

func (m *mailbox) structureWait(uid uint32) <-chan struct{} {
	for _, b := range m.cache.structures {
		if !b.ids.Contains(imap.UID(uid)) {
			continue
		}
		if !completed(b.task.done) {
			return b.task.done
		}
		// The collector may have finished since the caller last checked.
		// Publish the plan before a new reader takes a snapshot of it.
		m.mergeStructures()
		break
	}
	return nil
}

func (m *mailbox) structureBusy(uid uint32) bool { return m.structureWait(uid) != nil }

func (m *mailbox) structuresPending() bool {
	for _, b := range m.cache.structures {
		if !completed(b.task.done) {
			return true
		}
	}
	return false
}

// Only the mailbox owner touches the live cache. Failed or absent trees
// stay unknown so that a large letter can still use selective fetching.
func (m *mailbox) mergeStructures() {
	m.cache.structures = slices.DeleteFunc(m.cache.structures, func(b *structureBatch) bool {
		if !completed(b.task.done) {
			return false
		}
		for _, item := range b.items {
			if b.ids.Contains(item.UID) {
				m.cache.setStructure(uint32(item.UID), item.BodyStructure)
			}
		}
		return true
	})
}

func (m *mailbox) finishStructures() {
	for _, b := range m.cache.structures {
		<-b.task.done
	}
	m.mergeStructures()
}

// When the user is reading, continue down the current page in small,
// bounded PEEK groups. Don't evict and re-download the same UID in a loop.
func (m *mailbox) ahead(q request) response { return m.aheadFrom(q, m) }

func (m *mailbox) aheadFrom(q request, source *mailbox) response {
	if q.Validity == 0 || m.cache.validity != q.Validity || q.Folder != m.cache.folder || !m.cacheableFolder(q.Folder) {
		return response{}
	}
	if source == nil || !m.readyForBodies() {
		return response{Warning: "busy"}
	}
	p := m.cache.page
	if p.partial || p.offset != q.Offset || len(p.messages) == 0 || !time.Now().Before(p.until) {
		return response{}
	}
	if m.cache.tried == nil {
		m.cache.tried = make(map[uint32]bool)
	}
	// Slow transfers get smaller bursts. Leave the click path some bandwidth.
	width := 4
	if m.warmDelay > 500*time.Millisecond {
		width = 2
	}
	var group []summary
	var size int64
	for _, r := range p.messages {
		if m.cache.tried[r.UID] || r.size <= 0 || r.size > 256<<10 || m.cache.find(r.UID) != nil || m.seenWait(r.UID) != nil {
			continue
		}
		if size+r.size > warmBudget || m.cache.aheadCount+r.size > aheadBudget {
			continue
		}
		group = append(group, r)
		m.cache.tried[r.UID] = true
		size += r.size
		m.cache.aheadCount += r.size
		if len(group) >= width {
			break
		}
	}
	if len(group) == 0 {
		return response{}
	}
	m.warmFrom(source, group, 256<<10)
	return response{Warning: "more", RetryMS: max(85, min(650, m.warmDelay.Milliseconds()))}
}
