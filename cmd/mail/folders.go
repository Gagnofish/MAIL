package main

import (
	"crypto/rand"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
)

type folder struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

func roleOf(box *imap.ListData) string {
	if strings.EqualFold(box.Mailbox, "INBOX") {
		return "inbox"
	}
	for _, attr := range box.Attrs {
		switch attr {
		case imap.MailboxAttrAll, imap.MailboxAttrFlagged, imap.MailboxAttrImportant:
			return "system"
		case imap.MailboxAttrArchive, imap.MailboxAttrSent, imap.MailboxAttrDrafts, imap.MailboxAttrTrash, imap.MailboxAttrJunk:
			return strings.ToLower(strings.TrimPrefix(string(attr), "\\"))
		}
	}
	name := strings.ToLower(box.Mailbox)
	if name == "vip" {
		return "system"
	}
	if box.Delim != 0 {
		name = strings.TrimPrefix(name, "inbox"+string(box.Delim))
	}
	switch name {
	case "sent mail", "sent", "sent items", "sent messages", "已发送":
		return "sent"
	case "draft", "drafts", "草稿":
		return "drafts"
	case "存档", "archives", "archive", "归档":
		return "archive"
	case "已删除邮件", "已删除", "deleted", "bin", "deleted messages", "deleted items", "trash", "废纸篓":
		return "trash"
	case "junk mail", "spam", "junk", "junk e-mail", "垃圾邮件":
		return "junk"
	}
	return ""
}

func (m *mailbox) discover() { m.beginDiscovery()() }

// When a large first message needs a second request, allow up to two
// measured round trips for the MIME tree and the selective PEEK.
// Clamp before multiplying. A ready tree releases the wait immediately.
func discoveryGrace(elapsed time.Duration) time.Duration {
	return 2 * min(300*time.Millisecond, max(100*time.Millisecond, elapsed))
}

// LIST and SELECT are independent. Put both commands on the wire before
// waiting for either reply. Drain LIST concurrently for large folder sets.
func (m *mailbox) beginDiscovery() func() {
	queued := make(chan struct{})
	apply, _ := m.startDiscovery(queued, nil, 0)
	<-queued
	return apply
}
func (m *mailbox) startDiscovery(queued chan<- struct{}, beforeList <-chan struct{}, headDelay time.Duration) (func(), <-chan struct{}) {
	// Capability discovery can itself require a server round trip.
	// The first rows are ready even if the server has not replied yet.
	skipStatus := m.skipListStatus
	var boxes []*imap.ListData
	var rejectedStatus bool
	var err error
	done := make(chan struct{})
	go func() {
		// Let a selective PEEK get ahead of LIST on a serial server. A slow
		// MIME tree must never hold up folder discovery indefinitely.
		if beforeList != nil {
			select {
			case <-beforeList:
			case <-time.After(discoveryGrace(headDelay)):
			}
		}
		var options *imap.ListOptions
		caps := m.c.Caps()
		if caps.Has(imap.CapListExtended) {
			// Request counters on the existing discovery command, never by
			// issuing a separate STATUS or SEARCH for every mailbox.
			if caps.Has(imap.CapListStatus) && !skipStatus {
				options = &imap.ListOptions{ReturnSpecialUse: caps.Has(imap.CapSpecialUse), ReturnStatus: &imap.StatusOptions{NumUnseen: true}}
			} else if caps.Has(imap.CapSpecialUse) {
				options = &imap.ListOptions{ReturnSpecialUse: true}
			}
		}
		cmd := m.c.List("", "*", options)
		close(queued)
		boxes, err = cmd.Collect()
		if err != nil && options != nil && options.ReturnStatus != nil {
			rejectedStatus = true
			if options.ReturnSpecialUse {
				// Keep server-declared folder roles even if counters fail.
				boxes, err = m.c.List("", "*", &imap.ListOptions{ReturnSpecialUse: true}).Collect()
			}
		}
		if err != nil && options != nil {
			boxes, err = m.c.List("", "*", nil).Collect()
		}
		close(done)
	}()
	return func() {
		<-done
		if err != nil {
			return
		}
		if rejectedStatus {
			m.skipListStatus = true
		}
		m.discoveredAt = time.Now()
		m.separator = ""
		m.unseen = nil
		m.folders = []folder{{Name: "INBOX", Role: "inbox"}}
		// Prefer explicit special-use declarations over ambiguous user names.
		declared := make(map[string]string)
		for _, b := range boxes {
			key := roleOf(&imap.ListData{Attrs: b.Attrs})
			if key != "" && key != "system" && !slices.Contains(b.Attrs, imap.MailboxAttrNoSelect) && !slices.Contains(b.Attrs, imap.MailboxAttrNonExistent) {
				declared[key] = b.Mailbox
			}
		}
		for _, b := range boxes {
			if b.Delim != 0 && (m.separator == "" || strings.EqualFold(b.Mailbox, "INBOX")) {
				m.separator = string(b.Delim)
			}
			if b.Mailbox == "" || slices.Contains(b.Attrs, imap.MailboxAttrNoSelect) || slices.Contains(b.Attrs, imap.MailboxAttrNonExistent) {
				continue
			}
			inbox := strings.EqualFold(b.Mailbox, "INBOX")
			if s := b.Status; s != nil && s.NumUnseen != nil && s.Mailbox == b.Mailbox {
				name := b.Mailbox
				if inbox {
					name = "INBOX"
				}
				if m.unseen == nil {
					m.unseen = make(map[string]uint32)
				}
				m.unseen[name] = *s.NumUnseen
			}
			if inbox {
				continue
			}
			role := roleOf(b)
			if other := declared[role]; other != "" && other != b.Mailbox {
				role = "system"
			}
			m.folders = append(m.folders, folder{b.Mailbox, role})
		}
	}, done
}
func (m *mailbox) find(role string) string {
	for _, f := range m.folders {
		if f.Role == role {
			return f.Name
		}
	}
	return ""
}
func writable(box *imap.SelectData, flag imap.Flag) bool {
	flags := box.PermanentFlags
	if flags == nil {
		flags = box.Flags
	}
	return !box.ReadOnly && slices.Contains(flags, flag)
}

