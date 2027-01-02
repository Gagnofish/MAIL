package main

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStartupCombinesSmallTrees(t *testing.T) {
	for _, omit := range []bool{false, true} {
		t.Run(fmt.Sprintf("omitted=%v", omit), func(t *testing.T) {
			const raw = "Content-Type: text/plain\r\n\r\nready"
			body := func(uid int, tree string) string {
				if tree != "" {
					tree = " BODYSTRUCTURE " + tree
				}
				return fmt.Sprintf("* %d FETCH (UID %d FLAGS () RFC822.SIZE %d%s BODY[]<0> {%d}\r\n%s)\r\n", uid, uid, len(raw), tree, len(raw), raw)
			}
			var first, rest, fallback int
			m := transcript(t, "MOVE", func(cmd string) string {
				switch {
				case strings.HasPrefix(cmd, "FETCH 56:65 ") && !strings.Contains(cmd, "BODYSTRUCTURE"):
					return inboxRows(56, 62) + strings.ReplaceAll(inboxRows(63, 65), "300000", fmt.Sprint(len(raw)))
				case strings.HasPrefix(cmd, "FETCH 36:55 "):
					return inboxRows(36, 55)
				case !strings.Contains(cmd, "BODYSTRUCTURE"):
					return ""
				case strings.HasPrefix(cmd, "UID FETCH 65 ") && strings.Contains(cmd, "BODY.PEEK[]"):
					first++
					return body(65, startupText)
				case first == 1 && strings.HasPrefix(cmd, "UID FETCH 63:64 ") && strings.Contains(cmd, "BODY.PEEK[]"):
					rest++
					tree := startupDocument
					if omit {
						tree = ""
					}
					return body(63, startupText) + body(64, tree)
				case strings.Contains(cmd, "BODY.PEEK"):
					return ""
				case strings.HasPrefix(cmd, "UID FETCH 36:62 "):
					return "* 55 FETCH (UID 55 BODYSTRUCTURE " + startupDocument + ")\r\n"
				case omit && rest == 1 && strings.HasPrefix(cmd, "UID FETCH 64 "):
					fallback++
					return "* 64 FETCH (UID 64 BODYSTRUCTURE " + startupDocument + ")\r\n"
				}
				return ""
			})
			r, err := m.query(request{Op: "list", Quick: true})
			if err != nil || !r.Partial {
				t.Fatal("missing first rows", err)
			}
			m.finish()
			r = m.expand(request{Folder: "INBOX", Validity: 42})
			if r.Partial || len(r.Messages) != 30 || !r.Messages[1].Attachment || r.Messages[1].UID != 64 ||
				!r.Messages[10].Attachment || r.Messages[10].UID != 55 || len(m.cache.plans[55]) != 2 {
				t.Fatal("structure polling did not publish the attachment marker")
			}
			if first != 1 || rest != 1 || fallback > 1 || (fallback == 1) != omit {
				t.Fatalf("unexpected commands first=%d rest=%d fallback=%d", first, rest, fallback)
			}
			for _, row := range r.Messages[:3] {
				b := m.cache.find(row.UID)
				if !row.Unread || b == nil || b.seen || string(b.raw) != raw {
					t.Fatal("missing PEEK or changed flags", row.UID)
				}
			}
		})
	}
}

func TestHintPrioritizesTargetDuringReceipt(t *testing.T) {
	const raw = "Content-Type: text/plain\r\n\r\nready"
	allow := make(chan struct{})
	neighbors := make(chan struct{})
	receipt := &imapTask{done: make(chan struct{}), seenUID: 62}
	release := sync.OnceFunc(func() {
		close(allow)
		close(receipt.done)
	})
	var first bool
	m := transcript(t, "MOVE", func(cmd string) string {
		switch {
		case !strings.Contains(cmd, "BODY.PEEK[]") || strings.Contains(cmd, "BODYSTRUCTURE"):
			return ""
		case strings.HasPrefix(cmd, "UID FETCH 65 "):
			first = true
			return fmt.Sprintf("* 65 FETCH (UID 65 FLAGS () RFC822.SIZE %d BODY[]<0> {%d}\r\n%s)\r\n", len(raw), len(raw), raw)
		case first && strings.HasPrefix(cmd, "UID FETCH 63:64 "):
			close(neighbors)
			<-allow
			return "# OK done\r\n"
		}
		return ""
	})
	defer release()
	if _, err := m.selectFolder("INBOX", true); err != nil {
		t.Fatal(err)
	}
	m.cache.sizes = map[uint32]int64{65: 50, 64: 50, 63: 50, 62: 50}
	m.cache.page = newPage(66, 65, 0, []summary{{UID: 62}})
	m.cache.page.partial = true
	m.acknowledgements = []*imapTask{receipt}
	if m.idle() {
		t.Fatal("pending receipt incorrectly made other operations eligible")
	}
	q := request{UID: 65, UIDs: []uint32{64, 63, 62, 65}, Folder: "INBOX", Validity: 42}
	if r := m.hintFrom(q, m); r.Warning != "" {
		t.Fatal("held behind disjoint Seen", r.Warning)
	}
	for _, signal := range []<-chan struct{}{neighbors, m.warmSignals[65]} {
		select {
		case <-signal:
		case <-time.After(2 * time.Second):
			t.Fatal("target delayed by neighbors")
		}
	}
	// The next ordinary hint must expose the completed body to the
	// previewer while the previous hint is still collecting neighbors.
	if r := m.hintFrom(q, m); r.Warning != "busy" {
		t.Fatal("overlapping hint was not deferred")
	}
	if b := m.cache.find(65); b == nil || b.seen || b.claim != nil || m.cache.find(62) != nil || m.seenWait(62) == nil {
		t.Fatal("target not available or pending receipt superseded")
	}
	if m.cache.page.rows[62].Unread {
		t.Fatal("rolled back Seen before the receipt")
	}
	receipt.err = errMissing
	release()
	m.finish()
	if len(m.acknowledgements) != 0 || !m.cache.page.rows[62].Unread {
		t.Fatal("failed receipt for an evicted letter did not restore unread")
	}
}

