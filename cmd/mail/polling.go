package main

import (
	"context"
	"slices"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// Only an automatic first-page recheck of the same open inbox is eligible.
// Manual refresh, searches and old clients always take the full SELECT path.
func (q request) inboxPoll() bool {
	return q.Op == "list" && q.Background && q.Validity != 0 && q.Folder == "INBOX" &&
		!q.Quick && !q.Page && !q.Reset && q.Offset == 0 && !q.filtered()
}

// An explicit FLAGS () means unread and unflagged. A missing FLAGS item
// means nothing at all. Collect() represents both as a nil slice. Keep
// track of item presence before accepting a lightweight refresh, and drain
// the command on every path so the next FETCH can restore a full snapshot.
func collectFlags(cmd *imapclient.FetchCommand) ([]*imapclient.FetchMessageBuffer, error) {
	var rows []*imapclient.FetchMessageBuffer
	for msg := cmd.Next(); msg != nil; msg = cmd.Next() {
		row := &imapclient.FetchMessageBuffer{SeqNum: msg.SeqNum}
		var seenFlags bool
		for item := msg.Next(); item != nil; item = msg.Next() {
			switch d := item.(type) {
			case imapclient.FetchItemDataUID:
				row.UID = d.UID
			case imapclient.FetchItemDataFlags:
				row.Flags, seenFlags = d.Flags, true
			}
		}
		if !seenFlags || row.UID == 0 || len(rows) >= int(pageSize) {
			return nil, cmd.Close()
		}
		rows = append(rows, row)
	}
	return rows, cmd.Close()
}

// Reuse the envelope only if every UID still occupies its original position.
// A removal followed by a delivery can leave the total unchanged. A duplicate
// or unsolicited reply must not count in place of a missing flag update.
func (m *mailbox) validSnapshot(p summaryPage, items []*imapclient.FetchMessageBuffer) bool {
	cur := m.c.Mailbox()
	if cur == nil || cur.Name != m.cache.folder || cur.NumMessages != p.total ||
		p.partial || p.next == 0 || p.total <= p.offset ||
		len(items) != len(p.messages) || len(items) != len(p.rows) || len(items) != int(min(p.total-p.offset, pageSize)) {
		return false
	}
	var found [pageSize]bool
	for _, item := range items {
		i := p.total - p.offset - item.SeqNum
		if i >= uint32(len(p.messages)) || found[i] || p.messages[i].UID != uint32(item.UID) {
			return false
		}
		found[i] = true
	}
	return true
}

func (m *mailbox) applySeen(rows []summary) {
	for _, row := range rows {
		if b := m.cache.find(row.UID); b != nil {
			b.claim = nil
			b.seen = !row.Unread
		}
	}
}

// Only called by the window owner after reacquiring its lock.
func (a *app) recheckBox(m *mailbox, c credential) string {
	saved, err := a.vault.load()
	if err == nil && saved.email == c.email && saved.version == c.version {
		return ""
	}
	if a.box == m {
		a.disconnect()
	}
	if err != nil {
		return "vault"
	}
	return "changed"
}

// Run NOOP and a bounded UID flag refresh together on the selected connection.
// No sequence number commands or overlapping FETCH sets while this is in
// progress. A cached click can show the message and queue its Seen receipt
// without waiting for either server response. Caller holds the window lock.
func (a *app) pollInbox(ctx context.Context, m *mailbox, c credential, q request) (response, bool) {
	busy := response{Warning: "busy"}
	if !m.selected(q) {
		return response{}, false
	}
	if !m.idle() {
		return busy, true
	}
	p := m.cache.page
	if p.partial || p.offset != 0 || p.next == 0 || p.total == 0 || len(m.folders) == 0 ||
		len(p.rows) != int(min(pageSize, p.total)) || len(p.rows) != len(p.messages) ||
		time.Since(m.cache.selectedAt) > 5*time.Minute {
		return response{}, false
	}
	var ids imap.UIDSet
	for _, row := range p.messages {
		if row.UID == 0 {
			return response{}, false
		}
		ids.AddNum(imap.UID(row.UID))
	}
	var items []*imapclient.FetchMessageBuffer
	task := m.background(func() error {
		noop := m.c.Noop()
		var err error
		items, err = collectFlags(m.c.Fetch(ids, listOptions(false)))
		if e := noop.Wait(); e != nil {
			return e
		}
		return err
	})
	m.pending = task
	selection, receipt := a.reads.stop, a.receipt
	a.Unlock()
	select {
	case <-ctx.Done():
	case <-task.done:
	}
	a.Lock()
	if ctx.Err() != nil {
		return fail("cancel"), true
	}
	if code := a.recheckBox(m, c); code != "" {
		return fail(code), true
	}
	if a.box != m || m.pending != task {
		return busy, true
	}
	m.pending = nil
	// A later selection or mutation owns its flags. Never overwrite a Seen
	// queued behind our older snapshot, even if the STORE already succeeded.
	if a.receipt != receipt || m.cache.page.until != p.until || len(m.acknowledgements) != 0 {
		return busy, true
	}
	if selection != a.reads.stop {
		// Reopening an already-read, cached letter does not change flags.
		b := m.cache.find(a.reads.uid)
		if b == nil || !b.seen || m.cache.page.helperPeek != p.helperPeek {
			return busy, true
		}
	}
	if task.err != nil || !m.validSnapshot(p, items) {
		return response{}, false
	}
	box, err := m.selectFolder(q.Folder, false)
	if err != nil || box.UIDValidity != q.Validity || box.NumMessages != p.total {
		return response{}, false
	}
	r := m.listResponse(box, p.total)
	r.Messages = decodeRows(items, p, true)
	m.cache.page = newPage(p.next, p.total, 0, slices.Clone(r.Messages))
	m.cache.page.helperPeek = p.helperPeek
	m.cache.keepPage(m.cache.page)
	// These are the same UIDs in the same positions. A flags-only response
	// must not restart body prefetch, discard a helper read, or renew the
	// current page's background transfer allowance on every tab switch.
	m.applySeen(r.Messages)
	return r, true
}
