package main

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

// A local IMAP transcript. Unexpected commands (especially an unscoped
// EXPUNGE) fail the test and close the session immediately.
func transcript(t *testing.T, caps string, reply func(string) string) *mailbox {
	return transcriptList(t, caps, nil, reply)
}

func transcriptList(t *testing.T, caps string, list func(string) string, reply func(string) string) *mailbox {
	t.Helper()
	client, server := net.Pipe()
	server.SetDeadline(time.Now().Add(8 * time.Second))
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer server.Close()
		fmt.Fprintf(server, "* OK [CAPABILITY IMAP4rev1 %s] ready\r\n", caps)
		rd := bufio.NewReader(server)
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			if strings.HasPrefix(cmd, "LOGIN ") {
				fmt.Fprintf(server, "%s OK [CAPABILITY IMAP4rev1 %s] ready\r\n", tag, caps)
				continue
			}
			var result string
			switch {
			case strings.HasPrefix(cmd, "SELECT "):
				result = "* 65 EXISTS\r\n* FLAGS (\\Seen \\Flagged \\Deleted)\r\n* OK [UIDVALIDITY 42] valid\r\n* OK [UIDNEXT 66] next\r\n"
			case list != nil && strings.HasPrefix(cmd, "LIST "):
				result = list(cmd)
			case strings.HasPrefix(cmd, "LIST "):
				result = "* LIST () \"/\" INBOX\r\n* LIST (\\Trash) \"/\" \"Deleted Messages\"\r\n* LIST (\\Archive) \"/\" Stored\r\n* LIST (\\Junk) \"/\" Spam\r\n* LIST () \"/\" Work\r\n"
			default:
				result = reply(cmd)
				if result == "" {
					t.Errorf("unexpected command %s", cmd)
					return
				}
			}
			if !strings.Contains(result, "# ") {
				result += "# OK done\r\n"
			}
			fmt.Fprint(server, strings.ReplaceAll(result, "# ", tag+" "))
		}
	}()
	m, err := login(client, "local", dummy)
	if err != nil {
		client.Close()
		<-done
		t.Fatal(err)
	}
	t.Cleanup(func() { m.close(); <-done })
	return m
}

func TestMailboxUnreadSnapshot(t *testing.T) {
	for _, mode := range []string{"supported", "unsupported", "rejected"} {
		t.Run(mode, func(t *testing.T) {
			count := 0
			caps := "MOVE LIST-EXTENDED SPECIAL-USE"
			if mode != "unsupported" {
				caps += " LIST-STATUS"
			}
			m := transcriptList(t, caps, func(cmd string) string {
				count++
				plain := "* LIST () \"/\" inbox\r\n* LIST (\\Archive) \"/\" Stored\r\n"
				if strings.Contains(cmd, "STATUS (UNSEEN)") {
					if mode == "unsupported" || !strings.Contains(cmd, "SPECIAL-USE") {
						t.Error("wrong capabilities", cmd)
					}
					if mode == "rejected" {
						if count != 1 {
							t.Error("repeated a rejected LIST-STATUS option")
						}
						return "# BAD unsupported\r\n"
					}
					return "* LIST () \"/\" inbox\r\n* STATUS inbox (UNSEEN 63)\r\n" +
						"* LIST (\\Archive) \"/\" Stored\r\n* STATUS Stored (UNSEEN 0)\r\n" +
						"* LIST (\\Noselect) \"/\" Node\r\n* STATUS Node (UNSEEN 1)\r\n"
				}
				if !strings.Contains(cmd, "SPECIAL-USE") {
					t.Error("discarded special folder roles", cmd)
				}
				return plain
			}, func(cmd string) string { return "" })
			m.discover()
			box, err := m.selectFolder("INBOX", true)
			if err != nil {
				t.Fatal(err)
			}
			r := m.listResponse(box, 65)
			if len(r.Folders) != 2 || m.find("archive") != "Stored" {
				t.Fatal("mailbox discovery changed")
			}
			if mode == "supported" && (len(r.Unseen) != 2 || r.Unseen["INBOX"] != 63 || r.Unseen["Stored"] != 0) {
				t.Fatal("incorrect folder counts", r.Unseen)
			}
			if mode != "supported" && r.Unseen != nil {
				t.Fatal("invented counters")
			}
			if m.listResponse(box, 65).Unseen != nil {
				t.Fatal("reused stale folder counts")
			}
			if (mode == "rejected" && count != 2) || (mode != "rejected" && count != 1) {
				t.Fatal("unexpected folder round trips", count)
			}
			if mode == "rejected" {
				m.discover()
				if count != 3 || m.find("archive") != "Stored" {
					t.Fatal("folder role lost or counters unnecessarily retried")
				}
			}
		})
	}
}

