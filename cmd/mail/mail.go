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
	mailHost        = "imap.mail.me.com"
	pageSize uint32 = 30
	rawLimit        = 20 << 20
	// Measured in UTF-8 bytes. Leave room in the 500,000-byte composer
	// for forwarding details even when the original contains CJK text.
	textLimit = 384 << 10
)

type mailbox struct {
	opening          *inboxSelection
	direct           *clickJob
	warmSignals      map[uint32]chan struct{}
	warmSource       *mailbox
	warmDelay        time.Duration
	applyFolders     func()
	foldersDone      <-chan struct{}
	warming          []imap.UID
	tail             *inboxTail
	afterTask        func()
	separator        string
	download         *downloadStream
	c                *imapclient.Client
	conn             net.Conn
	folders          []folder
	discoveredAt     time.Time
	unseen           map[string]uint32
	skipListStatus   bool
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

func (p *imapProfile) connect(ctx context.Context, cred credential) (inbox, error) {
	dial := tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 14 * time.Second, FallbackDelay: 100 * time.Millisecond},
		Config:    p.tlsConfig(cred),
	}
	return p.authenticate(ctx, cred, func(user string) (inbox, error) {
		conn, err := dial.DialContext(ctx, "tcp", mailHost+":993")
		if err != nil {
			return nil, err
		}
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		defer stop()
		m, err := loginFor(ctx, conn, user, cred.password)
		if err != nil {
			return nil, err
		}
		return m, nil
	})
}

