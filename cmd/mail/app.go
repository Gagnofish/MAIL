package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Only setup accepts a fresh app password. All server endpoints are fixed locally.
type request struct {
	// Set only by the authenticated loopback handler. A JSON request
	// cannot supply a writer or opt the native pipe into binary mode.
	target      *fileTarget
	Language    string       `json:"language,omitempty"`
	Reset       bool         `json:"reset,omitempty"`
	Pick        uint64       `json:"pick,omitempty"`
	Quick       bool         `json:"quick,omitempty"`
	WaitRows    bool         `json:"waitRows,omitempty"`
	Scope       string       `json:"scope,omitempty"`
	Terms       []searchTerm `json:"terms,omitempty"`
	Since       string       `json:"since,omitempty"`
	Through     string       `json:"through,omitempty"`
	Page        bool         `json:"page,omitempty"`
	UIDs        []uint32     `json:"uids,omitempty"`
	Staged      string       `json:"staged,omitempty"`
	At          uint32       `json:"at,omitempty"`
	SendID      string       `json:"sendID,omitempty"`
	Chunked     bool         `json:"chunked,omitempty"`
	Block       []byte       `json:"block,omitempty"`
	Background  bool         `json:"background,omitempty"`
	Call        uint64       `json:"call,omitempty"`
	Receipt     uint64       `json:"receipt,omitempty"`
	AppPassword string       `json:"appPassword,omitempty"`
	Keys        []string     `json:"keys,omitempty"`
	Ticket      string       `json:"ticket,omitempty"`
	Folder      string       `json:"folder"`
	Destination string       `json:"destination"`
	Change      string       `json:"change"`
	Part        int          `json:"part"`
	Compose     *outgoing    `json:"compose"`
	Op          string       `json:"op"`
	Email       string       `json:"email"`
	Filter      string       `json:"filter"`
	Search      string       `json:"search"`
	Offset      uint32       `json:"offset"`
	UID         uint32       `json:"uid"`
	Validity    uint32       `json:"validity"`
}

type response struct {
	Language   string            `json:"language,omitempty"`
	Unseen     map[string]uint32 `json:"unseen,omitempty"`
	Previews   map[uint32]string `json:"previews,omitempty"`
	RetryMS    int64             `json:"retryMS,omitempty"`
	Partial    bool              `json:"partial,omitempty"`
	Cached     bool              `json:"cached,omitempty"`
	Purge      bool              `json:"purge,omitempty"`
	Star       bool              `json:"star,omitempty"`
	Separator  string            `json:"separator,omitempty"`
	Staged     string            `json:"staged,omitempty"`
	Estimated  int64             `json:"estimated,omitempty"`
	viewCtx    context.Context
	Next       string `json:"next,omitempty"`
	Progress   int    `json:"progress,omitempty"`
	updateWork func(context.Context) *updateStatus
	Update     *updateStatus `json:"update,omitempty"`

	cache     *imageCache
	syncSeen  *imapTask
	checkSeen *imapTask
	Receipt   uint64 `json:"receipt,omitempty"`
	batch     []source
	View      *view          `json:"view,omitempty"`
	Images    []picture      `json:"images,omitempty"`
	Failures  []imageFailure `json:"failures,omitempty"`
	Seen      bool           `json:"seen,omitempty"`
	Folders   []folder       `json:"folders,omitempty"`
	Flags     bool           `json:"flags,omitempty"`
	Move      bool           `json:"move,omitempty"`
	Mail      *details       `json:"mail,omitempty"`
	File      *file          `json:"file,omitempty"`
	Warning   string         `json:"warning,omitempty"`
	Error     string         `json:"error,omitempty"`
	Email     string         `json:"email,omitempty"`
	Total     uint32         `json:"total,omitempty"`
	Validity  uint32         `json:"validity,omitempty"`
	Messages  []summary      `json:"messages,omitempty"`
	Body      string         `json:"body,omitempty"`
	Clipped   bool           `json:"clipped,omitempty"`
}

type summary struct {
	Answered   bool `json:"answered"`
	Forwarded  bool `json:"forwarded"`
	Attachment bool `json:"attachment,omitempty"`
	parts      []sectionPart
	size       int64
	To         string `json:"to,omitempty"`
	UID        uint32 `json:"uid"`
	Name       string `json:"name"`
	From       string `json:"from"`
	Subject    string `json:"subject"`
	Date       int64  `json:"date"`
	Unread     bool   `json:"unread"`
	Starred    bool   `json:"starred"`
}

