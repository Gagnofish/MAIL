package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// The previous page has a slow PEEK on the independent read-only reader.
// Require the real primary session to return page two before releasing it.
func TestPageDuringSparePreview(t *testing.T) {
	m := transcript(t, "MOVE", func(cmd string) string {
		var first, last int
		if _, err := fmt.Sscanf(cmd, "FETCH %d:%d ", &first, &last); err != nil || last > 65 || first < 1 {
			return ""
		}
		var rows strings.Builder
		for i := first; i <= last; i++ {
			fmt.Fprintf(&rows, "* %d FETCH (UID %d FLAGS () ENVELOPE (NIL \"row\" NIL NIL NIL NIL NIL NIL NIL NIL))\r\n", i, i)
		}
		return rows.String()
	})
	q := request{Op: "list", Folder: "INBOX"}
	initial, err := m.query(q)
	if err != nil || len(initial.Messages) != 30 {
		t.Fatal("cannot open first page", err)
	}
	spare := newBlockedReader(t)
	defer spare.release()
	m.warmFrom(spare.m, []summary{{UID: 65, size: 96}}, warmLimit)
	waitSpare(t, spare.started, "secondary preview")
	q.Validity, q.Page, q.Offset = initial.Validity, true, 30
	for _, invalid := range []request{{Folder: "Work", Validity: q.Validity}, {Folder: q.Folder, Validity: q.Validity + 1}} {
		if m.pageDuringPreview(invalid) {
			t.Fatal("allowed overlap with a different mailbox generation")
		}
	}
	done := make(chan struct{})
	var page response
	go func() {
		page, err = m.query(q)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		spare.release()
		<-done
		t.Fatal("a preview on a separate connection delayed paging")
	}
	if err != nil || page.Cached || len(page.Messages) != 30 || page.Messages[0].UID != 35 || page.Validity != initial.Validity {
		t.Fatal("unexpected second page", err)
	}
	q.Offset = 0
	back, err := m.query(q)
	if err != nil || !back.Cached || back.Messages[0].UID != 65 {
		t.Fatal("failed to restore the first page", err)
	}
	spare.release()
	m.finish()
	if b := m.cache.find(65); b == nil || b.seen || m.cache.page.offset != 0 || m.pending != nil {
		t.Fatal("late preview lost or changed the current page")
	}
}
