package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
)

// The primary is returning a different, slow speculative body. An existing
// read-only connection can serve the click without a new login or duplicate
// download. Only the primary may mark the selected message as read.
func TestClickWhilePrimaryWarms(t *testing.T) {
	f := newBlockedReader(t)
	s := attachSpare(t, f, "ok")
	f.m.warm([]summary{{UID: 1, size: 80}})
	waitSpare(t, f.started, "primary PEEK")
	waitSpare(t, f.a.startSpare(f.m, f.v.c), "helper selection")
	r := f.result(f.click(t.Context(), 1, 2), "")
	if s.fetches.Load() != 1 || s.dials.Load() != 1 || f.m.cache.find(2) == nil {
		t.Fatal("click did not use the already selected helper")
	}
	f.release()
	f.confirmed(r, 2, "peek 1", "seen 2")
	f.m.finish()
	if b := f.m.cache.find(1); b == nil || b.seen || b.claim != nil {
		t.Fatal("lost the unrelated body or marked it read")
	}
	f.confirmed(f.result(f.click(t.Context(), 2, 1), ""), 1, "peek 1", "seen 2", "seen 1")
}

func TestClickWhilePrimaryWarmsWithoutHelper(t *testing.T) {
	f := newBlockedReader(t)
	f.release()
	f.a.connect = func(context.Context, credential) (inbox, error) {
		t.Error("a disjoint PEEK opened an additional session")
		return nil, errAuth
	}
	// Model a collector still draining its last tag. A spare is optional:
	// the primary must continue to accept an independent foreground PEEK.
	done := make(chan struct{})
	finish := sync.OnceFunc(func() { close(done) })
	defer finish()
	f.m.warmSource = f.m
	f.m.warmed = make(chan cachedLetter)
	f.m.pending = &imapTask{done: done}
	r := f.result(f.click(t.Context(), 1, 2), "")
	if b := f.m.cache.find(2); b == nil || b.claim == nil || completed(b.claim.done) {
		t.Fatal("pending Seen receipt was lost or committed out of order")
	}
	finish()
	f.confirmed(r, 2, "peek 2", "seen 2")
	f.m.finish()
	if b := f.m.cache.find(2); b == nil || !b.seen || b.claim != nil {
		t.Fatal("Seen not reconciled after prefetch")
	}
}

// Signal that readClick has released the lock and started waiting, so the
// test can deterministically finish either connection first.
type readBarrier struct {
	context.Context
	wait func()
}

func (b readBarrier) Done() <-chan struct{} {
	b.wait()
	return b.Context.Done()
}