type credential struct {
	email    string
	password string
	version  int64
}

type vault interface {
	load() (credential, error)
	save(credential) error
	forget() error
}

type inbox interface {
	query(request) (response, error)
	close()
}

type app struct {
	language string // portable mode, for this process only
	reads    readerState
	sendIDs  []string
	upload   *uploadBuffer
	updates  *updater
	cache    *imageCache
	sync.Mutex
	vault     vault
	connect   func(context.Context, credential) (inbox, error)
	box       inbox
	version   int64
	account   string
	images    *imageQueue
	receipt   uint64
	seenTasks map[uint64]*imapTask
}

var (
	address     = regexp.MustCompile(`^[a-z0-9][a-z0-9._+-]{0,63}@(icloud\.com|me\.com|mac\.com)$`)
	appPassword = regexp.MustCompile(`^[a-zA-Z0-9]{4}(-[a-zA-Z0-9]{4}){3}$`)

	errAuth    = errors.New("authentication failed")
	errMissing = errors.New("message missing")
)

func (a *app) disconnect() {
	if file := a.reads.file; file != nil {
		file.cancel()
		a.reads.file = nil
	}
	a.dropMailbox()
}

// Losing the inbox connection is different from signing out. A file may
// already be continuing on its own authenticated read-only connection.
func (a *app) dropMailbox() {
	a.reads.interrupt()
	a.reads.release()
	a.reads = readerState{file: a.reads.file}
	a.dropUpload()
	if a.box != nil {
		a.box.close()
	}
	a.box = nil
	if a.reads.file == nil {
		a.account = ""
	}
	a.seenTasks = nil
	a.cache = nil
	a.stopPictures()
}

func fail(code string) response { return response{Error: code} }