func TestHintDoesNotRepeatSpareClick(t *testing.T) {
	f := newBlockedReader(t)
	s := attachSpare(t, f, "ok")
	f.m.cache.sizes = map[uint32]int64{1: 80, 2: 80, 3: 80, 4: 80}
	waitSpare(t, f.a.startSpare(f.m, f.v.c), "helper selection")
	spare := f.a.reads.ready(f.m)
	if spare == nil {
		t.Fatal("missing read-only helper")
	}
	done := make(chan struct{})
	defer close(done)
	spare.direct = &clickJob{uid: 2, task: &imapTask{done: done}}
	for _, op := range []string{"hint", "ahead"} {
		q := request{Op: op, Email: testAddress, Folder: "INBOX", Validity: 42, UID: 2, Background: true}
		if r := f.a.handle(t.Context(), q); r.Warning != "busy" || f.m.pending != nil || s.fetches.Load() != 0 {
			t.Fatal("prefetch overlapped with a foreground helper click", op, r.Warning, r.Error)
		}
	}
}

func TestSupersededSwitchBackKeepsPeekOnly(t *testing.T) {
	f := newBlockedReader(t)
	const raw = "Content-Type: text/html\r\n\r\n<p>body 1</p><img src=https://images.example.org/1>"
	f.m.cache.page = newPage(66, 65, 0, []summary{{UID: 1, size: int64(len(raw)), Unread: true}})
	first := f.first(t.Context())
	next := f.click(t.Context(), 2, 3)
	f.result(first, "cancel")
	f.release()
	f.confirmed(f.result(next, ""), 3, "peek 1", "peek 3", "seen 3")
	b := f.m.cache.find(1)
	if b == nil || !b.previous || b.seen || b.claim != nil || f.a.images == nil || f.a.images.uid != 3 {
		t.Fatal("superseded body failed to stay private")
	}
	f.confirmed(f.result(f.click(t.Context(), 3, 1), ""), 1, "peek 1", "peek 3", "seen 3", "seen 1")
	if f.m.cache.find(1).previous || f.a.images == nil || f.a.images.uid != 1 {
		t.Fatal("explicit open did not promote the cached body")
	}
}

func TestSupersededBoundsAndFlags(t *testing.T) {
	m := &mailbox{}
	m.cache.folder, m.cache.validity = "INBOX", 42
	m.cache.page = newPage(66, 65, 0, []summary{
		{UID: 1, Unread: true, size: 3}, {UID: 2, Unread: true, size: 3},
		{UID: 3, Unread: false, size: 3}, {UID: 4, Unread: true, size: warmLimit + 1},
	})
	for uid := uint32(1); uid <= 5; uid++ {
		b := &cachedLetter{uid: uid, raw: []byte("old")}
		if uid == 4 {
			b.raw = make([]byte, warmLimit+1)
		}
		m.keepPrevious(&clickJob{started: time.Now(), task: &imapTask{}, uid: uid, letter: b})
	}
	if len(m.cache.entries) != 1 || m.cache.find(2) == nil {
		t.Fatal("kept oversized, stale, absent or multiple superseded messages")
	}
	m.cache.remember(cachedLetter{uid: 1, seen: true, raw: []byte("new")})
	m.keepPrevious(&clickJob{started: time.Now(), task: &imapTask{}, uid: 1, letter: &cachedLetter{uid: 1, raw: []byte("old")}})
	if b := m.cache.find(1); b == nil || !b.seen || string(b.raw) != "new" {
		t.Fatal("superseded job replaced a more recent entry")
	}
}

func TestSlowHintLeavesRoomForDirectClick(t *testing.T) {
	m := transcript(t, "MOVE", func(cmd string) string {
		if !strings.HasPrefix(cmd, "UID FETCH 65 ") || !strings.Contains(cmd, "BODY.PEEK[]") {
			t.Errorf("unexpected background traffic: %s", cmd)
		}
		return "# OK done\r\n"
	})
	if _, err := m.selectFolder("INBOX", true); err != nil {
		t.Fatal(err)
	}
	m.cache.sizes = map[uint32]int64{65: 56 << 10, 64: 56 << 10, 63: 56 << 10}
	m.warmDelay = 2 * time.Second
	m.hint(request{Folder: "INBOX", Validity: 42, UID: 65, UIDs: []uint32{64, 63}})
	if len(m.warming) != 1 || m.warming[0] != 65 {
		t.Fatal("slow hint priority lost", m.warming)
	}
	m.finish()
	for _, tc := range []struct {
		sizes []int64
		want  int
	}{
		{[]int64{10 << 10, 20 << 10, 34 << 10}, 3},
		{[]int64{10 << 10, 20 << 10, 35 << 10}, 2},
		{[]int64{189 << 10, 1}, 1},
		{nil, 0},
	} {
		var rows []summary
		for _, n := range tc.sizes {
			rows = append(rows, summary{size: n})
		}
		if got := len(lightGroup(rows)); got != tc.want {
			t.Fatalf("size %v warmed %d", tc.sizes, got)
		}
	}
}