func TestCombinedSearchCriteria(t *testing.T) {
	for _, filter := range []string{"unreadStarred", "readStarred"} {
		q := request{Filter: filter, Search: "Design", Scope: "Subject", Since: "2026-05-01", Through: "2026-05-31"}
		c, ok := q.searchCriteria()
		if !ok || len(c.Header) != 1 || c.Header[0].Key != "Subject" || c.Header[0].Value != "Design" ||
			c.Since.Day() != 1 || c.Before.Month() != time.June || c.Before.Day() != 1 {
			t.Fatal("field or date lost from filter", filter)
		}
		if filter == "readStarred" && (len(c.Flag) != 2 || c.Flag[0] != imap.FlagSeen || c.Flag[1] != imap.FlagFlagged || len(c.NotFlag) != 0) {
			t.Fatal("read and flagged criteria", c)
		}
		if filter == "unreadStarred" && (len(c.Flag) != 1 || c.Flag[0] != imap.FlagFlagged || len(c.NotFlag) != 1 || c.NotFlag[0] != imap.FlagSeen) {
			t.Fatal("unread and flagged criteria", c)
		}
	}
	if _, ok := (request{Filter: "readUnknown"}).searchCriteria(); ok {
		t.Fatal("unsupported filter accepted")
	}
}

func TestScopedMove(t *testing.T) {
	for _, tt := range []struct{ name, cap, copy, store, want string }{
		{"confirmed", "UIDPLUS", "# OK [COPYUID 88 2:3 22:23] copied\r\n", "ok", ""},
		{"copy denied", "UIDPLUS", "# NO full\r\n", "", "copyUnknown"},
		{"missing proof", "UIDPLUS", "# OK copy\r\n", "", "copyUnknown"},
		{"incomplete", "UIDPLUS", "# OK [COPYUID 88 2 22] copy\r\n", "", "copyUnknown"},
		{"store failed", "UIDPLUS", "# OK [COPYUID 88 2:3 22:23] copy\r\n", "fail", "action"},
		{"no targeted delete", "IDLE", "", "", "readonly"},
		{"native", "MOVE", "", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			events := make(chan string, 6)
			m := transcript(t, tt.cap, func(cmd string) string {
				events <- cmd
				switch {
				case strings.HasPrefix(cmd, "UID MOVE 2:3 ") && strings.Contains(cmd, "Stored") && tt.cap == "MOVE":
					return "# OK moved\r\n"
				case strings.HasPrefix(cmd, "UID COPY 2:3 ") && strings.Contains(cmd, "Stored"):
					return tt.copy
				case cmd == "UID STORE 2:3 +FLAGS.SILENT (\\Deleted)" && tt.store != "":
					if tt.store == "fail" {
						return "# NO denied\r\n"
					}
					return "# OK stored\r\n"
				case cmd == "UID EXPUNGE 2:3" && tt.store == "ok":
					return "* 2 EXPUNGE\r\n* 2 EXPUNGE\r\n"
				}
				return ""
			})
			m.discover()
			box, e := m.selectFolder("INBOX", true)
			if e != nil || m.listResponse(box, 65).Move != (tt.cap != "IDLE") {
				t.Fatal("wrong capabilities", e)
			}
			q := request{Op: "change", UID: 3, UIDs: []uint32{2}, Change: "move", Destination: "Stored", Validity: 42}
			r, e := m.query(q)
			expected := 1
			if tt.cap == "IDLE" {
				expected = 0
			} else if tt.store == "ok" {
				expected = 3
			} else if tt.store == "fail" {
				expected = 2
			}
			if r.Error != tt.want || e != nil || len(events) != expected {
				t.Fatal(r.Error, e, len(events))
			}
			if tt.store == "ok" && (!strings.HasPrefix(<-events, "UID COPY ") || !strings.HasPrefix(<-events, "UID STORE ") || <-events != "UID EXPUNGE 2:3") {
				t.Fatal("unsafe order")
			}
		})
	}
}

