package main

import (
	"bytes"
	"slices"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// The cache belongs to one authenticated IMAP connection and selected
// mailbox generation. Never write message contents to disk.
const (
	bodyBudget = 12 << 20
	maxBody    = 3 << 20
	warmLimit  = 128 << 10
	warmCount  = 6
	warmBudget = 384 << 10
	keepFor    = 5 * time.Minute
)

type cachedLetter struct {
	ready *preparedLetter
	claim *imapTask
	parts []sectionPart
	uid   uint32
	raw   []byte
	seen  bool
	until time.Time
}
type summaryPage struct {
	partial       bool
	until         time.Time
	messages      []summary
	next          imap.UID
	total, offset uint32
	rows          map[uint32]summary
}
type readingCache struct {
	aheadOffset uint32
	aheadCount  int64
	tried       map[uint32]bool
	trash       *trashSnapshot
	page        summaryPage
	pages       []summaryPage
	folder      string
	validity    uint32
	readOnly    bool
	entries     []cachedLetter
	sizes       map[uint32]int64
	plans       map[uint32][]sectionPart
}

func (c *readingCache) remember(b cachedLetter) {
	if len(b.raw) == 0 || len(b.raw) > maxBody {
		return
	}
	now := time.Now()
	if b.until.IsZero() {
		b.until = now.Add(keepFor)
	} else if !now.Before(b.until) {
		return
	}
	if b.ready == nil && len(b.raw) <= maxPrepared {
		b.ready = &preparedLetter{}
	}
	size := len(b.raw)
	next := []cachedLetter{b}
	for _, old := range c.entries {
		if old.uid != b.uid && now.Before(old.until) && size+len(old.raw) <= bodyBudget && len(next) < 30 {
			next = append(next, old)
			size += len(old.raw)
		}
	}
	c.entries = next
}

func (c *readingCache) find(uid uint32) *cachedLetter {
	for i := range c.entries {
		if c.entries[i].uid == uid && time.Now().Before(c.entries[i].until) {
			return &c.entries[i]
		}
	}
	return nil
}

func (m *mailbox) selectFolder(name string, refresh bool) (*imap.SelectData, error) {
	if !refresh && m.cache.folder == name && m.cache.validity != 0 {
		if cur := m.c.Mailbox(); cur != nil && cur.Name == name {
			return &imap.SelectData{NumMessages: cur.NumMessages, UIDNext: m.cache.page.next, UIDValidity: m.cache.validity, ReadOnly: m.cache.readOnly, Flags: cur.Flags, PermanentFlags: cur.PermanentFlags}, nil
		}
	}
	// SELECT itself does not change any message flags. Use PEEK for both
	// prefetches and downloads, and STORE only after a successful open.
	box, err := m.c.Select(name, nil).Wait()
	if err != nil {
		m.cache = readingCache{}
		return nil, err
	}
	if m.cache.folder != name || m.cache.validity != box.UIDValidity {
		m.cache = readingCache{folder: name, validity: box.UIDValidity}
	}
	m.cache.readOnly = box.ReadOnly
	return box, nil
}

// Write a command before returning the view. Drain its tagged completion
// in the background. Later IMAP commands wait for the previous response
// to avoid overlapping FETCH sets, but the UI and image requests needn't.
type imapTask struct {
	done chan struct{}
	err  error
}

func (m *mailbox) background(fn func() error) *imapTask {
	task := &imapTask{done: make(chan struct{})}

	go func() {
		stop := time.AfterFunc(timeout, func() { m.conn.Close() })
		defer stop.Stop()
		task.err = fn()
		close(task.done)
	}()
	return task
}

// Only the mailbox owner merges results. The collector never mutates the
// live cache, so even a slow final FETCH cannot hold an earlier hit hostage.
func (m *mailbox) readyToRead(uid uint32) bool {
	if m.cache.find(uid) != nil {
		return true
	}
	if m.warmed != nil && slices.Contains(m.warming, imap.UID(uid)) {
		for b := range m.warmed {
			m.cache.remember(b)
			if b.uid == uid {
				return m.cache.find(uid) != nil
			}
		}
	}
	return false
}

func (m *mailbox) finishDiscovery() {
	m.finishTail()
	if m.applyFolders != nil {
		m.applyFolders()
		m.applyFolders = nil
		m.foldersDone = nil
	}
}
func (m *mailbox) finish() {
	m.finishDiscovery()
	if m.pending != nil {
		<-m.pending.done
		if m.warmed != nil {
			for b := range m.warmed {
				m.cache.remember(b)
			}
			m.warmed = nil
			m.warming = nil
		}
		m.pending = nil
		if m.afterTask != nil {
			m.afterTask()
			m.afterTask = nil
		}
	}
	for _, task := range m.acknowledgements {
		<-task.done
	}
	m.acknowledgements = nil
	for i := range m.cache.entries {
		b := &m.cache.entries[i]
		if b.claim != nil {
			b.reconcile()
			m.cache.updateFlag(b.uid, "read", b.seen)
		}
	}
}
func (b *cachedLetter) reconcile() {
	if b.claim == nil {
		return
	}
	select {
	case <-b.claim.done:
		b.seen = b.claim.err == nil
		b.claim = nil
	default:
	}
}

func (m *mailbox) cacheableFolder(name string) bool {
	return name != "" && (name == "INBOX" || name == m.find("sent") || name == m.find("archive"))
}

// A deliberate hover or keyboard focus can bring nearby small bodies
// into the same short-lived cache. Ignore hints while IMAP is busy.
func (m *mailbox) hint(q request) {
	if m.cache.folder != q.Folder || m.cache.validity != q.Validity || !m.cacheableFolder(q.Folder) {
		return
	}
	if len(q.UIDs) > 5 || !m.idle() {
		return
	}
	rows := []summary{{UID: q.UID, size: m.cache.sizes[q.UID]}}
	for _, uid := range q.UIDs {
		if uid != 0 && !slices.ContainsFunc(rows, func(r summary) bool { return r.UID == uid }) {
			rows = append(rows, summary{UID: uid, size: m.cache.sizes[uid]})
		}
	}
	m.warmBodies(rows, 256<<10)
}

func (m *mailbox) idle() bool {
	if !m.startupReady() {
		return false
	}
	if m.pending != nil {
		select {
		case <-m.pending.done:
		default:
			return false
		}
	}
	for _, task := range m.acknowledgements {
		select {
		case <-task.done:
		default:
			return false
		}
	}
	m.finish()
	return true
}

func (m *mailbox) warm(rows []summary) {
	m.warmBodies(rows, warmLimit)
}

func (m *mailbox) warmBodies(rows []summary, limit int64) {
	var ids []imap.UID
	var total int64
	for _, row := range rows {
		if len(ids) >= warmCount {
			break
		}
		if row.size <= 0 || row.size > limit || total+row.size > warmBudget || m.cache.find(row.UID) != nil {
			continue
		}
		ids = append(ids, imap.UID(row.UID))
		total += row.size
	}
	if len(ids) == 0 {
		return
	}
	cmd := m.fetchBodies(imap.UIDSetNum(ids...), limit)
	// One slot per requested UID. The collector must always be able to
	// drain the socket, even when the user closes or changes folders.
	results := make(chan cachedLetter, len(ids))
	m.warming = ids
	m.warmed = results
	m.pending = m.background(func() error {
		defer close(results)
		defer cmd.Close()
		seen := make(map[imap.UID]bool)
		var recent []cachedLetter
		for message := cmd.Next(); message != nil; message = cmd.Next() {
			item, err := message.Collect()
			if err != nil {
				return err
			}
			if seen[item.UID] || !slices.Contains(ids, item.UID) || len(item.BodySection) == 0 {
				continue
			}
			data := item.BodySection[0].Bytes
			if len(data) == 0 || item.RFC822Size != int64(len(data)) || int64(len(data)) > limit {
				continue
			}
			seen[item.UID] = true
			b := cachedLetter{uid: uint32(item.UID), raw: data, seen: slices.Contains(item.Flags, imap.FlagSeen),
				ready: &preparedLetter{}, until: time.Now().Add(keepFor)}
			results <- b
			recent = append(recent, b)
		}
		// Servers commonly deliver ascending UIDs. Decode in list order.
		slices.SortFunc(recent, func(a, b cachedLetter) int {
			return slices.Index(ids, imap.UID(a.uid)) - slices.Index(ids, imap.UID(b.uid))
		})
		prepareRecent(recent)
		return cmd.Close()
	})
}

func (m *mailbox) fetchBodies(ids imap.UIDSet, limit int64) *imapclient.FetchCommand {
	part := &imap.FetchItemBodySection{Peek: true, Partial: &imap.SectionPartial{Size: limit}}
	return m.c.Fetch(ids, &imap.FetchOptions{UID: true, Flags: true, RFC822Size: true, BodySection: []*imap.FetchItemBodySection{part}})
}

func (m *mailbox) read(q request, readOnly bool) (response, error) {
	b := m.cache.find(q.UID)
	if q.Op == "download" {
		if q.Ticket != "" {
			return m.continueDownload(q)
		}
		if q.Offset != 0 {
			return fail("attachment"), nil
		}
		m.stopDownload()
		if q.Part > sectionOffset {
			return m.downloadSection(q, b)
		}
		// A previous full read may be followed by a selective read of
		// this message. Never return an omitted placeholder as a file.
		if b != nil && len(b.parts) > 0 {
			b = nil
		}
	}
	clipped := false
	if b == nil {
		uid := imap.UID(q.UID)
		if q.Op == "read" && m.cache.sizes[q.UID] >= splitThreshold {
			b = m.readSections(uid)
		}
		if b == nil {
			items, err := m.fetchBodies(imap.UIDSetNum(uid), rawLimit).Collect()
			if err != nil {
				return response{}, err
			}
			for _, item := range items {
				if item.UID != uid || len(item.BodySection) == 0 {
					continue
				}
				raw := item.BodySection[0].Bytes
				clipped = len(raw) == 0 || (item.RFC822Size > 0 && item.RFC822Size != int64(len(raw))) ||
					(item.RFC822Size <= 0 && len(raw) >= rawLimit)
				b = &cachedLetter{uid: q.UID, raw: raw, seen: slices.Contains(item.Flags, imap.FlagSeen)}
				break
			}
		}
		if b == nil {
			return response{}, errMissing
		}
		if !clipped && len(b.raw) <= maxBody && len(b.raw) > 0 {
			m.cache.remember(*b)
			b = &m.cache.entries[0]
		}
	}
	if q.Op == "download" {
		if clipped {
			return fail("incomplete"), nil
		}
		raw := bytes.NewReader(b.raw)
		return m.openDownload(q, raw, q.Part, func() int {
			return int((raw.Size() - int64(raw.Len())) * 100 / max(1, raw.Size()))
		})
	}
	var r response
	if q.Op == "read" && !clipped {
		r = b.prepare()
		if len(b.parts) > 0 && r.Mail != nil {
			detailsCopy := *r.Mail
			detailsCopy.Files = slices.Clone(r.Mail.Files)
			for i := range detailsCopy.Files {
				f := &detailsCopy.Files[i]
				if f.Part >= 1 && f.Part <= len(b.parts) {
					b.parts[f.Part-1].describeSize(f)
				}
				f.Part += sectionOffset
			}
			r.Mail = &detailsCopy
		}
	} else {
		r = parseMail(b.raw, clipped, q)
	}
	if q.Op != "read" || r.Error != "" {
		return r, nil
	}
	if b.claim != nil {
		b.reconcile()
		if b.claim == nil {
			m.cache.updateFlag(b.uid, "read", b.seen)
		}
	}
	if b.claim != nil {
		r.syncSeen = b.claim
		return r, nil
	}
	if b.seen {
		r.Seen = true
		return r, nil
	}
	if readOnly {
		r.Warning = "unseen"
		return r, nil
	}
	// A cached body can be displayed before the outstanding FETCH ends.
	// Serialize the flag write after that reply, without blocking the UI.
	pending := m.pending
	setSeen := func() *imapclient.FetchCommand {
		return m.c.Store(imap.UIDSetNum(imap.UID(q.UID)), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagSeen}, Silent: true}, nil)
	}
	if pending != nil {
		r.syncSeen = m.background(func() error {
			<-pending.done
			return setSeen().Close()
		})
	} else {
		r.syncSeen = m.background(setSeen().Close)
	}
	m.cache.updateFlag(b.uid, "read", true)
	b.claim = r.syncSeen
	m.acknowledgements = append(m.acknowledgements, r.syncSeen)
	return r, nil
}