func (m *mailbox) targetedDelete(box *imap.SelectData) bool {
	return writable(box, imap.FlagDeleted) && m.c.Caps().Has(imap.CapUIDPlus)
}

func (m *mailbox) listResponse(box *imap.SelectData, total uint32) response {
	// Deliver each fresh snapshot just once. Cached pages must not restore
	// out-of-date totals after an open, a move or a flag edit.
	counts := m.unseen
	m.unseen = nil
	r := response{Total: total, Validity: box.UIDValidity, Folders: m.folders, Separator: m.separator, Unseen: counts,
		Flags: writable(box, imap.FlagSeen), Star: writable(box, imap.FlagFlagged)}
	// Caps can block on the post-login CAPABILITY reply. Until LIST has
	// supplied destinations and identified Trash, neither action is usable.
	// The next expansion publishes these commands with the folders.
	if len(m.folders) > 0 && !box.ReadOnly {
		targeted := m.targetedDelete(box)
		r.Move = targeted || m.c.Caps().Has(imap.CapMove)
		r.Purge = targeted && m.cache.folder == m.find("trash")
	}
	return r
}

func (m *mailbox) known(name string) bool {
	return slices.ContainsFunc(m.folders, func(f folder) bool { return f.Name == name })
}

func selectedIDs(q request) (imap.UIDSet, bool) {
	if q.UID == 0 || len(q.UIDs) >= int(pageSize) {
		return nil, false
	}
	ids := imap.UIDSetNum(imap.UID(q.UID))
	for _, uid := range q.UIDs {
		if uid == 0 || ids.Contains(imap.UID(uid)) {
			return nil, false
		}
		ids.AddNum(imap.UID(uid))
	}
	return ids, true
}

