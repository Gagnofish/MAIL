package main

import (
	"context"
	"crypto/tls"
	"errors"
	"mime"
	"net"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/charset"
	"golang.org/x/net/html"
)

const (
	mailHost         = "imap.mail.me.com"
	pageSize  uint32 = 30
	rawLimit         = 20 << 20
	textLimit        = 135000
)

type mailbox struct {
	download         *downloadStream
	c                *imapclient.Client
	conn             net.Conn
	folders          []folder
	cache            readingCache
	pending          *imapTask
	warmed           <-chan cachedLetter
	acknowledgements []*imapTask
}

func (m *mailbox) close() {
	m.c.Close()
	m.finish()
	m.stopDownload()
	m.cache = readingCache{}
}

func connect(ctx context.Context, cred credential) (inbox, error) {
	dial := tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 14 * time.Second},
		Config:    &tls.Config{ServerName: mailHost, MinVersion: tls.VersionTLS12},
	}
	// iCloud supports a short IMAP username, and requires a full email
	// address for some accounts. Both attempts use the same Apple endpoint.
	name, _, _ := strings.Cut(cred.email, "@")
	for _, user := range []string{name, cred.email} {
		conn, err := dial.DialContext(ctx, "tcp", mailHost+":993")
		if err != nil {
			return nil, err
		}
		m, err := login(conn, user, cred.password)
		if err == nil {
			return m, nil
		}
		if !errors.Is(err, errAuth) {
			return nil, err
		}
	}
	return nil, errAuth
}

func login(conn net.Conn, user, password string) (*mailbox, error) {
	stop := time.AfterFunc(timeout, func() { conn.Close() })
	defer stop.Stop()
	c := imapclient.New(conn, &imapclient.Options{WordDecoder: &mime.WordDecoder{CharsetReader: charset.Reader}})
	err := c.WaitGreeting()
	if err == nil {
		err = c.Login(user, password).Wait()
	}
	if err != nil {
		c.Close()
		var status *imap.Error
		if errors.As(err, &status) && status.Type == imap.StatusResponseTypeNo &&
			(status.Code == "" || status.Code == imap.ResponseCodeAuthenticationFailed || status.Code == imap.ResponseCodeAuthorizationFailed || status.Code == imap.ResponseCodeExpired) {
			return nil, errAuth
		}
		return nil, err
	}
	return &mailbox{c: c, conn: conn}, nil
}

