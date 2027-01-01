package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The primary is newBlockedReader's deliberately slow connection. This
// second server accepts only EXAMINE and one explicit, non-mutating PEEK.
type spareFixture struct {
	examine, closed chan struct{}
	dials, fetches  atomic.Int32
}

func attachSpare(t *testing.T, f *blockedReader, mode string) *spareFixture {
	t.Helper()
	s := &spareFixture{examine: make(chan struct{}), closed: make(chan struct{})}
	client, server := net.Pipe()
	server.SetDeadline(time.Now().Add(8 * time.Second))
	want := f.v.c
	f.a.connect = func(_ context.Context, c credential) (inbox, error) {
		if s.dials.Add(1) != 1 || c != want {
			t.Error("unexpected new session or credential generation")
			return nil, errAuth
		}
		box, err := login(client, "local", dummy)
		if err != nil {
			return nil, err
		}
		return box, nil
	}
	go func() {
		defer close(s.closed)
		defer server.Close()
		fmt.Fprint(server, "* OK [CAPABILITY IMAP4rev1] hello\r\n")
		r := bufio.NewReader(server)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			switch {
			case strings.HasPrefix(cmd, "LOGIN "):
				fmt.Fprintf(server, "%s OK [CAPABILITY IMAP4rev1] ready\r\n", tag)
			case cmd == "EXAMINE INBOX" || cmd == `EXAMINE "INBOX"`:
				if completed(s.examine) {
					t.Error("duplicate EXAMINE")
					return
				}
				close(s.examine)
				switch mode {
				case "refused":
					fmt.Fprintf(server, "%s NO limit\r\n", tag)
				case "hang":
					continue // A canceled dial must close the socket.
				default:
					validity := 42
					if mode == "mismatch" {
						validity++
					}
					fmt.Fprintf(server, "* 65 EXISTS\r\n* FLAGS (\\Seen)\r\n* OK [UIDVALIDITY %d] valid\r\n%s OK [READ-ONLY] selected\r\n", validity, tag)
				}
			case strings.HasPrefix(cmd, "UID FETCH 2 ") && strings.Contains(cmd, "BODY.PEEK[]<"):
				if !completed(s.examine) || s.fetches.Add(1) != 1 || (mode != "ok" && mode != "fetch-no") {
					t.Error("wrong generation or duplicate helper FETCH")
					return
				}
				if mode == "fetch-no" {
					fmt.Fprintf(server, "%s NO fetch refused\r\n", tag)
					continue
				}
				raw := "Content-Type: text/plain\r\n\r\nbody 2"
				fmt.Fprintf(server, "* 2 FETCH (UID 2 FLAGS () RFC822.SIZE %d BODY[]<0> {%d}\r\n%s)\r\n%s OK done\r\n", len(raw), len(raw), raw, tag)
			default:
				t.Errorf("unexpected command on read-only session %s", cmd)
				return
			}
		}
	}()
	t.Cleanup(func() {
		f.release()
		f.a.Lock()
		f.a.reads.release()
		f.a.Unlock()
		client.Close()
		<-s.closed
	})
	return s
}

func waitSpare(t *testing.T, signal <-chan struct{}, event string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for " + event)
	}
}

func TestSpareReadBeforePrimaryAndLogout(t *testing.T) {
	f := newBlockedReader(t)
	s := attachSpare(t, f, "ok")
	first := f.first(t.Context())
	second := f.click(t.Context(), 2, 2)
	f.result(first, "cancel")
	// The first body is still blocked. Only the helper can deliver this.
	r := f.result(second, "")
	if s.fetches.Load() != 1 || s.dials.Load() != 1 || f.m.cache.find(2) == nil {
		t.Fatal("helper did not populate the primary cache")
	}
	f.release()
	f.confirmed(r, 2, "peek 1", "seen 2")
	again := f.result(f.click(t.Context(), 3, 2), "")
	if !again.Seen || again.Body != "body 2" || again.Receipt != 0 || len(f.events) != 2 || s.fetches.Load() != 1 {
		t.Fatal("reopen bypassed the shared cache or repeated a flag write")
	}
	if out := f.a.handle(t.Context(), request{Op: "forget", Email: testAddress}); out.Error != "" {
		t.Fatal(out.Error)
	}
	waitSpare(t, s.closed, "helper shutdown")
	if f.a.reads.other != nil || f.a.box != nil || f.v.c.email != "" || len(f.m.cache.entries) != 0 {
		t.Fatal("logout retained the read session")
	}
}