func (m *mailbox) change(q request) (response, error) {
	ids, ok := selectedIDs(q)
	if !ok {
		return fail("input"), nil
	}
	box, err := m.selectFolder(q.Folder, false)
	if err != nil {
		return response{}, err
	}
	if q.Validity == 0 || box.UIDValidity != q.Validity {
		return response{}, errMissing
	}
	if box.ReadOnly {
		return fail("readonly"), nil
	}
	switch q.Change {
	case "move":
		if q.Folder == q.Destination || !m.known(q.Destination) {
			return fail("readonly"), nil
		}
		if m.c.Caps().Has(imap.CapMove) {
			_, err = m.c.Move(ids, q.Destination).Wait()
		} else if m.targetedDelete(box) {
			// On a server without MOVE, never pipeline the delete behind COPY.
			// Require proof of the complete copy before touching any source UID.
			data, e := m.c.Copy(ids, q.Destination).Wait()
			if e != nil || !confirmedCopy(data, ids) {
				return fail("copyUnknown"), nil
			}
			err = m.erase(ids)
		} else {
			return fail("readonly"), nil
		}
		m.invalidateMoved(ids)
	case "purge":
		if q.Folder != m.find("trash") || !m.targetedDelete(box) {
			return fail("readonly"), nil
		}
		err = m.erase(ids)
		m.invalidateMoved(ids)
	case "star", "unstar", "read", "unread":
		flag, key := imap.FlagSeen, "read"
		if q.Change == "star" || q.Change == "unstar" {
			flag, key = imap.FlagFlagged, "star"
		}
		if !writable(box, flag) {
			return fail("readonly"), nil
		}
		op := imap.StoreFlagsAdd
		if q.Change != key {
			op = imap.StoreFlagsDel
		}
		err = m.c.Store(ids, &imap.StoreFlags{Op: op, Flags: []imap.Flag{flag}, Silent: true}, nil).Close()
		if err == nil {
			for _, uid := range append([]uint32{q.UID}, q.UIDs...) {
				m.cache.updateFlag(uid, key, q.Change == key)
				if b := m.cache.find(uid); b != nil && flag == imap.FlagSeen {
					b.seen = q.Change == "read"
				}
			}
		}
	default:
		return fail("input"), nil
	}
	if err != nil {
		return fail("action"), nil
	}
	return response{}, nil
}

func confirmedCopy(data *imap.CopyData, ids imap.UIDSet) bool {
	if data == nil || data.UIDValidity == 0 || data.SourceUIDs.String() != ids.String() || data.DestUIDs.Dynamic() {
		return false
	}
	// Count without expanding server-supplied ranges.
	var count uint64
	for _, r := range data.DestUIDs {
		if r.Start == 0 || r.Stop < r.Start {
			return false
		}
		count += uint64(r.Stop-r.Start) + 1
	}
	expected, _ := ids.Nums()
	return count == uint64(len(expected))
}

func (m *mailbox) erase(ids imap.UIDSet) error {
	if len(ids) == 0 || ids.Dynamic() {
		return errMissing
	}
	if err := m.c.Store(ids, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagDeleted}, Silent: true}, nil).Close(); err != nil {
		return err
	}
	// Plain EXPUNGE would also delete messages marked by other mail clients.
	return m.c.UIDExpunge(ids).Close()
}

func (m *mailbox) invalidateMoved(ids imap.UIDSet) {
	m.cache.entries = slices.DeleteFunc(m.cache.entries, func(b cachedLetter) bool { return ids.Contains(imap.UID(b.uid)) })
	m.cache.page = summaryPage{}
	m.cache.pages = nil
	m.cache.trash = nil
}

type trashSnapshot struct {
	ids     imap.UIDSet
	ticket  string
	expires time.Time
}

func (m *mailbox) emptyTrash(q request) (response, error) {
	if q.Folder != m.find("trash") || q.Validity == 0 {
		return fail("readonly"), nil
	}
	box, err := m.selectFolder(q.Folder, false)
	if err != nil {
		return response{}, err
	}
	if box.UIDValidity != q.Validity || !m.targetedDelete(box) {
		return fail("readonly"), nil
	}
	snap := m.cache.trash
	m.cache.trash = nil
	if q.Change == "preview" {
		data, err := m.c.UIDSearch(&imap.SearchCriteria{}, nil).Wait()
		if err != nil {
			return fail("action"), nil
		}
		uids := data.AllUIDs()
		if len(uids) == 0 {
			return response{}, nil
		}
		ids := imap.UIDSetNum(uids...)
		if ids.Dynamic() {
			return fail("action"), nil
		}
		m.cache.trash = &trashSnapshot{ids: ids, ticket: rand.Text(), expires: time.Now().Add(time.Minute)}
		return response{Next: m.cache.trash.ticket, Total: uint32(len(uids))}, nil
	}
	if snap == nil || q.Ticket != snap.ticket || time.Now().After(snap.expires) {
		return fail("missing"), nil
	}
	// Only the exact set counted before confirmation, never new arrivals.
	m.invalidateMoved(snap.ids)
	uids, _ := snap.ids.Nums()
	for len(uids) > 0 {
		n := min(len(uids), 200)
		if m.erase(imap.UIDSetNum(uids[:n]...)) != nil {
			return fail("action"), nil
		}
		uids = uids[n:]
	}
	return response{}, nil
}