// Serialize state changes per window. Re-read the vault before every mailbox
// operation so another instance cannot keep using a forgotten credential.
func (a *app) handle(ctx context.Context, q request) response {
	switch q.Op {
	case "updateStatus", "updateAuto", "updateCheck", "updateInstall", "updateOn", "updateOff":
		return response{updateWork: func(ctx context.Context) *updateStatus { return a.updates.run(ctx, q.Op) }}
	}
	if q.Op == "ping" {
		return response{}
	}
	a.Lock()
	defer a.Unlock()
	if q.Op == "language" {
		if q.Language != "en" && q.Language != "zh-CN" {
			return fail("input")
		}
		if a.updates != nil && a.updates.dir != "" {
			if err := saveLanguage(a.updates.dir, q.Language); err != nil {
				return fail("disk")
			}
		}
		a.language = q.Language
		return response{Language: q.Language}
	}
	q.Email = strings.ToLower(strings.TrimSpace(q.Email))
	q.Search = strings.TrimSpace(q.Search)
	if q.Folder == "" {
		q.Folder = "INBOX"
	}
	for _, s := range []string{q.Folder, q.Destination} {
		if len(s) > 1024 || strings.ContainsAny(s, "\x00\r\n") {
			return fail("input")
		}
	}
	if len(q.Search) > 400 || strings.ContainsAny(q.Search, "\x00\r\n") {
		return fail("input")
	}
	switch q.Op {
	case "forget":
		c, err := a.vault.load()
		if err != nil {
			return fail("vault")
		}
		if c.email != "" && c.email != q.Email {
			return fail("changed")
		}
		a.disconnect()
		if err := a.vault.forget(); err != nil {
			return fail("vault")
		}
		return response{}
	case "setup":
		if !address.MatchString(q.Email) {
			return fail("address")
		}
		c := credential{email: q.Email, password: strings.TrimSpace(q.AppPassword)}
		if !appPassword.MatchString(c.password) {
			return fail("format")
		}
		box, err := a.connect(ctx, c)
		if err != nil {
			return mailFailure(err)
		}
		if ctx.Err() != nil {
			box.close()
			return fail("cancel")
		}
		if err := a.vault.save(c); err != nil {
			box.close()
			return fail("vault")
		}
		a.disconnect()
		saved, err := a.vault.load()
		if err != nil || saved.email != c.email || saved.password != c.password {
			box.close()
			return fail("vault")
		}
		a.box, a.account, a.version = box, c.email, saved.version
		return response{Email: c.email}
	case "send", "draft", "estimate":
		if q.Compose == nil {
			return fail("input")
		}
	case "read", "headers", "download", "stageAttachment", "change", "pictures", "cancelPictures", "hint":
		if q.UID == 0 || q.Validity == 0 {
			return fail("missing")
		}
	case "list", "pageHint", "folder", "expand", "ahead":
		if !q.validFilter() {
			return fail("input")
		}
	case "state", "receipt", "upload", "discardUpload":
	default:
		return fail("input")
	}

	c, err := a.vault.load()
	if err != nil {
		a.disconnect()
		return fail("vault")
	}
	if c.email != a.account || c.version != a.version {
		a.disconnect()
	}
	if q.Op == "state" {
		return response{Email: c.email, Language: a.interfaceLanguage()}
	}
	if c.email == "" || q.Email != c.email {
		return fail("changed")
	}
	if !address.MatchString(c.email) || !appPassword.MatchString(c.password) {
		return fail("auth")
	}

	switch q.Op {
	case "estimate":
		// Use only metadata and message text. Do not bind uploads or open
		// a network connection for estimates, even for forwarded mail.
		msg, code := buildLetter(c.email, q.Compose, false, true)
		return response{Estimated: msg.estimated, Error: code}
	case "cancelPictures":
		if a.images.matches(q) {
			a.stopPictures()
		}
		return response{}
	case "upload":
		a.account, a.version = c.email, c.version
		return a.acceptBlock(q)
	case "discardUpload":
		if a.upload != nil && a.upload.ticket == q.Ticket {
			a.dropUpload()
		}
		return response{}
	case "send", "draft":
		if q.Op == "send" && q.SendID != "" {
			if len(q.SendID) > 64 {
				return fail("input")
			}
			if !a.reserveSend(q.SendID) {
				return fail("uncertain")
			}
		}
		if q.Ticket != "" {
			if a.upload == nil || a.upload.ticket != q.Ticket {
				return fail("attachment")
			}
			defer a.dropUpload()
			if !a.bindUpload(q) {
				return fail("attachment")
			}
		}
		return a.submit(ctx, c, q)
	}
	if q.Op == "expand" || q.Op == "ahead" {
		m, ok := a.box.(*mailbox)
		if !ok {
			return response{Warning: "refresh"}
		}
		if q.Op == "expand" {
			return a.expandInbox(ctx, m, c, q)
		}
		return m.withPreviews(q, m.aheadFrom(q, a.prefetchSource(m, c, q)))
	}
	if q.Op == "pageHint" {
		if m, ok := a.box.(*mailbox); ok && !m.prefetchPage(q) {
			return response{Warning: "busy"}
		}
		return response{}
	}
	if q.Op == "hint" {
		if m, ok := a.box.(*mailbox); ok {
			return m.withPreviews(q, m.hintFrom(q, a.prefetchSource(m, c, q)))
		}
		return response{}
	}
	if q.Op == "receipt" {
		task := a.seenTasks[q.Receipt]
		if task == nil {
			return fail("missing")
		}
		delete(a.seenTasks, q.Receipt)
		return response{checkSeen: task}
	}
	if q.Op == "pictures" {
		if !a.images.matches(q) {
			return fail("missing")
		}
		if a.cache == nil {
			a.cache = &imageCache{}
		}
		r := a.images.selectKeys(q.Keys)
		r.cache = a.cache
		r.viewCtx = a.images.ctx
		return r
	}
	if q.Op == "read" {
		if !a.reads.begin(q.Pick) {
			return fail("cancel")
		}
		a.reads.uid = q.UID
		a.stopPictures()
	}
	if q.target != nil && q.Op == "download" && q.Chunked && q.Ticket == "" && q.Offset == 0 {
		if m, ok := a.box.(*mailbox); ok && m.selected(q) {
			if result, handled := a.streamAttachment(ctx, m, c, q); handled {
				return result
			}
		}
	}
	if file := a.reads.file; q.Op == "list" && q.Background && file != nil && file.spare == nil {
		// Never enqueue a periodic full refresh behind a long literal.
		// The page will run it when the download queue becomes idle.
		return response{Warning: "downloading"}
	}
	// Explicit navigation supersedes an unfinished open. An in-place
	// refresh or flag edit on another row does not change the selection.
	changedFolder := a.reads.other != nil && a.reads.other.folder != q.Folder
	navigating := q.Op == "list" && !q.Background && (q.Reset || q.Page || q.Quick || changedFolder)
	if navigating {
		a.stopPictures()
	}
	affectsRead := q.Op == "change" && q.Change != "star" && q.Change != "unstar" &&
		(q.UID == a.reads.uid || slices.Contains(q.UIDs, a.reads.uid))
	if q.Op == "folder" || navigating || affectsRead {
		a.reads.interrupt()
		if q.Op == "folder" || changedFolder || (affectsRead && a.reads.other != nil && a.reads.other.busy()) {
			a.reads.release()
		}
	}
	if m, ok := a.box.(*mailbox); ok && q.inboxPoll() {
		if refreshed, handled := a.pollInbox(ctx, m, c, q); handled {
			return refreshed
		}
	}
	stage := q.Op == "stageAttachment"
	if stage {
		if !a.canStage(q) {
			return fail("attachment")
		}
		q.Op, q.Chunked = "download", true
	}
	// Retry only safe reads on stale connections. Setting Seen is idempotent.
	reused := a.box != nil && q.Op != "change" && q.Op != "folder"
	firstAttempt := true
	for {
		if a.box == nil {
			box, err := a.connect(ctx, c)
			if err != nil {
				return mailFailure(err)
			}
			a.box, a.account, a.version = box, c.email, c.version
		}
		var r response
		var err error
		if m, ok := a.box.(*mailbox); ok && q.Op == "read" && q.Pick != 0 && m.selected(q) {
			r, err = a.readClick(ctx, m, c, q)
		} else {
			r, err = a.box.query(q)
		}
		if err == nil {
			if stage {
				return a.stageBlock(q, r)
			}
			if r.Error == "" && affectsRead && (q.Change == "move" || q.Change == "purge") {
				a.stopPictures()
			}
			if r.syncSeen != nil {
				a.receipt++
				r.Receipt = a.receipt
				if a.seenTasks == nil {
					a.seenTasks = make(map[uint64]*imapTask)
				}
				a.seenTasks[a.receipt] = r.syncSeen
				if a.receipt > 64 {
					delete(a.seenTasks, a.receipt-64)
				}
			}
			if q.Op == "read" {
				if r.View != nil {
					a.openPictures(q, r.View)
				}
				if q.Pick != 0 && r.Mail != nil {
					a.prepareFileReader(c, r.Mail.Files)
				}
			}
			return r
		}
		if errors.Is(err, errMissing) {
			return fail("missing")
		}
		a.dropMailbox()
		// A server may disconnect after LOGIN when it sees an early
		// SELECT. The next dial is ordinary, without a pipeline.
		retryOpen := firstAttempt && q.Op == "list" && q.Quick && errors.Is(err, errOpeningLost)
		if (!reused && !retryOpen) || ctx.Err() != nil {
			return mailFailure(err)
		}
		reused, firstAttempt = false, false
	}
}

