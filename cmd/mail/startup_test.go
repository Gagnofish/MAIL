package main

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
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
			if strings.Contains(cmd, "BODYSTRUCTURE") || !strings.Contains(cmd, "RFC822.SIZE") || !strings.Contains(cmd, "FLAGS") || !strings.Contains(cmd, "INTERNALDATE") {
				t.Errorf("wrong startup fields: %s", cmd)
			}
			return inboxRows(56, 65)
		case strings.HasPrefix(cmd, "FETCH 36:55 ") && strings.Contains(cmd, "ENVELOPE") && !strings.Contains(cmd, "BODYSTRUCTURE"):
			<-allow
			return inboxRows(36, 55)
		case strings.HasPrefix(cmd, "UID FETCH 36:65 ") && strings.Contains(cmd, "BODYSTRUCTURE") && !strings.Contains(cmd, "ENVELOPE"):
			return "# OK done\r\n"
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
	for _, tail := range []string{inboxRows(36, 54), inboxRows(36, 55) + "* 66 EXISTS\r\n", "# NO try again\r\n",
		strings.Replace(inboxRows(36, 55), "UID 55 ", "UID 64 ", 1)} {
		m := transcript(t, "MOVE", func(cmd string) string {
			if strings.HasPrefix(cmd, "FETCH 56:65 ") {
				return inboxRows(56, 65)
			}
			if strings.HasPrefix(cmd, "FETCH 36:55 ") {
				return tail
			}
			if strings.HasPrefix(cmd, "UID FETCH 56:65 ") {
				return "# OK done\r\n"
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
		if strings.HasPrefix(cmd, "FETCH 56:65 ") {
			return "# NO try again\r\n"
		}
		if strings.HasPrefix(cmd, "FETCH 36:55 ") {
			return inboxRows(36, 55)
		}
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

const (
	startupDocument = `(("TEXT" "PLAIN" NIL NIL NIL "7BIT" 9 1 NIL NIL NIL NIL)("APPLICATION" "PDF" NIL NIL NIL "BASE64" 720000 NIL ("ATTACHMENT" NIL) NIL NIL) "MIXED" NIL NIL NIL NIL)`
	startupText     = `("TEXT" "PLAIN" NIL NIL NIL "7BIT" 720000 1000 NIL NIL NIL NIL)`
)

func TestDeferredStartupTrees(t *testing.T) {
	// Hold a tree reply until the user has both a complete page and an
	// opened body. The first PEEK must precede either tree command.
	allow := make(chan struct{})
	release := sync.OnceFunc(func() { close(allow) })
	trees := make(chan struct{})
	const raw = "Content-Type: text/plain\r\n\r\nready"
	var peeked bool
	m := transcript(t, "MOVE", func(cmd string) string {
		switch {
		case strings.HasPrefix(cmd, "FETCH 56:65 "):
			rows := strings.ReplaceAll(inboxRows(56, 64), "300000", "730000")
			return rows + strings.Replace(inboxRows(65, 65), "300000", fmt.Sprint(len(raw)), 1)
		case strings.HasPrefix(cmd, "FETCH 36:55 "):
			return inboxRows(36, 55)
		case strings.HasPrefix(cmd, "UID FETCH 65 ") && strings.Contains(cmd, "BODY.PEEK[]"):
			peeked = true
			return fmt.Sprintf("* 65 FETCH (UID 65 FLAGS (\\Seen) RFC822.SIZE %d BODY[]<0> {%d}\r\n%s)\r\n", len(raw), len(raw), raw)
		case peeked && strings.HasPrefix(cmd, "UID FETCH 65 ") && strings.Contains(cmd, "BODYSTRUCTURE"):
			return "* 65 FETCH (UID 65 BODYSTRUCTURE " + startupText + ")\r\n"
		case peeked && strings.HasPrefix(cmd, "UID FETCH 36:64 ") && strings.Contains(cmd, "BODYSTRUCTURE"):
			close(trees)
			<-allow
			return "* 64 FETCH (UID 64 BODYSTRUCTURE " + startupDocument + ")\r\n* 63 FETCH (UID 63 BODYSTRUCTURE " + startupText + ")\r\n"
		}
		return ""
	})
	defer release()
	first, err := m.query(request{Op: "list", Quick: true})
	if err != nil || !first.Partial || len(first.Messages) < 10 || first.Messages[1].Attachment {
		t.Fatal("first rows must not wait for attachment markers", err)
	}
	select {
	case <-trees:
	case <-time.After(2 * time.Second):
		t.Fatal("metadata command did not start")
	}
	if m.tail != nil {
		<-m.tail.task.done
	}
	if m.foldersDone != nil {
		<-m.foldersDone
	}
	q := request{Folder: "INBOX", Validity: 42}
	before := m.expand(q)
	if !before.Partial || len(before.Messages) != 30 || !m.structureBusy(63) || !m.structureBusy(55) || m.structureBusy(35) {
		t.Fatal("pending trees blocked the list or reserved the wrong UIDs")
	}
	read, err := m.query(request{Op: "read", UID: 65, Validity: 42})
	if err != nil || read.Body != "ready" || !read.Seen {
		t.Fatal("first message not available", err)
	}
	m.cache.updateFlag(64, "read", true)
	release()
	m.finish()
	after := m.expand(q)
	if after.Partial || len(after.Messages) != 30 || !after.Messages[1].Attachment || after.Messages[1].Unread || before.Messages[1].Attachment || m.structuresPending() {
		t.Fatal("missing marker, lost flags or changed a published response")
	}
	parts, err := m.structure(64)
	if err != nil || len(parts) != 2 || !parts[1].deferFile {
		t.Fatal("missing plan for deferred file", err)
	}
	if parts, err := m.structure(63); err != nil || parts == nil || len(parts) != 0 {
		t.Fatal("known unsplittable message lost its negative result", err)
	}
}

func TestStartupTreesStayWithTheirPage(t *testing.T) {
	ready, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	m := transcript(t, "MOVE", func(cmd string) string {
		switch {
		case strings.HasPrefix(cmd, "FETCH 56:65 "):
			return inboxRows(56, 65)
		case strings.HasPrefix(cmd, "FETCH 36:55 "):
			return inboxRows(36, 55)
		case strings.HasPrefix(cmd, "UID FETCH 36:65 ") && strings.Contains(cmd, "BODYSTRUCTURE"):
			close(ready)
			<-release
			return "* 65 FETCH (UID 65 BODYSTRUCTURE " + startupDocument + ")\r\n"
		case strings.HasPrefix(cmd, "FETCH 6:35 "):
			return inboxRows(6, 35)
		}
		return ""
	})
	defer unblock()
	if _, err := m.query(request{Op: "list", Quick: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("tree command did not start")
	}
	if m.tail != nil {
		<-m.tail.task.done
	}
	if m.foldersDone != nil {
		<-m.foldersDone
	}
	more := request{Op: "expand", Folder: "INBOX", Validity: 42}
	if r := m.expand(more); !r.Partial || len(r.Messages) != 30 {
		t.Fatal("the list should already be pageable")
	}
	unblock()
	next := request{Op: "list", Page: true, Folder: "INBOX", Validity: 42, Offset: 30}
	if r, err := m.query(next); err != nil || len(r.Messages) != 30 || r.Messages[0].UID != 35 || r.Messages[0].Attachment {
		t.Fatal("metadata leaked onto page two", err)
	}
	if r := m.expand(more); r.Warning != "refresh" || m.cache.page.offset != 30 {
		t.Fatal("a stale expand switched the active page")
	}
	next.Offset = 0
	if r, err := m.query(next); err != nil || !r.Cached || r.Partial || len(r.Messages) != 30 || !r.Messages[0].Attachment {
		t.Fatal("back navigation lost metadata", err)
	}
}

func TestUnknownTreeFetchedOnce(t *testing.T) {
	var calls atomic.Int32
	m := transcript(t, "MOVE", func(cmd string) string {
		switch {
		case strings.HasPrefix(cmd, "FETCH 56:65 "):
			return strings.ReplaceAll(inboxRows(56, 65), "300000", "730000")
		case strings.HasPrefix(cmd, "FETCH 36:55 "):
			return inboxRows(36, 55)
		case strings.HasPrefix(cmd, "UID FETCH 36:64 ") && strings.Contains(cmd, "BODYSTRUCTURE"):
			return "# NO unavailable\r\n"
		case strings.HasPrefix(cmd, "UID FETCH 65 ") && strings.Contains(cmd, "BODYSTRUCTURE"):
			if calls.Add(1) == 1 {
				return "# NO unavailable\r\n"
			}
			return "* 65 FETCH (UID 65 BODYSTRUCTURE " + startupText + ")\r\n"
		}
		return ""
	})
	if _, err := m.query(request{Op: "list", Quick: true}); err != nil {
		t.Fatal(err)
	}
	m.finish()
	for range 2 {
		if parts, err := m.structure(65); err != nil || parts == nil || len(parts) != 0 {
			t.Fatal("could not resolve the missing MIME tree", err)
		}
		r := m.expand(request{Folder: "INBOX", Validity: 42})
		if r.Partial || len(r.Messages) != 30 {
			t.Fatal("failed metadata invalidated the list")
		}
	}
	if calls.Load() != 2 {
		t.Fatal("refetched a known unsplittable message")
	}
}

func TestListCachesUnsplitTree(t *testing.T) {
	m := transcript(t, "MOVE", func(cmd string) string {
		if strings.HasPrefix(cmd, "FETCH 36:65 ") {
			return "* 65 FETCH (UID 65 FLAGS () RFC822.SIZE 720000 ENVELOPE (NIL \"subject\" NIL NIL NIL NIL NIL NIL NIL NIL) BODYSTRUCTURE " + startupText + ")\r\n"
		}
		return ""
	})
	if _, err := m.query(request{Op: "list"}); err != nil {
		t.Fatal(err)
	}
	if parts, err := m.structure(65); err != nil || parts == nil || len(parts) != 0 {
		t.Fatal("full lists must preserve negative plans", err)
	}
}

func TestRememberForegroundPlan(t *testing.T) {
	m := transcript(t, "MOVE", func(string) string { return "" })
	if _, err := m.selectFolder("INBOX", true); err != nil {
		t.Fatal(err)
	}
	rows := []summary{
		{UID: 65, size: 720000, Attachment: true, Starred: true},
		{UID: 64, size: 720000, Unread: true},
	}
	m.cache.page = newPage(66, 65, 0, append([]summary(nil), rows...))
	m.activate(rows, false)
	m.cache.rememberPlan(65, []sectionPart{})
	m.cache.rememberPlan(65, nil) // an unknown result cannot erase a known one
	m.cache.rememberPlan(64, []sectionPart{{path: []int{1}}, {path: []int{2}, deferFile: true}})
	m.cache.rememberPlan(12, []sectionPart{}) // a previous page
	if len(m.cache.plans) != 2 || m.cache.plans[65] == nil || m.cache.plans[12] != nil {
		t.Fatal("missing or out-of-page foreground plan")
	}
	if !m.cache.page.rows[65].Starred || !m.cache.page.rows[65].Attachment || !m.cache.page.rows[64].Unread ||
		!m.cache.page.rows[64].Attachment || rows[1].Attachment {
		t.Fatal("changed flags or previously returned rows")
	}
	// Restoring the page must repopulate the active plans without any FETCH.
	m.activate(m.cache.page.messages, false)
	if parts, err := m.structure(65); err != nil || parts == nil || len(parts) != 0 {
		t.Fatal("lost whole-message decision", err)
	}
	if parts, err := m.structure(64); err != nil || len(parts) != 2 || !parts[1].deferFile {
		t.Fatal("lost selective-fetch plan", err)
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