func (m *mailbox) manage(q request) (response, error) {
	if len(m.folders) == 0 {
		m.discover()
	}
	if q.Change == "readAll" {
		box, err := m.selectFolder(q.Folder, false)
		if err != nil {
			return response{}, err
		}
		if box.UIDValidity != q.Validity || q.Validity == 0 || !writable(box, imap.FlagSeen) {
			return fail("readonly"), nil
		}
		data, e := m.c.UIDSearch(&imap.SearchCriteria{NotFlag: []imap.Flag{imap.FlagSeen}}, nil).Wait()
		if e != nil {
			return fail("action"), nil
		}
		uids := data.AllUIDs()
		m.cache.pages = nil
		for len(uids) > 0 {
			n := min(200, len(uids))
			ids := imap.UIDSetNum(uids[:n]...)
			if ids.Dynamic() || m.c.Store(ids, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagSeen}, Silent: true}, nil).Close() != nil {
				return fail("action"), nil
			}
			for i := range m.cache.entries {
				b := &m.cache.entries[i]
				if ids.Contains(imap.UID(b.uid)) {
					b.seen = true
				}
			}
			uids = uids[n:]
		}
		return response{}, nil
	}
	if q.Change == "preview" || q.Change == "empty" {
		return m.emptyTrash(q)
	}
	dest := strings.TrimSpace(q.Destination)
	if !m.known(q.Folder) || q.Validity == 0 {
		return fail("missing"), nil
	}
	if q.Change != "create" && q.Change != "rename" && q.Change != "delete" {
		return fail("input"), nil
	}
	if q.Change != "delete" {
		candidate := &imap.ListData{Mailbox: dest}
		if m.separator != "" {
			candidate.Delim = []rune(m.separator)[0]
		}
		if dest == "" || len(dest) > 512 || strings.ContainsAny(dest, "*%") || m.known(dest) || roleOf(candidate) != "" {
			return fail("folderName"), nil
		}
		if m.separator != "" && strings.Contains(dest, m.separator) {
			i := strings.LastIndex(dest, m.separator)
			if i == 0 || !m.known(dest[:i]) || strings.TrimSpace(dest[i:]) == m.separator || (q.Change == "rename" && strings.HasPrefix(dest, q.Folder+m.separator)) {
				return fail("folderName"), nil
			}
		}
	}
	var err error
	if q.Change == "create" {
		err = m.c.Create(dest, nil).Wait()
	} else {
		if !slices.ContainsFunc(m.folders, func(f folder) bool { return f.Name == q.Folder && f.Role == "" }) {
			return fail("readonly"), nil
		}
		if q.Change == "delete" && m.separator != "" && slices.ContainsFunc(m.folders, func(f folder) bool { return strings.HasPrefix(f.Name, q.Folder+m.separator) }) {
			return fail("notEmpty"), nil
		}
		// Leave the target without CLOSE (which can implicitly expunge).
		if _, err = m.selectFolder("INBOX", false); err != nil {
			return response{}, err
		}
		status, e := m.c.Status(q.Folder, &imap.StatusOptions{UIDValidity: true, NumMessages: true}).Wait()
		if e != nil || status.UIDValidity != q.Validity {
			return fail("missing"), nil
		}
		if q.Change == "delete" {
			if status.NumMessages == nil || *status.NumMessages != 0 {
				return fail("notEmpty"), nil
			}
			err = m.c.Delete(q.Folder).Wait()
		} else {
			err = m.c.Rename(q.Folder, dest, nil).Wait()
		}
	}
	if err != nil {
		return fail("action"), nil
	}
	m.folders = nil
	m.discoveredAt = time.Time{}
	return response{}, nil
}

func (m *mailbox) headers(uid uint32) (response, error) {
	const limit = 256 << 10
	part := &imap.FetchItemBodySection{Specifier: imap.PartSpecifierHeader, Peek: true, Partial: &imap.SectionPartial{Size: limit + 1}}
	items, err := m.c.Fetch(imap.UIDSetNum(imap.UID(uid)), &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{part}}).Collect()
	if err != nil {
		return response{}, err
	}
	for _, item := range items {
		if item.UID == imap.UID(uid) && len(item.BodySection) > 0 {
			raw := item.BodySection[0].Bytes
			return response{Body: short(string(raw), limit), Clipped: len(raw) > limit}, nil
		}
	}
	return response{}, errMissing
}
