package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Hold the first PEEK on the wire. All ordering assertions use the server
// or a returned response as a barrier, not timing assumptions about IMAP.
type blockedReader struct {
	t       *testing.T
	a       *app
	m       *mailbox
	v       *testVault
	release func()
	started chan struct{}
	workers sync.WaitGroup
	events  []string // written by transcript, inspected after the last receipt
}

func newBlockedReader(t *testing.T) *blockedReader {
	t.Helper()
	allow := make(chan struct{})
	f := &blockedReader{t: t, release: sync.OnceFunc(func() { close(allow) }), started: make(chan struct{})}
	f.m = transcript(t, "MOVE", func(cmd string) string {
		var uid uint32
		if n, _ := fmt.Sscanf(cmd, "UID FETCH %d ", &uid); n == 1 && strings.Contains(cmd, "BODY.PEEK[]<") {
			f.events = append(f.events, fmt.Sprintf("peek %d", uid))
			if len(f.events) == 1 {
				close(f.started)
				<-allow
			}
			raw := fmt.Sprintf("Content-Type: text/html\r\n\r\n<p>body %d</p><img src=https://images.example.org/%d>", uid, uid)
			return fmt.Sprintf("* %d FETCH (UID %d FLAGS () RFC822.SIZE %d BODY[]<0> {%d}\r\n%s)\r\n", uid, uid, len(raw), len(raw), raw)
		}
		if n, _ := fmt.Sscanf(cmd, "UID STORE %d ", &uid); n == 1 && strings.HasSuffix(cmd, ` +FLAGS.SILENT (\Seen)`) {
			f.events = append(f.events, fmt.Sprintf("seen %d", uid))
			return "# OK marked\r\n"
		}
		return ""
	})
	if _, err := f.m.selectFolder("INBOX", true); err != nil {
		t.Fatal(err)
	}
	f.v = &testVault{c: credential{testAddress, dummy, 1}}
	f.a = &app{vault: f.v, box: f.m, account: testAddress, version: 1}
	t.Cleanup(func() {
		f.release()
		f.workers.Wait()
		f.a.stopPictures()
	})
	return f
}

func (f *blockedReader) click(ctx context.Context, pick uint64, uid uint32) <-chan response {
	q := request{Op: "read", Pick: pick, UID: uid, Email: testAddress, Folder: "INBOX", Validity: 42}
	out := make(chan response, 1)
	f.workers.Go(func() { out <- f.a.handle(ctx, q) })
	return out
}

func (f *blockedReader) first(ctx context.Context) <-chan response {
	f.t.Helper()
	ch := f.click(ctx, 1, 1)
	select {
	case <-f.started:
	case <-time.After(3 * time.Second):
		f.t.Fatal("initial read not on wire")
	}
	return ch
}

func (f *blockedReader) result(ch <-chan response, code string) response {
	f.t.Helper()
	select {
	case r := <-ch:
		if r.Error != code {
			f.t.Fatalf("error %q, want %q", r.Error, code)
		}
		if code != "" && (r.Body != "" || r.View != nil || r.Receipt != 0 || r.Seen || r.Mail != nil) {
			f.t.Fatal("abandoned read exposed content or changed flags")
		}
		return r
	case <-time.After(3 * time.Second):
		f.t.Fatal("read held behind an unrelated IMAP response")
		return response{}
	}
}

