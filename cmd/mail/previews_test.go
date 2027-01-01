package main

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// All five messages are already in memory. Only the first four are on the
// current page. Any extra IMAP command or login caused by a preview fails.
func previewSession(t *testing.T) (*app, *mailbox, *testVault, request) {
	t.Helper()
	m := transcript(t, "MOVE", func(cmd string) string {
		t.Errorf("unexpected IMAP activity for cached previews: %s", cmd)
		return "# BAD unexpected\r\n"
	})
	if _, err := m.selectFolder("INBOX", true); err != nil {
		t.Fatal(err)
	}
	v := &testVault{c: credential{testAddress, dummy, 1}}
	a := &app{box: m, vault: tabVault{v, testAddress, 1}, account: testAddress, version: 1}
	a.connect = func(context.Context, credential) (inbox, error) {
		t.Error("preview opened another connection")
		return nil, errAuth
	}
	m.cache.sizes = make(map[uint32]int64)
	var rows []summary
	for i, raw := range []string{
		"Content-Type: text/plain; charset=utf-8\r\n\r\n  第一\t行\r\n第二\u202e行  ",
		"Content-Type: text/html\r\n\r\n<p>Visible</p><img src=\"https://img.example.org/art\">",
		"not yet prepared", "failed decode", "Content-Type: text/plain\r\n\r\nother page",
	} {
		uid := uint32(i + 1)
		if uid <= 4 {
			rows = append(rows, summary{UID: uid, size: int64(len(raw)), Unread: true})
			m.cache.sizes[uid] = int64(len(raw))
		}
		m.cache.remember(cachedLetter{uid: uid, raw: []byte(raw)})
		b := m.cache.find(uid)
		switch uid {
		case 3:
			// Deliberately leave the MIME result unavailable.
		case 4:
			b.ready.data.Store(&response{Body: raw, Error: "decode"})
		default:
			if r := b.prepare(); r.Error != "" {
				t.Fatal(r.Error)
			}
		}
	}
	m.cache.page = newPage(66, 65, 0, rows)
	return a, m, v, request{Op: "hint", Email: testAddress, Folder: "INBOX", Validity: 42, UID: 1, Background: true}
}

func TestPreviewOnlyVisiblePreparedBodies(t *testing.T) {
	a, m, _, q := previewSession(t)
	want := map[uint32]string{1: "第一 行 第二行", 2: "Visible"}
	for _, op := range []string{"hint", "ahead"} {
		q.Op = op
		r := a.handle(t.Context(), q)
		if r.Error != "" || !maps.Equal(r.Previews, want) {
			t.Fatal(op, r.Error, r.Previews)
		}
		if r.Body != "" || r.Mail != nil || r.View != nil || r.Receipt != 0 || a.images != nil || m.pending != nil || len(m.acknowledgements) != 0 {
			t.Fatal("preview exposed body or changed mailbox state")
		}
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "example.org") || strings.Contains(string(b), "mailasset-") {
			t.Fatal("image address or ticket exposed")
		}
	}
	for _, b := range m.cache.entries {
		if b.seen || b.claim != nil {
			t.Fatal("preview changed Seen", b.uid)
		}
	}
}

func TestPreviewPageBoundaries(t *testing.T) {
	a, m, _, q := previewSession(t)
	for name, edit := range map[string]func(*request){
		"other account": func(r *request) { r.Email = "other@icloud.com" },
		"other folder":  func(r *request) { r.Folder = "Stored" },
		"other page":    func(r *request) { r.Offset = 30 },
		"stale row":     func(r *request) { r.UID = 5 },
		"UIDVALIDITY":   func(r *request) { r.Validity++ },
		"search":        func(r *request) { r.Search = "demo" },
		"filtered":      func(r *request) { r.Filter = "unread" },
		"legacy":        func(r *request) { r.Background = false },
	} {
		t.Run(name, func(t *testing.T) {
			stale := q
			edit(&stale)
			if r := a.handle(t.Context(), stale); len(r.Previews) > 0 {
				t.Fatal("unexpected preview", r.Previews)
			}
		})
	}
	if r := m.withPreviews(q, fail("cancel")); len(r.Previews) > 0 {
		t.Fatal("content returned on error")
	}
	notHint := q
	notHint.Op = "pageHint"
	if r := m.withPreviews(notHint, response{}); len(r.Previews) > 0 {
		t.Fatal("preview attached to an unrelated operation")
	}
	m.cache.find(2).until = time.Now().Add(-time.Second)
	if r := m.withPreviews(q, response{}); len(r.Previews) != 1 || r.Previews[1] == "" {
		t.Fatal("expired body returned", r.Previews)
	}
	m.cache.page.until = time.Now().Add(-time.Second)
	if r := m.withPreviews(q, response{}); len(r.Previews) > 0 {
		t.Error("expired page returned", r.Previews)
	}
	m.invalidateMoved(imap.UIDSetNum(2))
	if r := m.withPreviews(q, response{}); len(r.Previews) > 0 {
		t.Fatal("invalidated page returned", r.Previews)
	}
}