func TestTrashConfirmationAndBatch(t *testing.T) {
	cmds := make(chan string, 12)
	m := transcript(t, "UIDPLUS", func(cmd string) string {
		cmds <- cmd
		switch {
		case strings.HasPrefix(cmd, "UID SEARCH "):
			return "* SEARCH 2 6\r\n"
		case cmd == "UID STORE 2,6 +FLAGS.SILENT (\\Deleted)", cmd == "UID EXPUNGE 2,6", cmd == "UID STORE 2,6 +FLAGS.SILENT (\\Seen)":
			return "# OK done\r\n"
		case strings.HasPrefix(cmd, "UID FETCH 2 ") && strings.Contains(cmd, "BODY.PEEK[HEADER]"):
			return "* 2 FETCH (UID 2 BODY[HEADER]<0> {9}\r\nFrom: x\r\n)\r\n"
		}
		return ""
	})
	m.discover()
	trash := m.find("trash")
	if trash != "Deleted Messages" || m.find("junk") != "Spam" {
		t.Fatal("wrong special-use mapping")
	}
	for _, ids := range [][]uint32{{0}, {1}, make([]uint32, 30)} {
		if _, ok := selectedIDs(request{UID: 1, UIDs: ids}); ok {
			t.Fatal("unsafe list")
		}
	}
	q := request{Op: "change", UID: 2, Change: "purge", Validity: 42}
	if r, e := m.query(q); e != nil || r.Error != "readonly" {
		t.Fatal("purge outside trash")
	}
	q.Folder = trash
	q.Validity = 41
	if _, e := m.query(q); e != errMissing {
		t.Fatal("stale selection")
	}
	q.Op = "headers"
	q.Validity = 42
	if r, e := m.query(q); e != nil || r.Body != "From: x\r\n" {
		t.Fatal("headers", e, r.Body)
	}
	q.Op = "folder"
	q.Change = "readAll"
	if r, e := m.query(q); e != nil || r.Error != "" {
		t.Fatal("read all", r.Error, e)
	}
	q.Change = "preview"
	r, e := m.query(q)
	if e != nil || r.Next == "" || r.Total != 2 || len(cmds) != 4 {
		t.Fatal("invalid snapshot", e, r.Error, len(cmds))
	}
	q.Change = "empty"
	q.Ticket = r.Next
	if r, e := m.query(q); e != nil || r.Error != "" || len(cmds) != 6 {
		t.Fatal("purge", r.Error, e)
	}
	if r, _ := m.query(q); r.Error == "" || len(cmds) != 6 {
		t.Fatal("reused confirmation")
	}
}

func TestNeighborPages(t *testing.T) {
	calls := make(chan string, 20)
	m := transcript(t, "MOVE", func(cmd string) string {
		calls <- cmd
		if cmd == "UID STORE 65 +FLAGS.SILENT (\\Flagged)" {
			return "# OK flagged\r\n"
		}
		var first, last int
		if _, e := fmt.Sscanf(cmd, "FETCH %d:%d ", &first, &last); e != nil || first <= 0 || last > 65 || !strings.Contains(cmd, "BODYSTRUCTURE") {
			return ""
		}
		var out strings.Builder
		for i := first; i <= last; i++ {
			fmt.Fprintf(&out, "* %d FETCH (UID %d RFC822.SIZE 300000 FLAGS () ENVELOPE (NIL \"subject\" NIL NIL NIL NIL NIL NIL NIL NIL))\r\n", i, i)
		}
		return out.String()
	})
	q := request{Op: "list", Folder: "INBOX"}
	r, e := m.query(q)
	if e != nil || r.Cached || len(r.Messages) != 30 || r.Messages[0].UID != 65 {
		t.Fatal("initial", e)
	}
	m.cache.remember(cachedLetter{uid: 65, raw: []byte("cached")})
	if r, e := m.query(request{Op: "change", Change: "star", Validity: 42, UID: 65}); e != nil || r.Error != "" {
		t.Fatal("star")
	}
	if r.Messages[0].Starred {
		t.Fatal("response aliases mutable cache")
	}
	q.Validity = 42
	q.Page = true
	q.Offset = 30
	if !m.prefetchPage(q) {
		t.Fatal("speculative fetch not started")
	}
	r, e = m.query(q)
	if e != nil || !r.Cached || len(r.Messages) != 30 || r.Messages[0].UID != 35 || m.cache.find(65) == nil {
		t.Fatal("second page", e)
	}
	q.Offset = 0
	r, e = m.query(q)
	if e != nil || !r.Cached || !r.Messages[0].Starred || len(calls) != 3 {
		t.Fatal("back page", e, len(calls))
	}
	q.Offset = 30
	q.Validity = 333
	if _, ok := m.pageFor(q); ok {
		t.Fatal("stale generation")
	}
	q.Validity = 42
	q.Folder = "Work"
	if _, ok := m.pageFor(q); ok {
		t.Fatal("different folder")
	}
	q.Folder = "INBOX"
	for i := range m.cache.pages {
		m.cache.pages[i].until = time.Now().Add(-time.Second)
	}
	if _, ok := m.pageFor(q); ok {
		t.Fatal("stale page")
	}
	m.invalidateMoved(imap.UIDSetNum(65))
	if m.cache.find(65) != nil || len(m.cache.pages) != 0 {
		t.Fatal("stale moved mail")
	}
}