func (f *blockedReader) confirmed(r response, uid uint32, events ...string) {
	f.t.Helper()
	if r.Body != fmt.Sprintf("body %d", uid) || r.Receipt == 0 || r.Seen {
		f.t.Fatalf("wrong body or missing receipt for %d", uid)
	}
	ack := f.a.handle(f.t.Context(), request{Op: "receipt", Email: testAddress, Receipt: r.Receipt})
	if ack.checkSeen == nil {
		f.t.Fatal("receipt is not registered")
	}
	select {
	case <-ack.checkSeen.done:
		if err := ack.checkSeen.err; err != nil {
			f.t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		f.t.Fatal("missing Seen confirmation")
	}
	if !slices.Equal(f.events, events) {
		f.t.Fatalf("IMAP operations %v, want %v", f.events, events)
	}
}

func TestReadClickSameUID(t *testing.T) {
	f := newBlockedReader(t)
	first := f.first(t.Context())
	second := f.click(t.Context(), 2, 1)
	f.result(first, "cancel")
	f.release()
	f.confirmed(f.result(second, ""), 1, "peek 1", "seen 1")
	reopen := f.result(f.click(t.Context(), 3, 1), "")
	if !reopen.Seen || reopen.Receipt != 0 || reopen.Body != "body 1" || len(f.events) != 2 {
		t.Fatal("reopen duplicated download or flag change")
	}
}

func TestReadClickSupersededAndOutOfOrder(t *testing.T) {
	f := newBlockedReader(t)
	first := f.first(t.Context())
	second := f.click(t.Context(), 2, 2)
	f.result(first, "cancel")
	last := f.click(t.Context(), 3, 3)
	f.result(second, "cancel")
	f.result(f.click(t.Context(), 2, 2), "cancel")
	f.release()
	f.confirmed(f.result(last, ""), 3, "peek 1", "peek 3", "seen 3")
	if f.a.images == nil || f.a.images.uid != 3 {
		t.Fatal("image access did not follow selection")
	}
}

func TestReadClickCachedBeforeOldResponse(t *testing.T) {
	f := newBlockedReader(t)
	f.m.cache.remember(cachedLetter{uid: 2, raw: []byte("Content-Type: text/plain\r\n\r\nbody 2")})
	first := f.first(t.Context())
	cached := f.result(f.click(t.Context(), 2, 2), "")
	f.result(first, "cancel")
	f.release()
	f.confirmed(cached, 2, "peek 1", "seen 2")
	if f.a.images != nil {
		t.Fatal("old read published image access")
	}
}

func TestReadClickContextCanceled(t *testing.T) {
	f := newBlockedReader(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := f.first(ctx)
	cancel()
	f.result(first, "cancel")
	f.release()
	f.m.finish()
	if !slices.Equal(f.events, []string{"peek 1"}) || f.a.images != nil || len(f.a.seenTasks) != 0 {
		t.Fatal("canceled click committed side effects")
	}
}

func TestReadClickVaultChangedWhileWaiting(t *testing.T) {
	f := newBlockedReader(t)
	f.a.vault = tabVault{vault: f.v, email: testAddress, version: 1}
	f.m.cache.remember(cachedLetter{uid: 2, raw: []byte("old data")})
	f.a.cache = &imageCache{}
	first := f.first(t.Context())
	f.a.Lock()
	f.v.c.version++
	f.a.Unlock()
	f.release()
	f.result(first, "changed")
	if !slices.Equal(f.events, []string{"peek 1"}) || f.a.box != nil || f.a.cache != nil || f.a.images != nil ||
		f.a.reads.stop != nil || f.a.reads.pick != 0 || f.m.direct != nil || len(f.m.cache.entries) != 0 {
		t.Fatal("previous generation retained after credential replacement")
	}
}

func TestBookmarkSelectAndFirstBodyOverlap(t *testing.T) {
	next, unblock := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(unblock) })
	var order []string
	m := transcript(t, "MOVE", func(cmd string) string {
		if !strings.Contains(cmd, "BODY.PEEK[]<") {
			return ""
		}
		const raw = "Content-Type: text/plain\r\n\r\nhello"
		literal := func(uid int) string {
			return fmt.Sprintf("* %d FETCH (UID %d FLAGS () RFC822.SIZE %d BODY[]<0> {%d}\r\n%s)\r\n", uid, uid, len(raw), len(raw), raw)
		}
		switch {
		case strings.HasPrefix(cmd, "UID FETCH 65 "):
			order = append(order, "first")
			return literal(65)
		case strings.HasPrefix(cmd, "UID FETCH 63:64 "):
			order = append(order, "neighbors")
			close(next)
			<-unblock
			return literal(63) + literal(64)
		}
		return ""
	})
	defer release()
	c := credential{testAddress, dummy, 1}
	dial, cancel := earlyDial(c, func(context.Context, credential) (inbox, error) { return m, nil })
	defer cancel()
	if box, err := dial(t.Context(), c); err != nil || box != m || m.opening == nil {
		t.Fatal("did not start inbox selection at login", err)
	}
	if sel, err := m.selectFolder("INBOX", true); err != nil || sel.UIDValidity != 42 || m.opening != nil {
		t.Fatal("early selection not consumed", err)
	}
	m.activateRows([]summary{{UID: 65, size: 50}, {UID: 64, size: 50}, {UID: 63, size: 50}}, true, true)
	select {
	case <-next:
	case <-time.After(2 * time.Second):
		t.Fatal("neighbors did not start")
	}
	select {
	case <-m.warmSignals[65]:
	case <-time.After(2 * time.Second):
		t.Fatal("first body delayed")
	}
	m.drainWarm()
	if !slices.Equal(order, []string{"first", "neighbors"}) || m.cache.find(65) == nil || m.cache.find(65).seen || m.cache.find(64) != nil {
		t.Fatal("incorrect PEEK priority or premature seen flag")
	}
	release()
	m.finish()
	if m.cache.find(64) == nil || m.cache.find(63) == nil {
		t.Fatal("later bodies not delivered")
	}
}