func TestSpareFallback(t *testing.T) {
	for _, mode := range []string{"refused", "mismatch", "fetch-no"} {
		t.Run(mode, func(t *testing.T) {
			f := newBlockedReader(t)
			s := attachSpare(t, f, mode)
			first := f.first(t.Context())
			second := f.click(t.Context(), 2, 2)
			f.result(first, "cancel")
			waitSpare(t, s.closed, "rejected connection to close")
			// Closing the peer can precede publication of the selection
			// error. Wait for that event before unblocking the primary.
			f.a.Lock()
			other := f.a.reads.other
			f.a.Unlock()
			if other != nil {
				waitSpare(t, other.ready, "selection error")
			}
			f.release()
			f.confirmed(f.result(second, ""), 2, "peek 1", "peek 2", "seen 2")
			if !completed(s.examine) || s.dials.Load() != 1 || (s.fetches.Load() == 1) != (mode == "fetch-no") {
				t.Fatal("unexpected helper commands")
			}
			if f.a.reads.other != nil || !f.a.reads.retry.After(time.Now()) || f.a.startSpare(f.m, f.v.c) != nil {
				t.Fatal("helper failure did not defer further attempts")
			}
		})
	}
}

func TestSpareLogoutDuringExamine(t *testing.T) {
	f := newBlockedReader(t)
	s := attachSpare(t, f, "hang")
	ready := f.a.startSpare(f.m, f.v.c)
	waitSpare(t, s.examine, "read-only selection")
	if f.a.startSpare(f.m, f.v.c) != ready {
		t.Fatal("concurrent helper duplicated")
	}
	if out := f.a.handle(t.Context(), request{Op: "forget", Email: testAddress}); out.Error != "" {
		t.Fatal(out.Error)
	}
	waitSpare(t, s.closed, "cancellation of pending EXAMINE")
	waitSpare(t, ready, "canceled helper result")
	if f.a.reads.other != nil || s.fetches.Load() != 0 || s.dials.Load() != 1 {
		t.Fatal("canceled EXAMINE created a live session")
	}
}

func TestSpareHintWarmsWithoutSeen(t *testing.T) {
	f := newBlockedReader(t)
	s := attachSpare(t, f, "ok")
	f.release()
	f.m.cache.sizes = map[uint32]int64{1: 80, 2: 80, 3: 80, 4: 80}
	hint := request{Op: "hint", Email: testAddress, Folder: "INBOX", Validity: 42, UID: 2, Background: true}
	for _, q := range []request{
		{Op: "hint", Folder: "INBOX", Validity: 42, UID: 2},
		{Op: "hint", Folder: "INBOX", Validity: 41, UID: 2, Background: true},
		{Op: "hint", Folder: "INBOX", Validity: 42, UID: 9, Background: true},
	} {
		if f.a.prefetchSource(f.m, f.v.c, q) != f.m || f.a.reads.other != nil {
			t.Fatal("stale or legacy hint opened a helper")
		}
	}
	waitSpare(t, f.a.startSpare(f.m, f.v.c), "helper selection")
	if out := f.a.handle(t.Context(), hint); out.Warning != "" || out.Error != "" {
		t.Fatal("hint failed")
	}
	f.m.finish()
	b := f.m.cache.find(2)
	if b == nil || b.seen || len(f.events) != 0 || s.fetches.Load() != 1 || f.a.images != nil || f.a.reads.other == nil {
		t.Fatal("helper hint failed or affected flags or image access")
	}
	// Expire only the helper. The primary can still open the warmed body.
	f.a.Lock()
	other := f.a.reads.other
	other.used = time.Now().Add(-spareIdle)
	other.idle.Reset(0)
	f.a.Unlock()
	waitSpare(t, s.closed, "idle shutdown")
	f.confirmed(f.result(f.click(t.Context(), 1, 2), ""), 2, "seen 2")
	if s.dials.Load() != 1 || f.a.reads.other != nil {
		t.Fatal("unnecessary reconnect")
	}
}