func mailFailure(err error) response {
	if errors.Is(err, errAuth) {
		return fail("auth")
	}
	return fail("network")
}

func (a *app) dispatch(ctx context.Context, data []byte) []byte {
	_, r := a.prepare(ctx, data)
	return r.encode(ctx)
}

func (a *app) prepare(ctx context.Context, data []byte) (uint64, response) {
	var q request
	r := fail("input")
	if json.Unmarshal(data, &q) == nil {
		r = a.handle(ctx, q)
	}
	return q.Call, r
}
func (r response) encode(ctx context.Context) []byte {
	if r.updateWork != nil {
		r.Update = r.updateWork(ctx)
	}
	if task := r.checkSeen; task != nil {
		select {
		case <-ctx.Done():
			return []byte(`{"error":"cancel"}`)
		case <-task.done:
			r.Seen = task.err == nil
			if !r.Seen {
				r.Warning = "unseen"
			}
		}
	}
	if len(r.batch) > 0 || r.viewCtx != nil {
		r.loadBatch(ctx, imageClient)
	}
	out, _ := json.Marshal(r)
	if len(out) > requestLimit && r.View != nil {
		// A very large layout must not make the text itself unreadable.
		r.View.Images = nil
		r.Clipped = true
		out, _ = json.Marshal(r)
		if len(out) > requestLimit {
			r.View = nil
			out, _ = json.Marshal(r)
		}
	}
	if len(out) > requestLimit {
		return []byte(`{"error":"large"}`)
	}
	return out
}

const timeout = 40 * time.Second