func TestPreviewAfterPageSwitch(t *testing.T) {
	_, m, _, q := previewSession(t)
	q.Op = "ahead"
	m.cache.page = newPage(66, 65, 30, []summary{{UID: 5}})
	if r := m.withPreviews(q, response{}); len(r.Previews) > 0 {
		t.Fatal("late response for previous page returned content", r.Previews)
	}
	q.Offset = 30
	if r := m.withPreviews(q, response{}); !maps.Equal(r.Previews, map[uint32]string{5: "other page"}) {
		t.Fatal("preview did not follow the active page", r.Previews)
	}
}

func TestPreviewTabGeneration(t *testing.T) {
	for name, next := range map[string]credential{
		"replaced": {testAddress, dummy, 2},
		"switched": {"other@icloud.com", dummy, 1},
		"logout":   {},
	} {
		t.Run(name, func(t *testing.T) {
			a, m, v, q := previewSession(t)
			v.c = next
			if r := a.handle(t.Context(), q); r.Error != "changed" || len(r.Previews) != 0 || a.box != nil || len(m.cache.entries) != 0 {
				t.Fatal("stale tab retained the old credential generation", r.Error, r.Previews)
			}
		})
	}
}

func TestPreviewDoesNotWaitForMIME(t *testing.T) {
	a, m, _, q := previewSession(t)
	p := m.cache.find(3).ready
	started, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	go func() {
		defer close(done)
		p.once.Do(func() {
			close(started)
			<-resume
			p.data.Store(&response{Body: "now ready"})
		})
	}()
	<-started
	read := make(chan response, 1)
	go func() { read <- a.handle(t.Context(), q) }()
	select {
	case r := <-read:
		if r.Previews[1] == "" || r.Previews[3] != "" {
			t.Fatal("partial MIME snapshot", r.Previews)
		}
	case <-time.After(2 * time.Second):
		release()
		<-read
		t.Fatal("preview waited for pending MIME")
	}
	release()
	<-done
	if r := a.handle(t.Context(), q); r.Previews[3] != "now ready" {
		t.Fatal("completed MIME not published", r.Previews)
	}
}

func TestReplyFlagsFullAndMinimal(t *testing.T) {
	full := decodeRows([]*imapclient.FetchMessageBuffer{
		{UID: 9, Envelope: &imap.Envelope{Subject: "first"}, Flags: []imap.Flag{"\\aNsWeReD", "$FoRwArDeD", imap.FlagSeen}},
		{UID: 8, Envelope: &imap.Envelope{Subject: "second"}, Flags: []imap.Flag{imap.FlagFlagged}},
	}, summaryPage{}, false)
	if len(full) != 2 || !full[0].Answered || !full[0].Forwarded || full[0].Unread || full[1].Answered || full[1].Forwarded || !full[1].Starred {
		t.Fatal("incorrect envelope flags", full)
	}
	minimal := decodeRows([]*imapclient.FetchMessageBuffer{
		{UID: 8, Flags: []imap.Flag{imap.FlagAnswered}},
		{UID: 9, Flags: []imap.Flag{imap.FlagForwarded, imap.FlagFlagged}},
	}, newPage(10, 2, 0, full), true)
	if len(minimal) != 2 || minimal[0].Subject != "first" || minimal[0].Answered || !minimal[0].Forwarded || !minimal[0].Unread || !minimal[0].Starred ||
		minimal[1].Subject != "second" || !minimal[1].Answered || minimal[1].Forwarded || minimal[1].Starred || !full[0].Answered {
		t.Fatal("lightweight flag refresh failed", minimal)
	}
}

func TestPreviewTextLimit(t *testing.T) {
	if got := shortPreview(strings.Repeat("字", 256)); got != strings.Repeat("字", 96) {
		t.Fatal("truncated multibyte preview", got)
	}
	if got := shortPreview(strings.Repeat("a  ", 200)); got != strings.TrimSpace(strings.Repeat("a ", 48)) {
		t.Fatal("collapsed spaces should count towards the preview limit", got)
	}
}