func loginFor(ctx context.Context, conn net.Conn, user, password string) (*mailbox, error) {
	stop := time.AfterFunc(timeout, func() { conn.Close() })
	defer stop.Stop()
	c := imapclient.New(conn, &imapclient.Options{WordDecoder: &mime.WordDecoder{CharsetReader: charset.Reader}})
	m := &mailbox{c: c, conn: conn}
	err := c.WaitGreeting()
	if err == nil {
		auth := c.Login(user, password)
		// Like go-imap's pipelining example, issue the known selection
		// before waiting for LOGIN. No FETCH is sent until both succeed.
		if readOnly, ok := ctx.Value(inboxKey{}).(bool); ok && ctx.Err() == nil {
			m.openInbox(readOnly, true)
		}
		err = auth.Wait()
		if m.opening != nil {
			m.opening.at = time.Now()
		}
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
	return m, nil
}

func (m *mailbox) query(q request) (response, error) {
	if m.download != nil && time.Now().After(m.download.expires) {
		m.stopDownload()
	}
	if q.Folder == "" {
		q.Folder = "INBOX"
	}
	if q.Op == "download" && q.Ticket == "" && q.Offset == 0 && m.selected(q) {
		b := m.cache.find(q.UID)
		if index, ok := b.fileIndex(q.Part); ok {
			m.stopDownload()
			return m.downloadBytes(q, b.raw, index)
		}
	}
	if q.Op == "read" && q.Validity != 0 && m.cache.validity == q.Validity && m.cache.folder == q.Folder && m.c.Mailbox() != nil {
		if m.readyToRead(q.UID) {
			return m.read(q, m.cache.readOnly)
		}
		// Disjoint UID FETCH commands can be pipelined. Never overlap with a
		// sequence-number FETCH or another FETCH for the same message.
		_, inHead := m.cache.page.rows[q.UID]
		if m.direct == nil && (m.tail == nil || inHead) && !m.structureBusy(q.UID) &&
			(m.pending == nil || (m.warmed != nil && !slices.Contains(m.warming, imap.UID(q.UID)))) &&
			len(m.acknowledgements) < 16 && m.seenWait(q.UID) == nil {
			stop := time.AfterFunc(timeout, func() { m.conn.Close() })
			defer stop.Stop()
			return m.read(q, m.cache.readOnly)
		}
	}
	quick := q.Op == "list" && q.Quick && q.Folder == "INBOX" && !q.filtered() && q.Offset == 0
	if quick && m.cache.folder == q.Folder {
		current := q
		current.Validity = m.cache.validity
		m.idle()
		if r, ok := m.cachedPage(current); ok {
			return r, nil
		}
	}
	if q.paging() {
		m.idle()
		if r, ok := m.cachedPage(q); ok {
			return r, nil
		}
	}
	parallelPage := q.paging() && m.pageDuringPreview(q)
	if !parallelPage {
		m.finish()
		if q.paging() {
			if r, ok := m.cachedPage(q); ok {
				return r, nil
			}
		}
	}
	stop := time.AfterFunc(timeout, func() { m.conn.Close() })
	defer stop.Stop()
	if q.Op == "folder" {
		return m.manage(q)
	}
	if q.Op == "change" {
		if len(m.folders) == 0 && (q.Change == "move" || q.Change == "purge") {
			m.discover()
		}
		return m.change(q)
	}
	var box *imap.SelectData
	var err error
	var discovered func()
	// Searches always ask the server for matching UIDs. A recently selected
	// folder on this same connection needs no preceding SELECT for that.
	// The explicit refresh button, reconnect and old clients stay on the
	// full path. Count changes never suppress the UID SEARCH itself.
	navigate := q.Op == "list" && q.Reset && !q.Background && !quick && len(m.folders) != 0
	searchSelected := navigate && q.filtered() && m.selected(q) && time.Since(m.cache.selectedAt) < time.Minute
	if quick {
		// Don't let a post-LOGIN CAPABILITY round trip delay SELECT.
		box, err = m.selectFolder(q.Folder, true)
		if err == nil {
			if box.UIDValidity != 0 && box.NumMessages > 0 {
				return m.firstScreen(box)
			}
			discovered = m.beginDiscovery()
		}
	} else {
		// Listing all folders with counters can take longer than the
		// actual search. Reuse the directory, never the search results.
		recentFolders := navigate && time.Since(m.discoveredAt) < time.Minute && m.known(q.Folder)
		if q.Op == "list" && (len(m.folders) == 0 || (!recentFolders && !q.paging() && !q.Background)) {
			discovered = m.beginDiscovery()
		}
		reuse := parallelPage || q.paging() && m.recentPage(q)
		box, err = m.selectFolder(q.Folder, q.Op == "list" && !reuse && !searchSelected)
	}
	if discovered != nil {
		discovered()
	}
	if err != nil {
		return response{}, err
	}
	if q.Op == "headers" {
		if box.UIDValidity != q.Validity {
			return response{}, errMissing
		}
		return m.headers(q.UID)
	}
	if q.Op == "read" || q.Op == "download" {
		if box.UIDValidity != q.Validity {
			return response{}, errMissing
		}
		return m.read(q, box.ReadOnly)
	}
	total := box.NumMessages
	var uids []imap.UID
	var checked summaryPage
	filtered := q.filtered()
	if filtered {
		criteria, ok := q.searchCriteria()
		if !ok {
			return fail("input"), nil
		}
		if total > 0 || searchSelected {
			uids, checked, err = m.searchWithPage(q, &criteria, searchSelected)
			if err != nil {
				return response{}, err
			}
			total = uint32(len(uids))
		}
	}
	r := m.listResponse(box, total)
	// A background flag check may keep other pages only while the
	// selected generation, count and UIDNEXT are all unchanged.
	if !q.paging() && (filtered || !q.Background || box.UIDNext == 0 || box.UIDNext != m.cache.page.next || total != m.cache.page.total) {
		m.cache.pages = nil
	}
	if checked.rows != nil {
		m.cache.keepPage(checked)
		m.applySeen(checked.messages)
	}
	if q.Offset >= total {
		if !filtered && total == 0 {
			m.cache.entries = nil
		}
		m.cache.sizes = nil
		m.cache.plans = nil
		m.cache.page = summaryPage{}
		return r, nil
	}
	end := total - q.Offset
	start := end - min(end, pageSize)
	var nums imap.NumSet
	if filtered {
		if matches := checked.matching(uids[start:end]); matches != nil {
			r.Messages = matches
			m.cache.page = summaryPage{}
			m.activate(matches, true)
			return r, nil
		}
		nums = imap.UIDSetNum(uids[start:end]...)
	} else {
		var set imap.SeqSet
		set.AddRange(start+1, end)
		nums = set
	}
	// Immutable envelope fields are reusable within one UIDVALIDITY
	// generation. Ask only for flags when the page cannot have changed.
	page := m.cache.page
	minimal := !filtered && !page.partial && box.UIDNext != 0 && page.next == box.UIDNext && page.total == total && page.offset == q.Offset && len(page.rows) == int(end-start)
	fetch := func(full bool) ([]*imapclient.FetchMessageBuffer, error) {
		opt := listOptions(full)
		if !full {
			return collectFlags(m.c.Fetch(nums, opt))
		}
		items, err := m.c.Fetch(nums, opt).Collect()
		if err != nil {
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
	if minimal && !m.validSnapshot(page, items) {
		minimal = false
		items, err = fetch(true)
		if err != nil {
			return response{}, err
		}
	}
	r.Messages = decodeRows(items, page, minimal)
	if !filtered {
		if !q.paging() && m.cache.page.offset == q.Offset {
			m.cache.entries = slices.DeleteFunc(m.cache.entries, func(b cachedLetter) bool {
				_, wasHere := m.cache.page.rows[b.uid]
				return wasHere && !slices.ContainsFunc(r.Messages, func(row summary) bool { return row.UID == b.uid })
			})
		}
		m.cache.page = newPage(box.UIDNext, total, q.Offset, slices.Clone(r.Messages))
		m.cache.keepPage(m.cache.page)
	} else {
		if checked.rows != nil {
			checked.reconcileRows(r.Messages)
		}
		m.cache.page = summaryPage{}
	}
	m.activate(r.Messages, true)
	return r, nil
}

type searchTerm struct {
	Text  string `json:"text"`
	Scope string `json:"scope,omitempty"`
}

func (t searchTerm) valid() bool {
	if len(t.Text) > 400 || strings.TrimSpace(t.Text) == "" || strings.ContainsAny(t.Text, "\x00\r\n") {
		return false
	}
	switch t.Scope {
	case "", "From", "Subject", "To", "Cc", "Body":
		return true
	}
	return false
}

func (q request) filtered() bool {
	return q.Search != "" || len(q.Terms) > 0 || q.Filter != "" || q.Since != "" || q.Through != ""
}

func (q request) validFilter() bool {
	// Keep the complete command bounded, including expansion of the default
	// scope into four header matches. Additional terms are ANDed by SEARCH.
	if len(q.Terms) > 3 || q.Search != "" && !(searchTerm{q.Search, q.Scope}).valid() {
		return false
	}
	for _, term := range q.Terms {
		if !term.valid() {
			return false
		}
	}
	switch q.Filter {
	case "", "read", "unread", "starred", "readStarred", "unreadStarred":
		return true
	}
	return false
}

func (q request) searchCriteria() (imap.SearchCriteria, bool) {
	var c imap.SearchCriteria
	if !q.validFilter() {
		return c, false
	}
	if q.Filter == "unread" || q.Filter == "unreadStarred" {
		c.NotFlag = []imap.Flag{imap.FlagSeen}
	}
	if q.Filter == "read" || q.Filter == "readStarred" {
		c.Flag = []imap.Flag{imap.FlagSeen}
	}
	if q.Filter == "starred" || q.Filter == "unreadStarred" || q.Filter == "readStarred" {
		c.Flag = append(c.Flag, imap.FlagFlagged)
	}
	for _, target := range []struct {
		str string
		dst *time.Time
	}{{q.Since, &c.Since}, {q.Through, &c.Before}} {
		if target.str == "" {
			continue
		}
		date, err := time.Parse(time.DateOnly, target.str)
		if err != nil || date.Year() < 1 || date.Year() > 9998 {
			return c, false
		}
		if target.dst == &c.Before {
			date = date.AddDate(0, 0, 1)
		}
		*target.dst = date
	}
	if !c.Before.IsZero() && !c.Since.Before(c.Before) {
		return c, false
	}
	add := func(term searchTerm) {
		match := func(k string) imap.SearchCriteria {
			return imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: k, Value: term.Text}}}
		}
		switch term.Scope {
		case "From", "Subject", "To", "Cc":
			c.Header = append(c.Header, imap.SearchCriteriaHeaderField{Key: term.Scope, Value: term.Text})
		case "Body":
			c.Body = append(c.Body, term.Text)
		case "":
			pair := func(a, b string) imap.SearchCriteria {
				return imap.SearchCriteria{Or: [][2]imap.SearchCriteria{{match(a), match(b)}}}
			}
			c.Or = append(c.Or, [2]imap.SearchCriteria{pair("From", "Subject"), pair("To", "Cc")})
		}
	}
	for _, term := range q.Terms {
		add(term)
	}
	if q.Search != "" {
		add(searchTerm{q.Search, q.Scope})
	}
	return c, true
}

