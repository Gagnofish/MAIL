package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

// Hold one PEEK on each connection. A cache hit supersedes the foreground
// helper request before either server returns any message bytes.
func lateHelperClick(t *testing.T) (*blockedReader, *blockedReader) {
	t.Helper()
	f, helper := newBlockedReader(t), newBlockedReader(t)
	ready := make(chan struct{})
	close(ready)
	f.a.reads.other = &readSpare{primary: f.m, folder: "INBOX", validity: 42, ready: ready, box: helper.m,
		idle: time.AfterFunc(time.Hour, func() {}), cancel: func() {}}
	t.Cleanup(func() {
		f.release()
		helper.release()
		f.a.Lock()
		defer f.a.Unlock()
		f.a.reads.release()
	})
	var rows []summary
	f.m.cache.sizes = make(map[uint32]int64)
	for uid := uint32(1); uid <= 4; uid++ {
		raw := fmt.Sprintf("Content-Type: text/html\r\n\r\n<p>body %d</p><img src=https://images.example.org/%d>", uid, uid)
		f.m.cache.sizes[uid] = int64(len(raw))
		rows = append(rows, summary{UID: uid, size: int64(len(raw)), Unread: true})
	}
	f.m.cache.page = newPage(66, 65, 0, rows)
	f.m.cache.remember(cachedLetter{uid: 3, raw: []byte("Content-Type: text/plain\r\n\r\nbody 3"), seen: true})
	f.m.warm(rows[:1])
	waitSpare(t, f.started, "primary PEEK")
	old := f.click(t.Context(), 1, 2)
	waitSpare(t, helper.started, "helper PEEK")
	f.result(f.click(t.Context(), 2, 3), "")
	f.result(old, "cancel")
	helper.release()
	waitSpare(t, helper.m.direct.task.done, "superseded helper PEEK")
	f.release()
	f.m.finish()
	return f, helper
}

func TestHelperPeekAfterCachedSwitch(t *testing.T) {
	for _, action := range []string{"hint", "short page", "ahead", "another click"} {
		t.Run(action, func(t *testing.T) {
			f, s := lateHelperClick(t)
			q := request{Op: "hint", UID: 2, Folder: "INBOX", Validity: 42, Background: true, Email: testAddress}
			switch action {
			case "short page":
				delete(f.m.cache.sizes, 4)
			case "ahead":
				q.Op = "ahead"
				f.m.cache.tried = map[uint32]bool{4: true}
			case "another click":
				f.confirmed(f.result(f.click(t.Context(), 3, 4), ""), 4, "peek 1", "peek 4", "seen 4")
			}
			if r := f.a.handle(t.Context(), q); r.Warning != "" || r.Error != "" {
				t.Fatal(r)
			}
			f.m.finish()
			b := f.m.cache.find(2)
			if b == nil || !b.previous || b.seen || b.claim != nil || (f.a.images != nil && f.a.images.uid == 2) ||
				!slices.Equal(s.events, []string{"peek 2"}) || slices.Contains(f.events, "peek 2") {
				t.Fatalf("helper PEEK dropped, repeated or published: primary %v, helper %v", f.events, s.events)
			}
			want := append(slices.Clone(f.events), "seen 2")
			f.confirmed(f.result(f.click(t.Context(), 4, 2), ""), 2, want...)
		})
	}
}

func TestHelperPeekSurvivesInitialExpansion(t *testing.T) {
	f := newBlockedReader(t)
	var rows []summary
	for uid := uint32(65); uid > 65-pageSize; uid-- {
		rows = append(rows, summary{UID: uid})
	}
	done := make(chan struct{})
	close(done)
	f.m.cache.page = newPage(66, 65, 0, rows[:firstRows])
	f.m.cache.page.partial = true
	f.m.cache.page.helperPeek = make(chan struct{})
	peek := f.m.cache.page.helperPeek
	f.m.tail = &inboxTail{task: &imapTask{done: done}, rows: rows[firstRows:]}
	f.m.finishTail()
	if f.m.cache.page.partial || f.m.cache.page.helperPeek != peek {
		t.Fatal("completing the initial list invalidated the active helper PEEK")
	}
	// A helper may also start between publishing the full list and
	// attaching its folder counts or paperclips.
	peek = make(chan struct{})
	f.m.cache.page.helperPeek = peek
	q := request{Op: "expand", Folder: "INBOX", Validity: 42}
	for range 2 {
		if r := f.m.expand(q); r.Warning != "" || len(r.Messages) != int(pageSize) || f.m.cache.page.helperPeek != peek {
			t.Fatal("metadata expansion lost the current helper PEEK", r.Warning)
		}
	}
	// Matching UIDs on a different snapshot cannot adopt that helper.
	if p, ok := f.m.pageFor(q); !ok || p.helperPeek != nil {
		t.Fatal("a live helper escaped into the back/forward cache")
	}
}

func TestHelperPeekInvalidated(t *testing.T) {
	for _, action := range []string{"refresh", "move or purge", "UIDVALIDITY"} {
		t.Run(action, func(t *testing.T) {
			f, s := lateHelperClick(t)
			switch action {
			case "refresh":
				p := f.m.cache.page
				f.m.cache.page = newPage(p.next, p.total, p.offset, slices.Clone(p.messages))
			case "move or purge":
				f.m.invalidateMoved(imap.UIDSetNum(2))
			case "UIDVALIDITY":
				f.m.cache.validity++
			}
			q := request{Op: "read", Pick: 3, UID: 2, Folder: "INBOX", Validity: f.m.cache.validity, Email: testAddress}
			r := f.a.handle(t.Context(), q)
			f.confirmed(r, 2, "peek 1", "peek 2", "seen 2")
			if !slices.Equal(s.events, []string{"peek 2"}) {
				t.Fatal("stale helper reused", s.events)
			}
		})
	}
}
