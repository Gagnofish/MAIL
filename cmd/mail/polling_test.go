package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func inboxFlags(i, j int) string {
	var out strings.Builder
	for ; i <= j; i++ {
		flags := ""
		if i == 64 {
			flags = "\\Seen \\Flagged \\Answered"
		}
		fmt.Fprintf(&out, "* %d FETCH (UID %d FLAGS (%s))\r\n", i, i, flags)
	}
	return out.String()
}

func pollRequest() request {
	return request{Op: "list", Email: testAddress, Folder: "INBOX", Validity: 42, Background: true}
}

// Leave the server suspended while the inbox is being checked. The user
// must be able to click and read before this test releases the server.
func pollFixture(t *testing.T, change string) *blockedReader {
	t.Helper()
	allow := make(chan struct{})
	f := &blockedReader{t: t, release: sync.OnceFunc(func() { close(allow) }), started: make(chan struct{})}
	signal := sync.OnceFunc(func() { close(f.started) })
	f.m = transcript(t, "MOVE", func(cmd string) string {
		switch {
		case strings.HasPrefix(cmd, "FETCH 36:65 ") && strings.Contains(cmd, "ENVELOPE"):
			return inboxRows(36, 65)
		case cmd == "NOOP":
			f.events = append(f.events, "noop")
			signal()
			<-allow
			if change == "arrival" {
				return "* 66 EXISTS\r\n"
			}
			return "# OK polled\r\n"
		case strings.HasPrefix(cmd, "UID FETCH 36:65 ") && strings.Contains(cmd, "FLAGS") && !strings.Contains(cmd, "BODY"):
			f.events = append(f.events, "flags")
			switch change {
			case "denied":
				return "# NO rejected\r\n"
			case "removed":
				return inboxFlags(36, 64)
			case "noflags":
				return strings.Replace(inboxFlags(36, 65), "UID 64 FLAGS (\\Seen \\Flagged \\Answered)", "UID 64", 1)
			case "position":
				return strings.Replace(inboxFlags(36, 65), "* 64 FETCH", "* 63 FETCH", 1)
			case "replaced":
				return strings.Replace(inboxFlags(36, 65), "UID 65 ", "UID 66 ", 1)
			}
			return inboxFlags(36, 65)
		case strings.HasPrefix(cmd, "FETCH 36:65 ") && strings.Contains(cmd, "FLAGS"):
			f.events = append(f.events, "fallback")
			return inboxFlags(36, 65)
		case cmd == "UID STORE 65 +FLAGS.SILENT (\\Seen)":
			f.events = append(f.events, "seen 65")
			return "# OK marked\r\n"
		}
		return ""
	})
	q := request{Op: "list", Folder: "INBOX"}
	if r, err := f.m.query(q); err != nil || len(r.Messages) != 30 {
		t.Fatalf("initial page: %d rows, %v", len(r.Messages), err)
	}
	f.m.cache.remember(cachedLetter{uid: 65, raw: []byte("Content-Type: text/plain\r\n\r\nbody 65")})
	f.v = &testVault{c: credential{testAddress, dummy, 1}}
	f.a = &app{vault: f.v, box: f.m, account: testAddress, version: 1}
	t.Cleanup(func() { f.release(); f.workers.Wait(); f.a.stopPictures() })
	return f
}

func startPoll(ctx context.Context, f *blockedReader) <-chan response {
	ch := make(chan response, 1)
	f.workers.Go(func() { ch <- f.a.handle(ctx, pollRequest()) })
	waitSpare(f.t, f.started, "inbox poll")
	return ch
}

func TestPollCachedReadBypassesCheck(t *testing.T) {
	f := pollFixture(t, "")
	refresh := startPoll(t.Context(), f)
	r := f.result(f.click(t.Context(), 1, 65), "")
	if r.Body != "body 65" || r.Receipt == 0 || completed(r.syncSeen.done) {
		t.Fatal("cached body unavailable or Seen sent before earlier FETCH")
	}
	if v := f.a.handle(t.Context(), pollRequest()); v.Warning != "busy" {
		t.Fatal("second check overlapped")
	}
	f.release()
	if result := f.result(refresh, ""); result.Warning != "busy" || len(result.Messages) > 0 {
		t.Fatal("old snapshot was allowed to replace Seen")
	}
	f.confirmed(r, 65, "noop", "flags", "seen 65")
	f.m.finish()
	if f.m.cache.page.rows[65].Unread || !f.m.cache.find(65).seen {
		t.Fatal("Seen was reversed")
	}
}

func TestPollPreservesReadBudgetAndRefreshesSeen(t *testing.T) {
	f := pollFixture(t, "")
	c := &f.m.cache
	c.aheadCount = aheadBudget
	c.tried = map[uint32]bool{61: true}
	peek := make(chan struct{})
	c.page.helperPeek = peek
	c.remember(cachedLetter{uid: 64, raw: []byte("body 64")})
	c.find(65).seen = true
	f.release()
	for range 2 {
		r := f.a.handle(t.Context(), pollRequest())
		if len(r.Messages) != 30 || !c.find(64).seen || c.find(65).seen || !c.page.rows[64].Starred {
			t.Fatal("flags-only refresh dropped changes")
		}
		if c.aheadCount != aheadBudget || !c.tried[61] || c.page.helperPeek != peek || f.m.pending != nil {
			t.Fatal("flags-only refresh restarted a page")
		}
	}
}

