package main

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const selectiveText = "<div>quick note<img src=\"https://example.org/test.png\"></div>"

func limitedReply(cmd string) string {
	var out strings.Builder
	out.WriteString("* 65 FETCH (UID 65 FLAGS ()")
	for _, field := range []struct{ key, value string }{
		{"HEADER", "From: Sender <sender@example.org>\r\nTo: Reader <reader@example.org>\r\n\r\n"},
		{"1.MIME", "Content-Type: text/html; charset=utf-8\r\n\r\n"},
		{"1", selectiveText},
		{"2.MIME", "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=letter.pdf\r\n\r\n"},
	} {
		if !strings.Contains(cmd, "BODY.PEEK["+field.key+"]<0.") {
			return ""
		}
		fmt.Fprintf(&out, " BODY[%s]<0> {%d}\r\n%s", field.key, len(field.value), field.value)
	}
	return out.String() + ")\r\n"
}

func sectionInbox(t *testing.T, size int, handler func(string) string) (*app, *mailbox, request) {
	t.Helper()
	m := transcript(t, "MOVE", func(cmd string) string {
		if strings.HasPrefix(cmd, "FETCH 36:65 ") {
			tree := fmt.Sprintf(`(("TEXT" "HTML" NIL NIL NIL "7BIT" %d 1 NIL NIL NIL NIL)("APPLICATION" "PDF" NIL NIL NIL "BINARY" %d NIL ("ATTACHMENT" NIL) NIL NIL) "MIXED" NIL NIL NIL NIL)`, len(selectiveText), size)
			return fmt.Sprintf("* 65 FETCH (UID 65 FLAGS () RFC822.SIZE %d ENVELOPE (NIL \"hi\" NIL NIL NIL NIL NIL NIL NIL NIL) BODYSTRUCTURE %s)\r\n", size+600, tree)
		}
		return handler(cmd)
	})
	a := &app{vault: &testVault{c: credential{testAddress, dummy, 1}}, account: testAddress, version: 1, box: m}
	t.Cleanup(a.stopPictures)
	r := a.handle(t.Context(), request{Op: "list", Email: testAddress, Folder: "INBOX"})
	if r.Error != "" || len(r.Messages) != 1 || !r.Messages[0].Attachment || !r.Messages[0].Unread {
		t.Fatal("missing inbox row", r.Error)
	}
	return a, m, request{Op: "hint", Email: testAddress, Folder: "INBOX", Validity: 42, UID: 65, Background: true}
}

func TestSectionWarm(t *testing.T) {
	for _, op := range []string{"hint", "ahead"} {
		for _, size := range []int{300 << 10, 8 << 20} {
			t.Run(fmt.Sprintf("%s-%d", op, size), func(t *testing.T) {
				var fetches, seen atomic.Int32
				a, m, q := sectionInbox(t, size, func(cmd string) string {
					switch {
					case strings.HasPrefix(cmd, "UID FETCH 65 ") && !strings.Contains(cmd, "BODY.PEEK[2]") && !strings.Contains(cmd, "BODY.PEEK[]"):
						fetches.Add(1)
						return limitedReply(cmd)
					case cmd == `UID STORE 65 +FLAGS.SILENT (\Seen)`:
						seen.Add(1)
						return "# OK done\r\n"
					}
					return ""
				})
				q.Op = op
				r := a.handle(t.Context(), q)
				if r.Error != "" || m.pending == nil || m.cache.aheadCount != headerLimit+2*mimeLimit+int64(len(selectiveText)) {
					t.Fatal("not queued or unbounded", r, m.cache.aheadCount)
				}
				m.finish()
				b := m.cache.find(65)
				if b == nil || len(b.parts) != 2 || len(b.raw) > 2048 || b.seen || b.claim != nil || fetches.Load() != 1 || seen.Load() != 0 || a.images != nil {
					t.Fatal("invalid prefetch or side effects")
				}
				b.prime()
				if r := a.handle(t.Context(), q); r.Previews[65] != "quick note" || m.pending != nil {
					t.Fatal("missing preview or duplicate", r)
				}
				q.Op, q.Pick, q.Background = "read", 1, false
				opened := a.handle(t.Context(), q)
				if opened.Error != "" || opened.View == nil || len(opened.View.Remote) != 1 || opened.Body != "quick note" || opened.Receipt == 0 || opened.Mail == nil || len(opened.Mail.Files) != 1 {
					t.Fatal("cached body incomplete", opened.Error)
				}
				f := opened.Mail.Files[0]
				if f.Name != "letter.pdf" || f.Part != sectionOffset+2 || f.Size != int64(size) || a.images == nil {
					t.Fatal("wrong file or picture access", f)
				}
				m.finish()
				if fetches.Load() != 1 || seen.Load() != 1 {
					t.Fatal("opened without 1 PEEK and 1 STORE")
				}
			})
		}
	}
}

func TestSectionWarmDenied(t *testing.T) {
	var requests atomic.Int32
	a, m, q := sectionInbox(t, 8<<20, func(cmd string) string {
		if strings.HasPrefix(cmd, "UID FETCH 65 ") && !strings.Contains(cmd, "BODY.PEEK[2]") && !strings.Contains(cmd, "BODY.PEEK[]") {
			requests.Add(1)
			return "# NO try later\r\n"
		}
		return ""
	})
	for _, change := range []func(*request){
		func(q *request) { q.Folder = "Spam" }, func(q *request) { q.Validity++ }, func(q *request) { q.UID++ },
		func(q *request) { q.Offset = 30 }, func(q *request) { q.Background = false }, func(q *request) { q.Filter = "starred" },
	} {
		stale := q
		change(&stale)
		a.handle(t.Context(), stale)
		if m.pending != nil {
			t.Fatal("stale or invalid hint started a PEEK")
		}
	}
	until := m.cache.page.until
	m.cache.page.until = time.Now().Add(-time.Minute)
	a.handle(t.Context(), q)
	m.cache.page.until = until
	m.cache.aheadCount = aheadBudget - 1
	a.handle(t.Context(), q)
	m.cache.aheadCount = 0
	if m.pending != nil {
		t.Fatal("expired or over budget")
	}
	for _, op := range []string{"hint", "ahead", "hint"} {
		q.Op = op
		a.handle(t.Context(), q)
		m.finish()
	}
	if requests.Load() != 1 || m.cache.find(65) != nil {
		t.Fatal("repeated or retained failed peek")
	}
}

func TestSectionWarmBoundaries(t *testing.T) {
	for _, plan := range [][]sectionPart{
		nil, {{size: 100}}, {{size: 8 << 20, deferFile: true}},
		{{size: 500 << 10}, {size: 8 << 20, deferFile: true}},
		{{size: 1}, {size: 5, deferFile: true}},
	} {
		if sectionCost(plan) != 0 {
			t.Fatal(plan)
		}
	}
}
