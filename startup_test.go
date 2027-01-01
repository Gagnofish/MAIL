package main

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// Large sizes prevent the test fixture from initiating body prefetches.
func inboxRows(first, last int) string {
	var out strings.Builder
	for i := first; i <= last; i++ {
		fmt.Fprintf(&out, "* %d FETCH (UID %d RFC822.SIZE 300000 FLAGS () ENVELOPE (NIL \"subject %d\" NIL NIL NIL NIL NIL NIL NIL NIL))\r\n", i, i, i)
	}
	return out.String()
}

func TestFirstScreenBeforeTail(t *testing.T) {
	allow := make(chan struct{})
	release := sync.OnceFunc(func() { close(allow) })
	m := transcript(t, "MOVE", func(cmd string) string {
		switch {
		case strings.HasPrefix(cmd, "FETCH 56:65 ") && strings.Contains(cmd, "ENVELOPE"):
			return inboxRows(56, 65)
		case strings.HasPrefix(cmd, "FETCH 36:55 ") && strings.Contains(cmd, "ENVELOPE"):
			<-allow
			return inboxRows(36, 55)
		}
		return ""
	})
	defer release()
	q := request{Op: "list", Quick: true, Folder: "INBOX"}
	r, err := m.query(q)
	if err != nil || len(r.Messages) != 10 || !r.Partial || r.Total != 65 || r.Messages[0].UID != 65 || r.Messages[9].UID != 56 || !r.Messages[0].Unread {
		t.Fatal("latest ten not available independently", err, len(r.Messages))
	}
	more := request{Op: "expand", Folder: "INBOX", Validity: 42}
	if m.expand(more).Warning != "busy" {
		t.Fatal("published a half-filled page")
	}
	// Model a locally acknowledged Seen edit on one of the first ten.
	m.cache.updateFlag(65, "read", true)
	if !r.Messages[0].Unread {
		t.Fatal("mutated a returned response")
	}
	release()
	m.finish()
	rest := m.expand(more)
	if len(rest.Messages) != 30 || rest.Partial || !rest.Move || len(rest.Folders) < 3 || rest.Messages[0].Unread {
		t.Fatal("incomplete page or lost local flags", rest.Warning, len(rest.Messages))
	}
	for i, row := range rest.Messages {
		if row.UID != uint32(65-i) || row.Subject != fmt.Sprintf("subject %d", 65-i) {
			t.Fatal("wrong row", i)
		}
	}
	more.Validity++
	if m.expand(more).Warning != "refresh" {
		t.Fatal("reused another mailbox generation")
	}
	again, err := m.query(q)
	if err != nil || !again.Cached || len(again.Messages) != 30 {
		t.Fatal("reload should use the active connection", err)
	}
}

func TestFirstScreenRejectsChangedPage(t *testing.T) {
	for _, tail := range []string{inboxRows(36, 54), inboxRows(36, 55) + "* 66 EXISTS\r\n", "# NO try again\r\n"} {
		m := transcript(t, "MOVE", func(cmd string) string {
			if strings.HasPrefix(cmd, "FETCH 56:65 ") {
				return inboxRows(56, 65)
			}
			if strings.HasPrefix(cmd, "FETCH 36:55 ") {
				return tail
			}
			return ""
		})
		_, err := m.query(request{Op: "list", Quick: true})
		if err != nil {
			t.Fatal(err)
		}
		m.finish()
		if m.expand(request{Folder: "INBOX", Validity: 42}).Warning != "refresh" || len(m.cache.pages) != 0 {
			t.Fatal("made stale or incomplete results pageable")
		}
	}
}

func TestFirstScreenFallback(t *testing.T) {
	m := transcript(t, "MOVE", func(cmd string) string {
		if strings.HasPrefix(cmd, "FETCH ") && strings.Contains(cmd, "BODYSTRUCTURE") {
			return "# NO tree unavailable\r\n"
		}
		if strings.HasPrefix(cmd, "FETCH 36:65 ") {
			return inboxRows(36, 65)
		}
		return ""
	})
	r, err := m.query(request{Op: "list", Quick: true})
	if err != nil || len(r.Messages) != 30 || r.Partial {
		t.Fatal("lost envelope-only fallback", err)
	}
}

func TestAheadBudget(t *testing.T) {
	m := transcript(t, "MOVE", func(cmd string) string {
		if strings.HasPrefix(cmd, "UID FETCH ") && strings.Contains(cmd, "BODY.PEEK[]") {
			// Omit bodies deliberately. Never keep retrying failed hints.
			return "# OK peek\r\n"
		}
		return ""
	})
	if _, err := m.selectFolder("INBOX", true); err != nil {
		t.Fatal(err)
	}
	var rows []summary
	for i := 65; i > 35; i-- {
		rows = append(rows, summary{UID: uint32(i), size: 64 << 10})
	}
	m.cache.page = newPage(66, 65, 0, rows)
	q := request{Folder: "INBOX", Validity: 42}
	if r := m.ahead(request{Folder: "Spam", Validity: 42}); r.Warning != "" || m.pending != nil {
		t.Fatal("wrong mailbox")
	}
	if r := m.ahead(request{Folder: "INBOX", Validity: 43}); r.Warning != "" || m.pending != nil {
		t.Fatal("stale generation")
	}
	m.cache.aheadCount = aheadBudget - 5*(64<<10)
	for _, n := range []int{4, 1} {
		r := m.ahead(q)
		if r.Warning != "more" || len(m.warming) != n {
			t.Fatal("incorrect prefetch group", len(m.warming))
		}
		m.finish()
	}
	if m.ahead(q).Warning != "" || m.cache.aheadCount != aheadBudget || len(m.cache.tried) != 5 {
		t.Fatal("over budget or repeated requests")
	}
	m.cache.page.until = time.Now().Add(-time.Second)
	m.cache.aheadCount = 0
	if m.ahead(q).Warning != "" {
		t.Fatal("used expired metadata")
	}
}
