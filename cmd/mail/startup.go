package main

import (
	"context"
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

// Only fold a complete, disjoint second range into the metadata query.
// A repeated or reordered UID must never overlap the first PEEK.
func (tail *inboxTail) follows(oldest uint32, total uint32) bool {
	if tail.task.err != nil || total <= firstRows || len(tail.rows) != int(min(total, pageSize)-firstRows) {
		return false
	}
	for _, row := range tail.rows {
		if row.UID == 0 || row.UID >= oldest {
			return false
		}
		oldest = row.UID
	}
	return true
}

// The newest ten and the remaining rows use disjoint sequence numbers.
// Issue both before waiting for the first result, so opening a message or
// sending a Seen receipt can never delay the request for rows 11 to 30.
func (m *mailbox) firstScreen(box *imap.SelectData) (response, error) {
	total := box.NumMessages
	count := min(firstRows, total)
	options := listOptions(true)
	options.BodyStructure = nil
	headStart := time.Now()
	head := m.c.Fetch(sequence(total-count+1, total), options)
	if total > count {
		// Large BODYSTRUCTURE replies can hold up the first small body
		// behind twenty older messages. Request those trees with the
		// already scheduled metadata pass after the first PEEK instead.
		rest := m.c.Fetch(sequence(total-min(pageSize, total)+1, total-count), options)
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
	headDelay := time.Since(headStart)
	var status *imap.Error
	if err != nil && !errors.As(err, &status) {
		return response{}, err
	}
	rows := decodeRows(items, summaryPage{}, false)
	unique := true
	for i := 1; i < len(rows); i++ {
		if rows[i].UID >= rows[i-1].UID {
			unique = false
			break
		}
	}
	if err != nil || len(rows) != int(count) || !unique {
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
	if m.tail != nil {
		// Coalesce envelopes arriving in the same display frame. Sending
		// all 30 together avoids a second layout on a fast connection.
		// A slow tail never delays the first rows by more than 5 ms.
		select {
		case <-m.tail.task.done:
			m.finishTail()
		case <-time.After(min(5*time.Millisecond, headDelay/20)):
		}
	}
	r := m.listResponse(box, total)
	r.Messages = slices.Clone(m.cache.page.messages)
	trees := m.activateRows(r.Messages, true, true)
	// A serial server must see both ranges and the newest PEEK before
	// enumerating folders. Do not block the first screen on the LIST write.
	queued := make(chan struct{})
	beforeList := m.startStructures(r.Messages, trees, queued)
	m.applyFolders, m.foldersDone = m.startDiscovery(queued, beforeList, headDelay)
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
	if !p.partial || cur == nil || cur.Name != "INBOX" || cur.NumMessages != p.total ||
		len(p.messages) != int(firstRows) || !tail.follows(p.messages[firstRows-1].UID, p.total) {
		return
	}
	rows := append(slices.Clone(p.messages), tail.rows...)
	if m.cache.sizes != nil {
		for _, row := range tail.rows {
			m.cache.sizes[row.UID] = row.size
		}
	}
	m.cache.page = newPage(p.next, p.total, 0, rows)
	// Completing the initial page keeps its original head and selection.
	m.cache.page.helperPeek = p.helperPeek
	m.cache.keepPage(m.cache.page)
}

// Subscribe to work already queued by firstScreen. A local request can
// finish as soon as the rows arrive, instead of polling the host on a
// fixed schedule. No window lock is held while waiting for the server.
func (a *app) expandInbox(ctx context.Context, m *mailbox, c credential, q request) response {
	if !q.WaitRows || q.Folder != "INBOX" || !m.selected(q) || q.Offset != 0 || m.cache.page.offset != 0 {
		return m.expand(q)
	}
	var waiting []<-chan struct{}
	if m.tail != nil && !completed(m.tail.task.done) {
		waiting = append(waiting, m.tail.task.done)
	}
	// Publish the remaining rows independently from the folders and paperclips.
	if q.Background {
		if m.foldersDone != nil && !completed(m.foldersDone) {
			waiting = append(waiting, m.foldersDone)
		}
		for _, b := range m.cache.structures {
			if !completed(b.task.done) {
				waiting = append(waiting, b.task.done)
			}
		}
	}
	if len(waiting) == 0 {
		return m.expand(q)
	}
	a.Unlock()
	timer := time.NewTimer(750 * time.Millisecond)
wait:
	for _, done := range waiting {
		select {
		case <-ctx.Done():
			break wait
		case <-timer.C:
			break wait
		case <-done:
		}
	}
	timer.Stop()
	a.Lock()
	if ctx.Err() != nil {
		return fail("cancel")
	}
	if code := a.recheckBox(m, c); code != "" {
		return fail(code)
	}
	if a.box != m {
		return response{Warning: "refresh"}
	}
	return m.expand(q)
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
	ids     imap.UIDSet
	tail    *inboxTail
	task    *imapTask
	items   []*imapclient.FetchMessageBuffer
	leading uint32
	cost    int64
	letter  *cachedLetter
}

func (b *structureBatch) covers(uid imap.UID) bool {
	return b.ids.Contains(uid) || (b.tail != nil && completed(b.tail.task.done) &&
		slices.ContainsFunc(b.tail.rows, func(r summary) bool { return r.UID == uint32(uid) }))
}

// For a large newest message, request its structure separately. If the
// display parts fit the remaining startup allowance, queue only those
// parts before the directory listing. No fallback to an entire message.
func (m *mailbox) startFirstStructure(row summary) <-chan struct{} {
	budget := int64(warmBudget)
	for _, id := range m.warming {
		budget -= m.cache.sizes[uint32(id)]
	}
	uid := imap.UID(row.UID)
	b := &structureBatch{ids: imap.UIDSetNum(uid), leading: row.UID}
	queued := make(chan struct{})
	b.task = m.background(func() error {
		items, err := m.c.Fetch(b.ids, &imap.FetchOptions{
			UID: true, BodyStructure: &imap.FetchItemBodyStructure{Extended: true},
		}).Collect()
		if err != nil || len(items) != 1 || items[0].UID != uid {
			close(queued)
			return err
		}
		b.items = items
		parts := knownPlan(items[0].BodyStructure, row.size)
		cost := sectionCost(parts)
		if cost == 0 || cost > budget {
			close(queued)
			return nil
		}
		b.cost = cost
		cmd := m.requestSections(uid, displaySections(parts))
		close(queued)
		if letter := collectDisplay(uid, parts, cmd); letter != nil && len(letter.raw) <= hintLimit {
			letter.ready = &preparedLetter{}
			letter.until = time.Now().Add(keepFor)
			b.letter = letter
			prepareRecent([]cachedLetter{*letter})
		}
		return nil
	})
	m.cache.structures = append(m.cache.structures, b)
	return queued
}

// A foreground click on the newest large message must join this PEEK,
// even if the read-only helper is already available. The next merge
// removes a completed batch before the reader looks for the body again.
func (m *mailbox) firstStructureWait(uid uint32) <-chan struct{} {
	for _, b := range m.cache.structures {
		if b.leading != 0 && b.leading == uid {
			return b.task.done
		}
	}
	return nil
}

func (m *mailbox) startStructures(rows []summary, trees warmTrees, foldersQueued <-chan struct{}) <-chan struct{} {
	var cold, warming imap.UIDSet
	var beforeList <-chan struct{}
	for i, row := range rows {
		if row.parts != nil {
			continue
		}
		if i == 0 && trees != nil && row.size >= splitThreshold && m.cache.find(row.UID) == nil {
			beforeList = m.startFirstStructure(row)
			continue
		}
		uid := imap.UID(row.UID)
		if slices.Contains(m.warming, uid) {
			warming.AddNum(uid)
		} else {
			cold.AddNum(uid)
		}
	}
	oldest, total := rows[len(rows)-1].UID, m.cache.page.total
	start := func(ids imap.UIDSet, after *imapTask, tail *inboxTail) {
		if len(ids) == 0 && tail == nil {
			return
		}
		b := &structureBatch{ids: ids, tail: tail}
		b.task = m.background(func() error {
			<-foldersQueued
			if tail != nil {
				<-tail.task.done
				cur := m.c.Mailbox()
				if cur != nil && cur.Name == "INBOX" && cur.NumMessages == total && tail.follows(oldest, total) {
					ids = slices.Clone(ids)
					for _, row := range tail.rows {
						ids.AddNum(imap.UID(row.UID))
					}
				}
				if len(ids) == 0 {
					return nil
				}
			}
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
	start(cold, nil, m.tail)
	start(warming, m.pending, nil)
	return beforeList
}

func (m *mailbox) structureWait(uid uint32) <-chan struct{} {
	for _, b := range m.cache.structures {
		if !b.covers(imap.UID(uid)) {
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
	if m.tail != nil && completed(m.tail.task.done) {
		m.finishTail()
	}
	m.cache.structures = slices.DeleteFunc(m.cache.structures, func(b *structureBatch) bool {
		if !completed(b.task.done) {
			return false
		}
		for _, item := range b.items {
			if b.covers(item.UID) {
				m.cache.setStructure(uint32(item.UID), item.BodyStructure)
			}
		}
		if _, ok := m.cache.page.rows[b.leading]; ok && b.cost != 0 {
			if m.cache.tried == nil {
				m.cache.tried = make(map[uint32]bool)
			}
			m.cache.tried[b.leading] = true
			m.cache.aheadCount += b.cost
			if b.letter != nil && m.cache.find(b.leading) == nil && m.seenWait(b.leading) == nil {
				m.cache.remember(*b.letter)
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
	if m.warmDelay > 1500*time.Millisecond {
		width = 1
	} else if m.warmDelay > 500*time.Millisecond {
		width = 2
	}
	var group []summary
	var size int64
	for _, r := range p.messages {
		if m.cache.tried[r.UID] || r.size <= 0 || m.cache.find(r.UID) != nil || m.seenWait(r.UID) != nil {
			continue
		}
		if r.size > hintLimit {
			// Section sets differ per UID. Issue at most one light body
			// per turn without blocking an already collected small group.
			if q.Background && !q.filtered() && len(group) == 0 && m.warmSections(source, r.UID) {
				return response{Warning: "more", RetryMS: max(85, min(650, m.warmDelay.Milliseconds()))}
			}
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
	// A prepared next page already supplies its first UID and exact size.
	// Share an ordinary fast PEEK instead of racing a second background
	// request for that message. Keep current-page rows and both byte caps.
	if q.Background && !q.filtered() && width == 4 && len(group) > 0 && p.total-p.offset > pageSize {
		next := q
		next.Offset += pageSize
		if page, ok := m.pageFor(next); ok && page.next == p.next && len(page.messages) > 0 {
			row := page.messages[0]
			if row.UID > 0 && row.UID < p.messages[len(p.messages)-1].UID && row.size > 0 && row.size <= warmLimit &&
				size+row.size <= warmBudget && m.cache.aheadCount+row.size <= aheadBudget &&
				!m.cache.tried[row.UID] && m.cache.find(row.UID) == nil && m.seenWait(row.UID) == nil {
				m.cache.tried[row.UID] = true
				m.cache.aheadCount += row.size
				group = append(group, row)
			}
		}
	}
	if len(group) == 0 {
		return response{}
	}
	m.warmFrom(source, group, hintLimit)
	return response{Warning: "more", RetryMS: max(85, min(650, m.warmDelay.Milliseconds()))}
}
