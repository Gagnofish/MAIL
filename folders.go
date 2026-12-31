package main

import (
	"slices"
	"strings"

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
		case imap.MailboxAttrArchive, imap.MailboxAttrSent, imap.MailboxAttrDrafts, imap.MailboxAttrTrash, imap.MailboxAttrJunk:
			return strings.ToLower(strings.TrimPrefix(string(attr), "\\"))
		}
	}
	switch strings.ToLower(box.Mailbox) {
	case "sent", "sent items", "sent messages", "已发送":
		return "sent"
	case "drafts", "草稿":
		return "drafts"
	case "archive", "归档":
		return "archive"
	case "deleted messages", "deleted items", "trash", "废纸篓":
		return "trash"
	case "spam", "junk", "junk e-mail", "垃圾邮件":
		return "junk"
	}
	return ""
}

func (m *mailbox) discover() { m.beginDiscovery()() }

// LIST and SELECT are independent. Put both commands on the wire before
// waiting for either reply. Drain LIST concurrently for large folder sets.
func (m *mailbox) beginDiscovery() func() {
	var options *imap.ListOptions
	if m.c.Caps().Has(imap.CapSpecialUse) && m.c.Caps().Has(imap.CapListExtended) {
		options = &imap.ListOptions{ReturnSpecialUse: true}
	}
	cmd := m.c.List("", "*", options)
	var boxes []*imap.ListData
	var err error
	done := make(chan struct{})
	go func() { boxes, err = cmd.Collect(); close(done) }()
	return func() {
		<-done
		if err != nil && options != nil {
			boxes, err = m.c.List("", "*", nil).Collect()
		}
		if err != nil {
			return
		}
		m.folders = []folder{{Name: "INBOX", Role: "inbox"}}
		for _, b := range boxes {
			if b.Mailbox == "" || strings.EqualFold(b.Mailbox, "INBOX") || slices.Contains(b.Attrs, imap.MailboxAttrNoSelect) || slices.Contains(b.Attrs, imap.MailboxAttrNonExistent) {
				continue
			}
			m.folders = append(m.folders, folder{b.Mailbox, roleOf(b)})
		}
	}
}
func (m *mailbox) find(role string) string {
	for _, f := range m.folders {
		if f.Role == role {
			return f.Name
		}
	}
	return ""
}
func (m *mailbox) change(q request) (response, error) {
	// Only change an explicitly selected UID. Never emulate MOVE with EXPUNGE.
	box, err := m.selectFolder(q.Folder, false)
	if err != nil {
		return response{}, err
	}
	if box.UIDValidity != q.Validity {
		return response{}, errMissing
	}
	if box.ReadOnly {
		return fail("readonly"), nil
	}
	num := imap.UIDSetNum(imap.UID(q.UID))
	if q.Change == "move" {
		if !m.c.Caps().Has(imap.CapMove) || q.Folder == q.Destination || !slices.ContainsFunc(m.folders, func(f folder) bool { return f.Name == q.Destination }) {
			return fail("readonly"), nil
		}
		_, err = m.c.Move(num, q.Destination).Wait()
	} else {
		flag := imap.FlagSeen
		switch q.Change {
		case "star", "unstar":
			flag = imap.FlagFlagged
		case "read", "unread":
		default:
			return fail("input"), nil
		}
		op := imap.StoreFlagsAdd
		if q.Change == "unread" || q.Change == "unstar" {
			op = imap.StoreFlagsDel
		}
		if !slices.Contains(box.Flags, flag) {
			return fail("readonly"), nil
		}
		err = m.c.Store(num, &imap.StoreFlags{Op: op, Flags: []imap.Flag{flag}, Silent: true}, nil).Close()
	}
	if err != nil {
		return fail("action"), nil
	}
	switch q.Change {
	case "move":
		m.cache.entries = slices.DeleteFunc(m.cache.entries, func(b cachedLetter) bool { return b.uid == q.UID })
	case "read", "unread":
		if b := m.cache.find(q.UID); b != nil {
			b.seen = q.Change == "read"
		}
	}
	return response{}, nil
}