func TestPollInboxFlagSnapshot(t *testing.T) {
	for _, change := range []string{"", "arrival", "removed", "noflags", "position", "replaced", "denied", "expired", "manual", "legacy"} {
		t.Run("change-"+change, func(t *testing.T) {
			f := pollFixture(t, change)
			f.release()
			q := pollRequest()
			switch change {
			case "expired":
				f.m.cache.selectedAt = time.Now().Add(-6 * time.Minute)
			case "legacy":
				q.Validity = 0
			case "manual":
				q.Background = false
			}
			r := f.a.handle(t.Context(), q)
			if r.Error != "" || r.Warning != "" || len(r.Messages) != 30 || r.Messages[1].Subject != "subject 64" ||
				r.Messages[1].Unread || !r.Messages[1].Starred || !r.Messages[1].Answered || !r.Messages[0].Unread ||
				r.Total != 65 || !r.Move || !r.Flags || r.Cached || r.Validity != 42 {
				t.Fatalf("invalid live flag refresh %v, %v, %d rows", r.Error, r.Warning, len(r.Messages))
			}
			want := "noop flags fallback"
			if change == "" {
				want = "noop flags"
			}
			if change == "expired" || change == "manual" || change == "legacy" {
				want = "fallback"
			}
			if got := strings.Join(f.events, " "); got != want {
				t.Fatalf("events %q, want %q", got, want)
			}
		})
	}
}

func TestPollVaultAndCancellation(t *testing.T) {
	for _, code := range []string{"cancel", "changed"} {
		t.Run(code, func(t *testing.T) {
			f := pollFixture(t, "")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			refresh := startPoll(ctx, f)
			if code == "cancel" {
				cancel()
			} else {
				f.a.Lock()
				f.v.c.version++
				f.a.Unlock()
				f.release()
			}
			if r := f.result(refresh, code); len(r.Messages) != 0 || r.Folders != nil || r.Validity != 0 {
				t.Fatal("late poll returned stale information")
			}
			f.release()
			f.m.finish()
		})
	}
}

func TestNativePollDoesNotBlockClick(t *testing.T) {
	f := pollFixture(t, "")
	edge, _ := nativeClickPipe(t, f)
	q := pollRequest()
	q.Call = 40
	data, _ := json.Marshal(q)
	if !writeFrame(edge, data) {
		t.Fatal("poll write")
	}
	waitSpare(t, f.started, "native check")
	data, _ = json.Marshal(request{Call: 41, Op: "read", Pick: 1, UID: 65, Email: testAddress, Folder: "INBOX", Validity: 42})
	if !writeFrame(edge, data) {
		t.Fatal("click write")
	}
	if call, r := nativeClickReply(t, edge); call != 41 || r.Body != "body 65" || r.Receipt == 0 {
		t.Fatal("native click blocked")
	}
	f.release()
	if call, r := nativeClickReply(t, edge); call != 40 || r.Warning != "busy" {
		t.Fatal("stale snapshot published")
	}
	f.a.Lock()
	f.m.finish()
	f.a.Unlock()
}

type observedVault struct {
	*testVault
	signal func()
}

func (v *observedVault) load() (credential, error) {
	v.signal()
	return v.testVault.load()
}

func pendingRows(t *testing.T) (*blockedReader, request) {
	t.Helper()
	f := pollFixture(t, "")
	resume := make(chan struct{})
	closeTail := sync.OnceFunc(func() { close(resume) })
	unblock := f.release
	f.release = func() { closeTail(); unblock() }
	f.a.vault = &observedVault{testVault: f.v, signal: sync.OnceFunc(func() { close(f.started) })}
	p := f.m.cache.page
	f.m.cache.page = newPage(p.next, p.total, 0, p.messages[:10:10])
	f.m.cache.page.partial = true
	f.m.cache.pages = nil
	f.m.tail = &inboxTail{rows: p.messages[10:], task: &imapTask{done: resume}}
	f.m.cache.find(65).seen = true
	return f, request{Op: "expand", Email: testAddress, Folder: "INBOX", Validity: 42, WaitRows: true}
}

func TestNativeExpandWhileReading(t *testing.T) {
	f, q := pendingRows(t)
	edge, _ := nativeClickPipe(t, f)
	q.Call = 1
	data, _ := json.Marshal(q)
	if !writeFrame(edge, data) {
		t.Fatal("expand write")
	}
	waitSpare(t, f.started, "start expand")
	data, _ = json.Marshal(request{Call: 2, Op: "read", Pick: 1, Email: testAddress, Folder: "INBOX", UID: 65, Validity: 42})
	if !writeFrame(edge, data) {
		t.Fatal("click write")
	}
	if id, r := nativeClickReply(t, edge); id != 2 || r.Body != "body 65" || !r.Seen {
		t.Fatal("expanding the page blocked a cached click")
	}
	f.release()
	if id, r := nativeClickReply(t, edge); id != 1 || r.Partial || len(r.Messages) != 30 || r.Messages[29].UID != 36 {
		t.Fatal("remaining inbox rows did not arrive", id, len(r.Messages), r.Error, r.Warning)
	}
}

func TestExpandRevalidatesAccount(t *testing.T) {
	for _, code := range []string{"cancel", "changed"} {
		t.Run(code, func(t *testing.T) {
			f, q := pendingRows(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			result := make(chan response, 1)
			f.workers.Go(func() { result <- f.a.handle(ctx, q) })
			waitSpare(t, f.started, "waiting for rows")
			if code == "cancel" {
				cancel()
			} else {
				f.a.Lock()
				f.v.c.version++
				f.a.Unlock()
				f.release()
			}
			if r := f.result(result, code); len(r.Messages) != 0 || len(r.Folders) != 0 {
				t.Fatal("published stale rows")
			}
		})
	}
}