func TestNavigationUsesRecentDirectoryButAlwaysSearches(t *testing.T) {
	lists := make(chan struct{}, 8)
	queries := make(chan struct{}, 8)
	m := transcriptList(t, "MOVE", func(string) string {
		lists <- struct{}{}
		return "* LIST () \"/\" INBOX\r\n* LIST () \"/\" Work\r\n"
	}, func(cmd string) string {
		if strings.HasPrefix(cmd, "UID SEARCH ") {
			queries <- struct{}{}
			return "* SEARCH\r\n"
		}
		return ""
	})
	m.discover()
	if _, err := m.selectFolder("INBOX", true); err != nil {
		t.Fatal(err)
	}
	m.cache.remember(cachedLetter{uid: 65, raw: []byte("click")})
	q := request{Op: "list", Folder: "INBOX", Validity: 42, Reset: true, Scope: "Subject", Search: "missing"}
	check := func(reselect bool, want int) {
		t.Helper()
		before, searches := m.cache.selectedAt, len(queries)
		r, err := m.query(q)
		if err != nil || r.Error != "" || r.Total != 0 || r.Cached || len(queries) != searches+1 ||
			len(lists) != want || (m.cache.selectedAt != before) != reselect {
			t.Fatalf("select %v, lists %d, searches %d, error %v, %s", m.cache.selectedAt != before, len(lists), len(queries), err, r.Error)
		}
	}
	check(false, 1)
	q.Filter = "unread"
	check(false, 1)
	if m.cache.find(65) == nil {
		t.Fatal("an empty search discarded an unrelated open message")
	}
	q.Validity = 1234
	check(true, 1)
	q.Validity = 42
	m.cache.selectedAt = time.Now().Add(-2 * time.Minute)
	m.discoveredAt = time.Now().Add(-2 * time.Minute)
	check(true, 2)
	q.Folder = "Work"
	check(true, 2)
	if m.cache.find(65) != nil {
		t.Fatal("changed folder retained other mail")
	}
	q.Reset = false
	check(true, 3)
}

func TestMultipleSearchTerms(t *testing.T) {
	commands := make(chan string, 4)
	m := transcript(t, "UIDPLUS", func(cmd string) string {
		commands <- cmd
		return "* SEARCH\r\n"
	})
	q := request{Op: "list", Folder: "INBOX", Search: "agenda", Scope: "Body", Filter: "unreadStarred",
		Since: "2026-03-10", Through: "2026-03-12", Validity: 42, Page: true,
		Terms: []searchTerm{{"studio", "Subject"}, {"team", "From"}, {"usual", ""}}}
	r, err := m.query(q)
	if err != nil || r.Error != "" || r.Cached || len(commands) != 1 {
		t.Fatal("expected one filtered server search", r.Error, err, len(commands))
	}
	line := <-commands
	for _, word := range []string{"UID SEARCH", "studio", "team", "agenda", "UNSEEN", "FLAGGED", "10-Mar-2026", "13-Mar-2026"} {
		if !strings.Contains(line, word) {
			t.Fatalf("lost %q in %s", word, line)
		}
	}
	if strings.Count(line, "usual") != 4 || strings.Count(line, "OR ") != 3 {
		t.Fatal(line)
	}
	q.Search = "second"
	q.Scope = ""
	c, ok := q.searchCriteria()
	if !ok || len(c.Or) != 2 || len(c.Header) != 2 {
		t.Fatal("lost nested OR or header", c)
	}
	q.Search = ""
	q.Filter = ""
	q.Since = ""
	q.Through = ""
	if !q.filtered() || q.paging() {
		t.Fatal("terms alone must never hit an unfiltered page")
	}
	for _, term := range []searchTerm{{"x", "Invalid"}, {"\t", ""}, {"line\r\n", "Body"}, {"a\x00", "From"}, {strings.Repeat("a", 401), "Subject"}} {
		q.Terms[1] = term
		if _, ok := q.searchCriteria(); ok {
			t.Fatal("invalid term", term)
		}
	}
	q.Terms[1] = searchTerm{"team", "From"}
	q.Terms = append(q.Terms, searchTerm{"other", ""})
	if _, ok := q.searchCriteria(); ok {
		t.Fatal("too many additional terms")
	}
}

