package main

import (
	"errors"
	"slices"
	"time"

	"github.com/emersion/go-imap/v2"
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
	head := m.c.Fetch(sequence(total-count+1, total), listOptions(true))
	m.applyFolders, m.foldersDone = m.startDiscovery()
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
		// The normal list path also handles servers rejecting BODYSTRUCTURE.
		m.finish()
		return m.query(request{Op: "list", Folder: "INBOX"})
	}
	m.cache.pages = nil
	m.cache.page = newPage(box.UIDNext, total, 0, slices.Clone(rows))
	m.cache.page.partial = m.tail != nil
	if m.tail == nil {
		m.cache.keepPage(m.cache.page)
	}
	ready := m.startupReady()
	if ready {
		m.finishDiscovery()
	}
	r := m.listResponse(box, total)
	r.Partial = !ready || m.cache.page.partial
	r.Messages = slices.Clone(m.cache.page.messages)
	m.activate(r.Messages, true)
	return r, nil
}

func (m *mailbox) startupReady() bool {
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
	m.cache.keepPage(m.cache.page)
}

func (m *mailbox) expand(q request) response {
	if q.Folder != "INBOX" || q.Validity == 0 || q.Validity != m.cache.validity || q.Folder != m.cache.folder || q.Offset != 0 {
		return response{Warning: "refresh"}
	}
	if !m.startupReady() {
		return response{Warning: "busy"}
	}
	m.finishDiscovery()
	if r, ok := m.cachedPage(q); ok {
		return r
	}
	return response{Warning: "refresh"}
}

// When the user is reading, continue down the current page in small,
// bounded PEEK groups. Don't evict and re-download the same UID in a loop.
func (m *mailbox) ahead(q request) response {
	if q.Validity == 0 || m.cache.validity != q.Validity || q.Folder != m.cache.folder || !m.cacheableFolder(q.Folder) {
		return response{}
	}
	if !m.idle() {
		return response{Warning: "busy"}
	}
	p := m.cache.page
	if p.partial || p.offset != q.Offset || len(p.messages) == 0 || !time.Now().Before(p.until) {
		return response{}
	}
	if m.cache.tried == nil {
		m.cache.tried = make(map[uint32]bool)
	}
	var group []summary
	var size int64
	for _, r := range p.messages {
		if m.cache.tried[r.UID] || r.size <= 0 || r.size > 256<<10 || m.cache.find(r.UID) != nil {
			continue
		}
		if size+r.size > warmBudget || m.cache.aheadCount+r.size > aheadBudget {
			continue
		}
		group = append(group, r)
		m.cache.tried[r.UID] = true
		size += r.size
		m.cache.aheadCount += r.size
		if len(group) >= 4 {
			break
		}
	}
	if len(group) == 0 {
		return response{}
	}
	m.warmBodies(group, 256<<10)
	return response{Warning: "more"}
}
