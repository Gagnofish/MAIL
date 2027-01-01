package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-message/mail"
)

const smtpHost = "smtp.mail.me.com"

type outgoing struct {
	To      string `json:"to"`
	Cc      string `json:"cc"`
	Bcc     string `json:"bcc"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
	ReplyID string `json:"replyID"`
	Files   []file `json:"files"`
}
type letter struct {
	estimated int64
	raw       []byte
	rcpt      []string
	id        string
}

func validAddress(s string) bool {
	if len(s) > 254 || strings.Count(s, "@") != 1 || strings.ContainsAny(s, "<>,;:\\\"()") {
		return false
	}
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && strings.IndexFunc(s, func(r rune) bool { return r < 33 || r > 126 }) == -1
}

func makeLetter(from string, d *outgoing, draft bool) (letter, string) {
	return buildLetter(from, d, draft, false)
}

// go-message wraps attachment Base64 at 76 columns. MIME boundaries
// and the final CRLF are already counted by the empty-part writer.
func attachmentWireBytes(n int64) int64 {
	if n <= 0 {
		return 0
	}
	encoded := 4 * ((n + 2) / 3)
	return encoded + 2*((encoded-1)/76)
}

func buildLetter(from string, d *outgoing, draft, estimate bool) (letter, string) {
	var msg letter
	if len(d.Body) > 500000 || len(d.Subject) > 800 {
		return msg, "large"
	}
	if strings.IndexFunc(d.Subject, unicode.IsControl) >= 0 || !address.MatchString(from) {
		return msg, "input"
	}
	var h mail.Header
	h.SetAddressList("From", []*mail.Address{{Address: from}})
	h.SetDate(time.Now())
	h.SetSubject(d.Subject)
	if err := h.GenerateMessageIDWithHostname("mail.local"); err != nil {
		return msg, "input"
	}
	msg.id, _ = h.MessageID()
	if v := d.ReplyID; len(v) > 0 && len(v) <= 512 && strings.Count(v, "@") == 1 && strings.IndexFunc(v, func(r rune) bool { return r < 33 || r > 126 || r == '<' || r == '>' }) == -1 {
		h.SetMsgIDList("In-Reply-To", []string{v})
		h.SetMsgIDList("References", []string{v})
	}
	seen := map[string]bool{}
	for i, s := range []string{d.To, d.Cc, d.Bcc} {
		if strings.TrimSpace(s) == "" {
			continue
		}
		if len(s) > 4096 || strings.IndexFunc(s, unicode.IsControl) >= 0 {
			return msg, "recipient"
		}
		s = strings.NewReplacer("；", ",", "，", ",", ";", ",").Replace(s)
		addrs, err := mail.ParseAddressList(s)
		if err != nil || len(addrs) == 0 {
			return msg, "recipient"
		}
		for _, a := range addrs {
			if !validAddress(a.Address) || strings.IndexFunc(a.Name, unicode.IsControl) >= 0 {
				return msg, "recipient"
			}
			if !seen[a.Address] {
				msg.rcpt = append(msg.rcpt, a.Address)
				seen[a.Address] = true
			}
		}
		// Hidden recipients are SMTP envelope recipients only.
		if i != 2 || draft {
			h.SetAddressList([]string{"To", "Cc", "Bcc"}[i], addrs)
		}
	}
	if (!draft && !estimate && len(msg.rcpt) == 0) || len(msg.rcpt) > 50 {
		return msg, "recipient"
	}
	var b bytes.Buffer
	w, err := mail.CreateWriter(&b, h)
	if err != nil {
		return msg, "input"
	}
	var text mail.InlineHeader
	text.SetContentType("text/plain", map[string]string{"charset": "utf-8"})
	part, err := w.CreateSingleInline(text)
	if err != nil {
		return msg, "input"
	}
	if _, err := io.WriteString(part, d.Body); err != nil || part.Close() != nil {
		return msg, "input"
	}
	for _, f := range d.Files {
		if estimate {
			if f.Size < 0 || len(f.Data) > 0 {
				return msg, "attachment"
			}
			if f.Size > messageLimit {
				return msg, "mailSize"
			}
			msg.estimated += attachmentWireBytes(f.Size)
		} else if f.Size != 0 && f.Size != int64(len(f.Data)) {
			return msg, "attachment"
		}
		if b.Len()+4*((len(f.Data)+2)/3) > messageLimit {
			return msg, "mailSize"
		}
		var a mail.AttachmentHeader
		a.SetContentType("application/octet-stream", nil)
		a.SetFilename(filename(f.Name))
		filePart, err := w.CreateAttachment(a)
		if err != nil {
			return msg, "input"
		}
		if _, err = filePart.Write(f.Data); err != nil || filePart.Close() != nil {
			return msg, "input"
		}
	}
	if w.Close() != nil {
		return msg, "input"
	}
	// The writer has now emitted all encoded text, attachment headers,
	// Base64 line breaks, and the closing multipart boundary.
	msg.estimated += int64(b.Len())
	if msg.estimated > messageLimit {
		return msg, "mailSize"
	}
	if !estimate {
		msg.raw = b.Bytes()
	}
	return msg, ""
}

// No automatic retry. A lost SMTP final acknowledgement can still mean
// the message was accepted. Avoid sending a second copy in that case.
func deliver(ctx context.Context, c credential, msg letter) string {
	d := net.Dialer{Timeout: 15 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", smtpHost+":587")
	if err != nil {
		return "smtp"
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Minute))
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	return smtpTransaction(conn, &tls.Config{MinVersion: tls.VersionTLS12, ServerName: smtpHost}, c, msg)
}

func smtpTransaction(conn net.Conn, config *tls.Config, c credential, msg letter) string {
	client, err := smtp.NewClient(conn, smtpHost)
	if err != nil {
		return "smtp"
	}
	defer client.Close()
	if ok, _ := client.Extension("STARTTLS"); !ok || client.StartTLS(config) != nil {
		return "tls"
	}
	if ok, value := client.Extension("SIZE"); ok {
		if limit, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64); err == nil && limit > 0 && uint64(len(msg.raw)) > limit {
			return "serverSize"
		}
	}
	if client.Auth(smtp.PlainAuth("", c.email, c.password, smtpHost)) != nil {
		return "smtpAuth"
	}
	if err := client.Mail(c.email); err != nil {
		return smtpRejection(err)
	}
	for _, addr := range msg.rcpt {
		if client.Rcpt(addr) != nil {
			return "recipient"
		}
	}
	w, err := client.Data()
	if err != nil {
		return smtpRejection(err)
	}
	if _, err = w.Write(msg.raw); err != nil {
		return "smtp"
	}
	if err = w.Close(); err != nil {
		var status *textproto.Error
		if errors.As(err, &status) {
			return smtpRejection(err)
		}
		return "uncertain"
	}
	client.Quit()
	return ""
}

func smtpRejection(err error) string {
	var status *textproto.Error
	if errors.As(err, &status) && (strings.HasPrefix(status.Msg, "5.3.4") || strings.HasPrefix(status.Msg, "5.2.3")) {
		return "serverSize"
	}
	return "rejected"
}

// Keep only recent opaque request IDs in this host. A replay after a lost
// response must never reach SMTP. Older tabs do not provide an ID.
func (a *app) reserveSend(id string) bool {
	if slices.Contains(a.sendIDs, id) {
		return false
	}
	if len(a.sendIDs) == 32 {
		a.sendIDs = a.sendIDs[1:]
	}
	a.sendIDs = append(a.sendIDs, id)
	return true
}

func (a *app) submit(ctx context.Context, c credential, q request) response {
	return a.submitWith(ctx, c, q, deliver)
}

func (a *app) submitWith(ctx context.Context, c credential, q request, send func(context.Context, credential, letter) string) response {
	draft := q.Op == "draft"
	msg, code := makeLetter(c.email, q.Compose, draft)
	if code != "" {
		return fail(code)
	}
	if !draft {
		if code := send(ctx, c, msg); code != "" {
			return fail(code)
		}
		// SMTP accepted the message. Only the already selected session
		// can identify the original before saveCopy switches to Sent.
		if m, ok := a.box.(*mailbox); ok {
			m.markOriginal(q)
		}
	}
	// Failure to save a copy must never invite resending an accepted letter.
	if a.box == nil {
		b, err := a.connect(ctx, c)
		if err == nil {
			a.box, a.account, a.version = b, c.email, c.version
		}
	}
	if m, ok := a.box.(*mailbox); ok && m.saveCopy(msg, draft) {
		return response{}
	}
	a.disconnect()
	if draft {
		return fail("draft")
	}
	return response{Warning: "copy"}
}

// Called under the window lock. Never select a folder or retry a send for
// this best-effort update. Add only the indicated flag, preserving all others.
func (m *mailbox) markOriginal(q request) {
	var flag imap.Flag
	switch q.Change {
	case "answered":
		flag = imap.FlagAnswered
	case "forwarded":
		flag = imap.FlagForwarded
	default:
		return
	}
	if q.Op != "send" || q.UID == 0 || !m.selected(q) || m.cache.readOnly {
		return
	}
	m.finish()
	box := m.c.Mailbox()
	if box == nil || box.Name != q.Folder || box.ReadOnly {
		return
	}
	flags := box.PermanentFlags
	if flags == nil {
		flags = box.Flags
	}
	if !slices.ContainsFunc(flags, func(f imap.Flag) bool {
		// The wildcard permits new keywords, never a system flag.
		return strings.EqualFold(string(f), string(flag)) || (flag == imap.FlagForwarded && f == imap.FlagWildcard)
	}) {
		return
	}
	stop := time.AfterFunc(timeout, func() { m.conn.Close() })
	defer stop.Stop()
	_ = m.c.Store(imap.UIDSetNum(imap.UID(q.UID)), &imap.StoreFlags{
		Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{flag},
	}, nil).Close()
}

func (m *mailbox) saveCopy(msg letter, draft bool) bool {
	m.finish()
	stop := time.AfterFunc(90*time.Second, func() { m.conn.Close() })
	defer stop.Stop()
	if len(m.folders) == 0 {
		m.discover()
	}
	role := "sent"
	flags := []imap.Flag{imap.FlagSeen}
	if draft {
		role = "drafts"
		flags = append(flags, imap.FlagDraft)
	}
	dest := m.find(role)
	if dest == "" {
		return false
	}
	if !draft {
		m.cache = readingCache{}
		if _, err := m.c.Select(dest, &imap.SelectOptions{ReadOnly: true}).Wait(); err != nil {
			return false
		}
		match, err := m.c.UIDSearch(&imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: "Message-ID", Value: msg.id}}}, nil).Wait()
		if err != nil {
			return false
		}
		if len(match.AllUIDs()) > 0 {
			return true
		}
	}
	cmd := m.c.Append(dest, int64(len(msg.raw)), &imap.AppendOptions{Flags: flags})
	if _, err := cmd.Write(msg.raw); err != nil {
		cmd.Close()
		return false
	}
	if cmd.Close() != nil {
		return false
	}
	_, err := cmd.Wait()
	return err == nil
}