func TestFolderOperationsAndSearch(t *testing.T) {
	checks := make(chan string, 12)
	m := transcript(t, "UIDPLUS", func(cmd string) string {
		checks <- cmd
		switch {
		case strings.HasPrefix(cmd, "CREATE ") && strings.Contains(cmd, "Work/Plans"):
			return "# OK created\r\n"
		case strings.HasPrefix(cmd, "STATUS "):
			return "* STATUS Work (MESSAGES 2 UIDVALIDITY 42)\r\n"
		case strings.HasPrefix(cmd, "RENAME ") && strings.Contains(cmd, "Notes"):
			return "# OK renamed\r\n"
		case strings.HasPrefix(cmd, "UID SEARCH ") && strings.Contains(cmd, `SINCE "1-Jan-2027"`) && strings.Contains(cmd, `BEFORE "3-Jan-2027"`) && strings.Contains(cmd, "BODY") && strings.Contains(cmd, "meeting"):
			return "* SEARCH\r\n"
		}
		return ""
	})
	q := request{Op: "folder", Validity: 42, Folder: "Work", Change: "create", Destination: "Work/Plans"}
	if r, e := m.query(q); e != nil || r.Error != "" {
		t.Fatal("nested folder", r.Error, e)
	}
	q.Change = "delete"
	if r, e := m.query(q); e != nil || r.Error != "notEmpty" {
		t.Fatal("nonempty folder", r.Error, e)
	}
	q.Folder = "Stored"
	if r, e := m.query(q); e != nil || r.Error != "readonly" {
		t.Fatal("archive protected", r.Error, e)
	}
	q.Folder = "Work"
	q.Change = "rename"
	q.Destination = "Notes"
	if r, e := m.query(q); e != nil || r.Error != "" {
		t.Fatal("rename", r.Error, e)
	}
	q = request{Op: "list", Scope: "Body", Search: "meeting", Since: "2027-01-01", Through: "2027-01-02", Page: true, Validity: 42}
	if r, e := m.query(q); e != nil || r.Error != "" || r.Cached || len(checks) != 5 {
		t.Fatal("filtered list", r.Error, e, len(checks))
	}
	q.Through = "2026-12-31"
	if _, ok := q.searchCriteria(); ok {
		t.Fatal("inverted date range")
	}
	q.Through = ""
	q.Scope = "Unexpected"
	if _, ok := q.searchCriteria(); ok {
		t.Fatal("unknown field")
	}
	if roleOf(&imap.ListData{Mailbox: "INBOX/Archive", Delim: '/'}) != "archive" {
		t.Fatal("prefixed mailbox")
	}
}

func TestPageWithoutTimeToPrefetch(t *testing.T) {
	m := transcript(t, "MOVE", func(cmd string) string {
		var first, last int
		if _, e := fmt.Sscanf(cmd, "FETCH %d:%d ", &first, &last); e != nil || first <= 0 || last > 65 {
			return ""
		}
		var out strings.Builder
		for id := first; id <= last; id++ {
			fmt.Fprintf(&out, "* %d FETCH (UID %d FLAGS () ENVELOPE (NIL \"x\" NIL NIL NIL NIL NIL NIL NIL NIL))\r\n", id, id)
		}
		return out.String()
	})
	q := request{Op: "list", Folder: "INBOX"}
	for i, n := range []int{30, 30, 5, 30, 30} {
		q.Offset = []uint32{0, 30, 60, 30, 0}[i]
		r, e := m.query(q)
		if e != nil || r.Cached != (i >= 3) || len(r.Messages) != n || r.Messages[0].UID != 65-q.Offset {
			t.Fatal("unexpected page", i, e, r.Cached)
		}
		q.Page = true
		q.Validity = r.Validity
	}
}