func TestClickWhilePrimaryWarmsAndHelperConnects(t *testing.T) {
	for _, winner := range []string{"helper", "primary", "slow first batch"} {
		t.Run(winner, func(t *testing.T) {
			f := newBlockedReader(t)
			s := attachSpare(t, f, "ok")
			f.m.warmDelay = time.Second
			f.m.warm([]summary{{UID: 1, size: 80}})
			waitSpare(t, f.started, "primary PEEK")
			if winner == "slow first batch" {
				f.m.warmDelay = 0
				f.m.pending.queued = time.Now().Add(-time.Second)
			}
			allow := make(chan struct{})
			connect := sync.OnceFunc(func() { close(allow) })
			defer connect()
			dial := f.a.connect
			f.a.connect = func(ctx context.Context, c credential) (inbox, error) {
				select {
				case <-allow:
					return dial(ctx, c)
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			ready := f.a.startSpare(f.m, f.v.c)
			waiting := make(chan struct{})
			click := f.click(readBarrier{t.Context(), sync.OnceFunc(func() { close(waiting) })}, 1, 2)
			waitSpare(t, waiting, "foreground click")
			if winner != "primary" {
				connect()
				r := f.result(click, "")
				f.release()
				f.confirmed(r, 2, "peek 1", "seen 2")
				if s.fetches.Load() != 1 {
					t.Fatal("missing helper PEEK")
				}
			} else {
				f.release()
				f.confirmed(f.result(click, ""), 2, "peek 1", "peek 2", "seen 2")
				connect()
				waitSpare(t, ready, "unused helper")
				if s.fetches.Load() != 0 {
					t.Fatal("duplicate helper PEEK")
				}
			}
			f.m.finish()
		})
	}
}

func TestSlowHintAfterOpen(t *testing.T) {
	f := newBlockedReader(t)
	f.release()
	f.m.warmDelay = time.Second
	f.m.cache.sizes = map[uint32]int64{1: 56 << 10, 2: 56 << 10, 3: 56 << 10}
	f.m.cache.remember(cachedLetter{uid: 1, raw: []byte("already open"), seen: true})
	f.m.hint(request{Folder: "INBOX", Validity: 42, UID: 1, UIDs: []uint32{2, 3}})
	f.m.finish()
	b := f.m.cache.find(2)
	if b == nil || b.seen || b.claim != nil || !slices.Equal(f.events, []string{"peek 2"}) {
		t.Fatal("expected only the nearest uncached message to be prepared", f.events)
	}
	f.confirmed(f.result(f.click(t.Context(), 1, 2), ""), 2, "peek 2", "seen 2")
}

// Keep one FETCH open after its first literal. Decoding and cache insertion
// must not require the server's final tagged response.
func TestWarmParseDuringBatch(t *testing.T) {
	client, server := net.Pipe()
	defer server.Close()
	server.SetDeadline(time.Now().Add(5 * time.Second))
	m := &mailbox{conn: client, c: imapclient.New(client, nil)}
	defer m.c.Close()
	if _, err := fmt.Fprint(server, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n"); err != nil {
		t.Fatal(err)
	}
	const raw = "Content-Type: text/plain\r\n\r\nearly preview"
	queued := make(chan struct{})
	go func() {
		m.warm([]summary{{UID: 1, size: int64(len(raw))}, {UID: 2, size: 100}})
		close(queued)
	}()
	line, err := bufio.NewReader(server).ReadString('\n')
	if err != nil || !strings.Contains(line, "UID FETCH 1:2 ") {
		t.Fatal("missing PEEK group", line, err)
	}
	waitSpare(t, queued, "batch on wire")
	fmt.Fprintf(server, "* 1 FETCH (UID 1 FLAGS () RFC822.SIZE %d BODY[]<0> {%d}\r\n%s)\r\n", len(raw), len(raw), raw)
	waitSpare(t, m.warmSignals[1], "first body")
	if m.readyForBodies() || m.cache.find(1) == nil {
		t.Fatal("first body was not exposed during the busy batch")
	}
	b := m.cache.find(1)
	deadline := time.Now().Add(2 * time.Second)
	for b.ready.data.Load() == nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if preview := b.ready.data.Load(); preview == nil || preview.Body != "early preview" || b.seen || b.claim != nil {
		t.Fatal("preview held behind later messages or marked read")
	}
	tag, _, _ := strings.Cut(line, " ")
	fmt.Fprintf(server, "%s OK done\r\n", tag)
	m.finish()
}

// The second message was cached, so its click completed before the first
// download finished. A later hint must not discard and re-fetch that body.
func TestLateHintAfterCachedSwitch(t *testing.T) {
	f := newBlockedReader(t)
	const raw = "Content-Type: text/html\r\n\r\n<p>body 1</p><img src=https://images.example.org/1>"
	f.m.cache.page = newPage(66, 65, 0, []summary{{UID: 1, size: int64(len(raw)), Unread: true}})
	f.m.cache.sizes = map[uint32]int64{1: int64(len(raw))}
	f.m.cache.remember(cachedLetter{uid: 2, raw: []byte("Content-Type: text/plain\r\n\r\nbody 2"), seen: true})
	first := f.first(t.Context())
	second := f.result(f.click(t.Context(), 2, 2), "")
	f.result(first, "cancel")
	if second.Body != "body 2" || !second.Seen || second.Receipt != 0 {
		t.Fatal("cached click did not open the selected body")
	}
	f.release()
	waitSpare(t, f.m.direct.task.done, "superseded PEEK")
	q := request{Op: "hint", UID: 1, Folder: "INBOX", Validity: 42, Background: true, Email: testAddress}
	if r := f.a.handle(t.Context(), q); r.Warning != "" || r.Error != "" {
		t.Fatal("late hint failed", r.Warning, r.Error)
	}
	f.m.finish()
	b := f.m.cache.find(1)
	if b == nil || b.seen || b.claim != nil || f.a.images != nil || !slices.Equal(f.events, []string{"peek 1"}) {
		t.Fatal("hint repeated a completed download or published it", f.events)
	}
	f.confirmed(f.result(f.click(t.Context(), 3, 1), ""), 1, "peek 1", "seen 1")
}