func (m *mailbox) query(q request) (response, error) {
	if m.download != nil && time.Now().After(m.download.expires) {
		m.stopDownload()
	}
	// Cached opens do not have to queue behind a previous Seen response.
	// Never pipeline unrelated FETCH/SELECT commands through the same set.
	if q.Folder == "" {
		q.Folder = "INBOX"
	}
	if q.Op == "read" && q.Validity != 0 && m.cache.validity == q.Validity &&
		m.cache.folder == q.Folder && m.c.Mailbox() != nil && m.readyToRead(q.UID) {
		return m.read(q, m.cache.readOnly)
	}
	m.finish()
	stop := time.AfterFunc(timeout, func() { m.conn.Close() })
	defer stop.Stop()
	if q.Op == "change" {
		if len(m.folders) == 0 && q.Change == "move" {
			m.discover()
		}
		return m.change(q)
	}
	var discovered func()
	if q.Op == "list" && (len(m.folders) == 0 || (q.Offset == 0 && q.Filter == "" && q.Search == "" && !q.Background)) {
		discovered = m.beginDiscovery()
	}
	box, err := m.selectFolder(q.Folder, q.Op == "list")
	if discovered != nil {
		discovered()
	}
	if err != nil {
		return response{}, err
	}
	if q.Op == "read" || q.Op == "download" {
		if box.UIDValidity != q.Validity {
			return response{}, errMissing
		}
		return m.read(q, box.ReadOnly)
	}
	total := box.NumMessages
	var uids []imap.UID
	filtered := q.Search != "" || q.Filter != ""
	if filtered && total > 0 {
		var criteria imap.SearchCriteria
		if q.Filter == "unread" {
			criteria.NotFlag = []imap.Flag{imap.FlagSeen}
		}
		if q.Filter == "starred" {
			criteria.Flag = []imap.Flag{imap.FlagFlagged}
		}
		if q.Search != "" {
			match := func(k string) imap.SearchCriteria {
				return imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: k, Value: q.Search}}}
			}
			pair := func(a, b string) imap.SearchCriteria {
				return imap.SearchCriteria{Or: [][2]imap.SearchCriteria{{match(a), match(b)}}}
			}
			criteria.Or = [][2]imap.SearchCriteria{{pair("From", "Subject"), pair("To", "Cc")}}
		}
		data, err := m.c.UIDSearch(&criteria, nil).Wait()
		if err != nil {
			return response{}, err
		}
		uids = data.AllUIDs()
		total = uint32(len(uids))
	}
	r := response{Total: total, Validity: box.UIDValidity, Folders: m.folders, Flags: slices.Contains(box.Flags, imap.FlagSeen), Move: m.c.Caps().Has(imap.CapMove)}
	if q.Offset >= total {
		m.cache.entries = nil
		m.cache.sizes = nil
		m.cache.plans = nil
		m.cache.page = summaryPage{}
		return r, nil
	}
	end := total - q.Offset
	start := end - min(end, pageSize)
	var nums imap.NumSet
	if filtered {
		nums = imap.UIDSetNum(uids[start:end]...)
	} else {
		var set imap.SeqSet
		set.AddRange(start+1, end)
		nums = set
	}
	// Immutable envelope fields are reusable within one UIDVALIDITY
	// generation. Ask only for flags when the page cannot have changed.
	page := m.cache.page
	minimal := !filtered && box.UIDNext != 0 && page.next == box.UIDNext && page.total == total && page.offset == q.Offset && len(page.rows) == int(end-start)
	fetch := func(full bool) ([]*imapclient.FetchMessageBuffer, error) {
		opt := &imap.FetchOptions{UID: true, Flags: true, RFC822Size: full, Envelope: full, InternalDate: full}
		if full {
			// Ask for the MIME tree in the same round trip. No file contents
			// or external images are fetched for the attachment indicator.
			opt.BodyStructure = &imap.FetchItemBodyStructure{Extended: true}
		}
		items, err := m.c.Fetch(nums, opt).Collect()
		if full && err != nil {
			// Some IMAP servers reject BODYSTRUCTURE on malformed mail.
			var status *imap.Error
			if errors.As(err, &status) {
				opt.BodyStructure = nil
				return m.c.Fetch(nums, opt).Collect()
			}
		}
		return items, err
	}
	items, err := fetch(!minimal)
	if err != nil {
		return response{}, err
	}
	if minimal && (len(items) != len(page.rows) || slices.ContainsFunc(items, func(item *imapclient.FetchMessageBuffer) bool {
		_, known := page.rows[uint32(item.UID)]
		return !known
	})) {
		minimal = false
		items, err = fetch(true)
		if err != nil {
			return response{}, err
		}
	}
	for _, item := range items {
		if minimal {
			row := page.rows[uint32(item.UID)]
			row.Unread = !slices.Contains(item.Flags, imap.FlagSeen)
			row.Starred = slices.Contains(item.Flags, imap.FlagFlagged)
			r.Messages = append(r.Messages, row)
			continue
		}
		env := item.Envelope
		if env == nil || item.UID == 0 {
			continue
		}
		from := imap.Address{}
		if len(env.From) > 0 {
			from = env.From[0]
		}
		to := ""
		if len(env.To) > 0 {
			to = short(env.To[0].Addr(), 320)
		}
		date := item.InternalDate
		if date.IsZero() {
			date = env.Date
		}
		var parts []sectionPart
		if item.RFC822Size >= splitThreshold {
			parts = planSections(item.BodyStructure)
		}
		r.Messages = append(r.Messages, summary{
			Attachment: hasAttachment(item.BodyStructure), parts: parts,
			size: item.RFC822Size, To: to, UID: uint32(item.UID), Name: short(from.Name, 256), From: short(from.Addr(), 320),
			Subject: short(env.Subject, 800), Date: date.Unix(),
			Unread: !slices.Contains(item.Flags, imap.FlagSeen), Starred: slices.Contains(item.Flags, imap.FlagFlagged),
		})
	}
	slices.SortFunc(r.Messages, func(a, b summary) int { return int(b.UID) - int(a.UID) })
	// Reconcile flags, including changes from another device. Discard
	// bodies outside the refreshed page, e.g. moved or deleted messages.
	m.cache.entries = slices.DeleteFunc(m.cache.entries, func(b cachedLetter) bool {
		return !slices.ContainsFunc(r.Messages, func(row summary) bool { return row.UID == b.uid })
	})
	m.cache.sizes = make(map[uint32]int64, len(r.Messages))
	m.cache.plans = make(map[uint32][]sectionPart)
	if !filtered {
		m.cache.page = summaryPage{next: box.UIDNext, total: total, offset: q.Offset, rows: make(map[uint32]summary, len(r.Messages))}
	}
	for _, row := range r.Messages {
		m.cache.sizes[row.UID] = row.size
		if len(row.parts) > 0 {
			m.cache.plans[row.UID] = row.parts
		}
		if !filtered {
			m.cache.page.rows[row.UID] = row
		}
		if b := m.cache.find(row.UID); b != nil {
			b.claim = nil
			b.seen = !row.Unread
		}
	}
	if box.UIDValidity != 0 && m.cacheableFolder(q.Folder) {
		m.warm(r.Messages)
	}
	return r, nil
}

func short(s string, n int) string {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= n {
		return s
	}
	for !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// Only inline text is returned. Never interpret HTML in the browser.
func plainHTML(s string) string {
	z := html.NewTokenizer(strings.NewReader(s))
	var out strings.Builder
	var skip, link string
	for {
		t := z.Next()
		if t == html.ErrorToken {
			return strings.TrimSpace(out.String())
		}
		if t == html.TextToken && skip == "" {
			out.Write(z.Text())
		}
		if t != html.StartTagToken && t != html.EndTagToken && t != html.SelfClosingTagToken {
			continue
		}
		tag, _ := z.TagName()
		name := string(tag)
		if skip != "" {
			if t == html.EndTagToken && name == skip {
				skip = ""
			}
			continue
		}
		switch name {
		case "a":
			if t == html.StartTagToken {
				link = ""
				for {
					key, value, more := z.TagAttr()
					href := string(value)
					if string(key) == "href" && len(href) <= 4096 && (strings.HasPrefix(href, "https://") || strings.HasPrefix(href, "http://")) {
						link = href
					}
					if !more {
						break
					}
				}
			} else if link != "" {
				if !strings.HasSuffix(out.String(), link) {
					out.WriteString(" (" + link + ")")
				}
				link = ""
			}
		case "script", "style", "title", "svg", "template", "iframe", "noscript":
			if t == html.StartTagToken {
				skip = name
			}
		case "p", "br", "div", "tr", "li", "h1", "h2", "h3", "hr", "section", "blockquote":
			if n := out.Len(); n > 0 && out.String()[n-1] != '\n' {
				out.WriteByte('\n')
			}
		case "td", "th":
			out.WriteByte(' ')
		}
	}
}