func decodeRows(items []*imapclient.FetchMessageBuffer, page summaryPage, minimal bool) []summary {
	var r response
	for _, item := range items {
		if minimal {
			row := page.rows[uint32(item.UID)]
			row.Unread = !slices.Contains(item.Flags, imap.FlagSeen)
			row.Starred = slices.Contains(item.Flags, imap.FlagFlagged)
			row.Answered, row.Forwarded = replyFlags(item.Flags)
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
		answered, forwarded := replyFlags(item.Flags)
		r.Messages = append(r.Messages, summary{
			Answered: answered, Forwarded: forwarded,
			Attachment: hasAttachment(item.BodyStructure), parts: knownPlan(item.BodyStructure, item.RFC822Size),
			size: item.RFC822Size, To: to, UID: uint32(item.UID), Name: short(from.Name, 256), From: short(from.Addr(), 320),
			Subject: short(env.Subject, 800), Date: date.Unix(),
			Unread: !slices.Contains(item.Flags, imap.FlagSeen), Starred: slices.Contains(item.Flags, imap.FlagFlagged),
		})
	}
	slices.SortFunc(r.Messages, func(a, b summary) int { return int(b.UID) - int(a.UID) })
	return r.Messages
}

func (m *mailbox) activate(rows []summary, fresh bool) {
	m.activateRows(rows, fresh, false)
}

func (m *mailbox) activateRows(rows []summary, fresh, first bool) warmTrees {
	if m.cache.aheadOffset != m.cache.page.offset || fresh {
		m.cache.tried = nil
		m.cache.aheadCount = 0
		m.cache.aheadOffset = m.cache.page.offset
	}
	m.cache.sizes = make(map[uint32]int64, len(rows))
	m.cache.plans = make(map[uint32][]sectionPart)
	for _, row := range rows {
		m.cache.sizes[row.UID] = row.size
		if row.parts != nil {
			m.cache.plans[row.UID] = row.parts
		}
		if b := m.cache.find(row.UID); fresh && b != nil {
			b.claim = nil
			b.seen = !row.Unread
		}
	}
	if m.cache.validity != 0 && m.cacheableFolder(m.cache.folder) && m.pending == nil && m.direct == nil && !m.structuresPending() && len(m.acknowledgements) == 0 {
		if first {
			// An ascending response must not put older bodies before the
			// newest message, even on a short or already completed page.
			trees := make(warmTrees)
			// Keep the lead message ahead of speculative neighboring
			// bodies. On large mail, startStructures will request just
			// its display parts. The regular sweep fills in neighbors.
			if len(rows) > 0 && rows[0].size <= hintLimit {
				group := rows[:min(len(rows), 3)]
				if m.tail != nil || len(rows) <= int(firstRows) {
					group = lightGroup(group)
				}
				m.warmBatch(m, group, warmLimit, true, trees)
			}
			return trees
		}
		m.warm(rows)
	}
	return nil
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
