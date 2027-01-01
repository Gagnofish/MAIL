package main

import (
	"context"
	"slices"
	"sync"
	"testing"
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
