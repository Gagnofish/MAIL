package main

import (
	"net"
	"runtime"
	"slices"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// The cache belongs to one authenticated IMAP connection and selected
// mailbox generation. Never write message contents to disk.
const (
	bodyBudget  = 12 << 20
	maxBody     = 3 << 20
	warmLimit   = 128 << 10
	hintLimit   = 256 << 10
	warmCount   = 6
	warmBudget  = 384 << 10
	lightBudget = 64 << 10
	slowWarm    = 500 * time.Millisecond
	keepFor     = 5 * time.Minute
)

type cachedLetter struct {
	ready    *preparedLetter
	claim    *imapTask
	parts    []sectionPart
	uid      uint32
	raw      []byte
	seen     bool
	previous bool
	until    time.Time
}
type summaryPage struct {
	// Identity only. A new list or invalidated page cannot adopt the
	// previous helper's PEEK, even if the same UID and size reappear.
	helperPeek    <-chan struct{}
	partial       bool
	until         time.Time
	messages      []summary
	next          imap.UID
	total, offset uint32
	rows          map[uint32]summary
}
type readingCache struct {
	selectedAt  time.Time
	recent      [6]uint32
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
	structures  []*structureBatch
}

// Protect the most recent explicit opens against speculative PEEKs from
// the rest of the page and its neighbors. Remember only UIDs. Opening
// again never extends the original expiry or the byte/entry limits.
func (c *readingCache) opened(uid uint32) {
	n := slices.Index(c.recent[:], uid)
	if n < 0 {
		n = len(c.recent) - 1
	}
	copy(c.recent[1:], c.recent[:n])
	c.recent[0] = uid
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
	next := make([]cachedLetter, 1, min(30, len(c.entries)+1))
	next[0] = b
	keep := func(old cachedLetter) {
		if b.previous && old.previous {
			return
		}
		if old.uid != b.uid && now.Before(old.until) && size+len(old.raw) <= bodyBudget && len(next) < 30 {
			next = append(next, old)
			size += len(old.raw)
		}
	}
	for _, uid := range c.recent {
		if uid == 0 {
			break
		}
		if old := c.find(uid); old != nil {
			keep(*old)
		}
	}
	for _, old := range c.entries {
		if !slices.Contains(c.recent[:], old.uid) {
			keep(old)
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

// go-imap v2 beta10 publishes SELECT's tagged completion just before
// publishing Client.Mailbox. Yield only in that small interval. A closed
// socket or stale selection must never be mistaken for a usable mailbox.
func (m *mailbox) selectedName(name string) bool {
	deadline := time.Now().Add(50 * time.Millisecond)
	for {
		if box := m.c.Mailbox(); box != nil && box.Name == name {
			return true
		}
		if completed(m.c.Closed()) || time.Now().After(deadline) {
			return false
		}
		runtime.Gosched()
	}
}

func (m *mailbox) selectFolder(name string, refresh bool) (*imap.SelectData, error) {
	if !refresh && m.cache.folder == name && m.cache.validity != 0 {
		if cur := m.c.Mailbox(); cur != nil && cur.Name == name {
			return &imap.SelectData{NumMessages: cur.NumMessages, UIDNext: m.cache.page.next, UIDValidity: m.cache.validity, ReadOnly: m.cache.readOnly, Flags: cur.Flags, PermanentFlags: cur.PermanentFlags}, nil
		}
	}
	// SELECT itself does not change any message flags. Use PEEK for both
	// prefetches and downloads, and STORE only after a successful open.
	box, err := m.selectMailbox(name, false)
	if err == nil && !m.selectedName(name) {
		err = net.ErrClosed
	}
	if err != nil {
		m.cache = readingCache{}
		return nil, err
	}
	if m.cache.folder != name || m.cache.validity != box.UIDValidity {
		m.cache = readingCache{folder: name, validity: box.UIDValidity}
	}
	m.cache.readOnly = box.ReadOnly
	m.cache.selectedAt = time.Now()
	return box, nil
}

// Write a command before returning the view. Drain its tagged completion
// in the background. Later IMAP commands wait for the previous response
// to avoid overlapping FETCH sets, but the UI and image requests needn't.
type imapTask struct {
	queued  time.Time
	seenUID uint32
	elapsed time.Duration
	done    chan struct{}
	err     error
}

func (m *mailbox) background(fn func() error) *imapTask {
	return m.backgroundAfter(nil, fn)
}

func (m *mailbox) backgroundAfter(prior *imapTask, fn func() error) *imapTask {
	task := &imapTask{queued: time.Now(), done: make(chan struct{})}

	go func() {
		// The previous operation has its own deadline. A pending Seen
		// receipt must not time out a still-progressing attachment.
		if prior != nil {
			<-prior.done
		}
		stop := time.AfterFunc(timeout, func() { m.conn.Close() })
		defer stop.Stop()
		start := time.Now()
		task.err = fn()
		task.elapsed = time.Since(start)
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
			if m.cache.find(b.uid) == nil {
				m.cache.remember(b)
			}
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
	m.finishTransfers()
	for _, task := range m.acknowledgements {
		<-task.done
	}
	m.reconcileSeen()
}

func (m *mailbox) finishTransfers() {
	m.finishClick()
	m.finishDiscovery()
	m.finishStructures()
	if m.pending != nil {
		<-m.pending.done
		if m.warmed != nil {
			m.drainWarm()
			m.warmed = nil
			m.warming = nil
			m.warmSignals = nil
			m.warmDelay = m.pending.elapsed
			if m.warmSource != nil && m.warmSource != m && m.pending.err != nil {
				m.warmSource.conn.Close()
			}
			m.warmSource = nil
		}
		m.pending = nil
		if m.afterTask != nil {
			m.afterTask()
			m.afterTask = nil
		}
	}
}

// A pending UID STORE must not delay a PEEK for another UID. Retain
// unfinished receipts and keep their optimistic flag until the tag arrives.
func (m *mailbox) reconcileSeen() {
	m.acknowledgements = slices.DeleteFunc(m.acknowledgements, func(task *imapTask) bool {
		if !completed(task.done) {
			return false
		}
		// An entry may have been evicted by a later prefetch. The list
		// still needs a failed optimistic update rolled back.
		if task.seenUID != 0 && m.cache.find(task.seenUID) == nil {
			m.cache.updateFlag(task.seenUID, "read", task.err == nil)
		}
		return true
	})
	for i := range m.cache.entries {
		b := &m.cache.entries[i]
		if b.claim != nil && completed(b.claim.done) {
			b.reconcile()
			m.cache.updateFlag(b.uid, "read", b.seen)
		}
	}
}

func (m *mailbox) seenWait(uid uint32) <-chan struct{} {
	for _, task := range m.acknowledgements {
		if (task.seenUID == 0 || task.seenUID == uid) && !completed(task.done) {
			return task.done
		}
	}
	return nil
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
func (m *mailbox) hint(q request) { m.hintFrom(q, m) }

func (m *mailbox) hintFrom(q request, source *mailbox) response {
	if m.cache.folder != q.Folder || m.cache.validity != q.Validity || !m.cacheableFolder(q.Folder) {
		return response{}
	}
	if len(q.UIDs) > 5 {
		return response{}
	}
	if source == nil || !m.readyForBodies() {
		return response{Warning: "busy"}
	}
	if q.Background && !q.filtered() && m.cache.page.offset == q.Offset && m.warmSections(source, q.UID) {
		return response{}
	}
	rows := []summary{{UID: q.UID, size: m.cache.sizes[q.UID]}}
	for _, uid := range q.UIDs {
		if uid != 0 && !slices.ContainsFunc(rows, func(r summary) bool { return r.UID == uid }) {
			rows = append(rows, summary{UID: uid, size: m.cache.sizes[uid]})
		}
	}
	m.warmBatch(source, rows, hintLimit, true, nil)
	return response{}
}

func (m *mailbox) idle() bool {
	return m.readyForBodies() && len(m.acknowledgements) == 0
}

func (m *mailbox) readyForBodies() bool {
	// A busy hint can still carry previews. Publish complete PEEKs without
	// waiting for the rest of the batch, a folder listing or MIME decoding.
	m.drainWarm()
	if m.direct != nil && !completed(m.direct.task.done) {
		return false
	}
	if !m.startupReady() {
		return false
	}
	if m.pending != nil && !completed(m.pending.done) {
		return false
	}
	// A switch to a cache hit bypasses readClick's job cleanup. Retain
	// the same bounded, unpublished PEEK before a hint can request it again.
	if m.direct != nil {
		m.keepPrevious(m.direct)
	}
	m.finishTransfers()
	m.reconcileSeen()
	return len(m.acknowledgements) < 16
}

// Leave room for the next click. A larger first message remains
// eligible under its own size limit. Never skip past it to warm an older one.
func lightGroup(rows []summary) []summary {
	var size int64
	for i, row := range rows {
		size += row.size
		if i > 0 && size > lightBudget {
			return rows[:i]
		}
	}
	return rows
}

func (m *mailbox) warm(rows []summary) {
	m.warmBatch(m, rows, warmLimit, true, nil)
}

func (m *mailbox) warmFrom(source *mailbox, rows []summary, limit int64) {
	m.warmBatch(source, rows, limit, false, nil)
}

// Only startup needs MIME trees. Create all slots before starting either
// collector. Each collector owns disjoint UIDs, and the mailbox owner reads
// them only after both commands complete. No body bytes live in these slots.
type warmTrees map[imap.UID]*imapclient.FetchMessageBuffer

func (m *mailbox) warmBatch(source *mailbox, rows []summary, limit int64, prioritize bool, trees warmTrees) {
	// Page transitions and pointer hints also compete with actual clicks.
	// The background sweep has its own adaptive width and accounting.
	light := prioritize && trees == nil && m.warmDelay > slowWarm
	var ids []imap.UID
	var total int64
	firstLimit := limit
	for i, row := range rows {
		if len(ids) >= warmCount {
			break
		}
		// A medium-sized first message would otherwise wait behind LIST
		// and the attachment summaries. Use the existing hover allowance
		// for this UID alone, still within the same total byte budget.
		maxSize := limit
		if trees != nil && i == 0 && row.size > limit {
			maxSize = hintLimit
		}
		if row.UID == 0 || row.size <= 0 || m.cache.find(row.UID) != nil || m.seenWait(row.UID) != nil || slices.Contains(ids, imap.UID(row.UID)) {
			continue
		}
		// A post-open hint starts with the current message. Charge only
		// missing bodies to the slow-link budget, in requested order.
		if light && (row.size > maxSize || len(ids) > 0 && total+row.size > lightBudget) {
			break
		}
		if row.size > maxSize || total+row.size > warmBudget {
			continue
		}
		if len(ids) == 0 {
			firstLimit = maxSize
		}
		ids = append(ids, imap.UID(row.UID))
		total += row.size
	}
	if len(ids) == 0 {
		return
	}
	m.warmSource = source
	signals := make(map[uint32]chan struct{}, len(ids))
	for _, id := range ids {
		signals[uint32(id)] = make(chan struct{})
		if trees != nil {
			trees[id] = &imapclient.FetchMessageBuffer{UID: id}
		}
	}
	m.warmSignals = signals
	// One slot per requested UID. The collector must always be able to
	// drain the socket, even when the user closes or changes folders.
	results := make(chan cachedLetter, len(ids))
	m.warming = ids
	m.warmed = results
	// An ascending UID set would put the newest message last. Send its
	// own request first. Each command gets a collector immediately, so
	// neither a large first literal nor an out-of-order reply can block
	// the other. Their UID sets and signal channels are disjoint.
	var first *imapTask
	if len(ids) == 1 {
		limit = firstLimit
	} else if firstLimit != limit || prioritize && ids[0] != slices.Min(ids) {
		cmd := source.fetchBodyGroup(imap.UIDSetNum(ids[0]), firstLimit, trees != nil)
		first = source.background(func() error { return collectWarm(cmd, ids[:1], firstLimit, results, signals, trees) })
	}
	rest := ids
	if first != nil {
		rest = ids[1:]
	}
	cmd := source.fetchBodyGroup(imap.UIDSetNum(rest...), limit, trees != nil)
	m.pending = source.background(func() error {
		defer close(results)
		err := collectWarm(cmd, rest, limit, results, signals, trees)
		if first != nil {
			<-first.done
			if err == nil {
				err = first.err
			}
		}
		return err
	})
}

func collectWarm(cmd *imapclient.FetchCommand, ids []imap.UID, limit int64, results chan<- cachedLetter, signals map[uint32]chan struct{}, trees warmTrees) error {
	defer cmd.Close()
	seen := make(map[imap.UID]bool)
	// Overlap parsing with the next literal. One worker per command, with
	// room for every UID so decoding can never stall the IMAP collector.
	// A foreground click can still prime its own message ahead of the queue.
	decode := make(chan cachedLetter, len(ids))
	defer close(decode)
	go func() {
		for b := range decode {
			b.prime()
		}
	}()
	for message := cmd.Next(); message != nil; message = cmd.Next() {
		item, err := message.Collect()
		if err != nil {
			return err
		}
		if seen[item.UID] || !slices.Contains(ids, item.UID) {
			continue
		}
		if slot := trees[item.UID]; slot != nil {
			slot.BodyStructure = item.BodyStructure
		}
		if len(item.BodySection) == 0 {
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
		close(signals[b.uid])
		decode <- b
	}
	return cmd.Close()
}

func (m *mailbox) fetchBodies(ids imap.UIDSet, limit int64) *imapclient.FetchCommand {
	return m.fetchBodyGroup(ids, limit, false)
}

func (m *mailbox) fetchBodyGroup(ids imap.UIDSet, limit int64, withTree bool) *imapclient.FetchCommand {
	part := &imap.FetchItemBodySection{Peek: true, Partial: &imap.SectionPartial{Size: limit}}
	opt := &imap.FetchOptions{UID: true, Flags: true, RFC822Size: true, BodySection: []*imap.FetchItemBodySection{part}}
	if withTree {
		opt.BodyStructure = &imap.FetchItemBodyStructure{Extended: true}
	}
	return m.c.Fetch(ids, opt)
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
		var err error
		split := m.cache.sizes[q.UID] >= splitThreshold || len(m.cache.plans[q.UID]) != 0
		b, clipped, err = m.fetchLetter(q.UID, q.Op == "read" && split)
		if err != nil {
			return response{}, err
		}
		b = m.retain(b, clipped)
	}
	if q.Op == "download" {
		if clipped {
			return fail("incomplete"), nil
		}
		return m.downloadBytes(q, b.raw, q.Part)
	}
	return m.present(b, q, clipped, readOnly), nil
}

// A foreground fetch only uses PEEK. Commit Seen separately, when the
// selected message is actually returned to its authenticated reader.
func (m *mailbox) fetchLetter(id uint32, split bool) (*cachedLetter, bool, error) {
	uid := imap.UID(id)
	if split {
		if b := m.readSections(uid); b != nil {
			return b, false, nil
		}
	}
	items, err := m.fetchBodies(imap.UIDSetNum(uid), rawLimit).Collect()
	if err != nil {
		return nil, false, err
	}
	for _, item := range items {
		if item.UID != uid || len(item.BodySection) == 0 {
			continue
		}
		raw := item.BodySection[0].Bytes
		clipped := len(raw) == 0 || (item.RFC822Size > 0 && item.RFC822Size != int64(len(raw))) || (item.RFC822Size <= 0 && len(raw) >= rawLimit)
		return &cachedLetter{uid: id, raw: raw, seen: slices.Contains(item.Flags, imap.FlagSeen)}, clipped, nil
	}
	return nil, false, errMissing
}

func (m *mailbox) retain(b *cachedLetter, clipped bool) *cachedLetter {
	if !clipped && b != nil && len(b.raw) > 0 && len(b.raw) <= maxBody {
		m.cache.remember(*b)
		return &m.cache.entries[0]
	}
	return b
}

func (m *mailbox) present(b *cachedLetter, q request, clipped, readOnly bool) response {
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
		return r
	}
	if !clipped {
		m.cache.opened(b.uid)
	}
	b.previous = false
	if b.claim != nil {
		b.reconcile()
		if b.claim == nil {
			m.cache.updateFlag(b.uid, "read", b.seen)
		}
	}
	if b.claim != nil {
		r.syncSeen = b.claim
		return r
	}
	if b.seen {
		r.Seen = true
		return r
	}
	if readOnly {
		r.Warning = "unseen"
		return r
	}
	// A cached body can be displayed before the outstanding FETCH ends.
	// Serialize the flag write after that reply, without blocking the UI.
	pending := m.pending
	if m.warmSource != nil && m.warmSource != m {
		pending = nil
	}
	if m.direct != nil {
		pending = m.direct.task
	}
	setSeen := func() *imapclient.FetchCommand {
		return m.c.Store(imap.UIDSetNum(imap.UID(q.UID)), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagSeen}, Silent: true}, nil)
	}
	if pending != nil {
		r.syncSeen = m.backgroundAfter(pending, func() error { return setSeen().Close() })
	} else {
		r.syncSeen = m.background(setSeen().Close)
	}
	m.cache.updateFlag(b.uid, "read", true)
	b.claim = r.syncSeen
	r.syncSeen.seenUID = b.uid
	m.acknowledgements = append(m.acknowledgements, r.syncSeen)
	return r
}
