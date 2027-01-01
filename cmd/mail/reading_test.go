package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Hold back the STORE completion to verify that the body is delivered
// while the server is still processing Seen. No sleeps or real accounts.
func TestWarmOpenAndReceipt(t *testing.T) {
	client, srv := net.Pipe()
	srv.SetDeadline(time.Now().Add(6 * time.Second))
	done := make(chan struct{})
	allow := make(chan bool, 2)
	var selected, fetched, marked atomic.Int32
	raw := "Content-Type: text/html\r\n\r\n<p>hello</p><img src=https://images.example.org/logo>"
	go func() {
		defer close(done)
		defer srv.Close()
		fmt.Fprint(srv, "* OK [CAPABILITY IMAP4rev1] hello\r\n")
		rd := bufio.NewReader(srv)
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			switch {
			case strings.HasPrefix(cmd, "LOGIN "):
				fmt.Fprintf(srv, "%s OK [CAPABILITY IMAP4rev1] logged in\r\n", tag)
				continue
			case strings.HasPrefix(cmd, "LIST "):
				fmt.Fprint(srv, "* LIST () \"/\" \"INBOX\"\r\n")
			case strings.HasPrefix(cmd, "SELECT "):
				selected.Add(1)
				fmt.Fprint(srv, "* 2 EXISTS\r\n* FLAGS (\\Seen \\Flagged)\r\n* OK [UIDVALIDITY 9] valid\r\n")
			case strings.HasPrefix(cmd, "FETCH 1:2 ") && strings.Contains(cmd, "RFC822.SIZE"):
				for i, size := range []int{8 << 20, len(raw)} {
					fmt.Fprintf(srv, "* %d FETCH (UID %d FLAGS () RFC822.SIZE %d ENVELOPE (NIL \"hello\" NIL NIL NIL NIL NIL NIL NIL NIL))\r\n", i+1, i+1, size)
				}
			case strings.HasPrefix(cmd, "UID FETCH 2 ") && strings.Contains(cmd, "BODY.PEEK[]<0.131072>"):
				fetched.Add(1)
				fmt.Fprintf(srv, "* 2 FETCH (UID 2 RFC822.SIZE %d FLAGS () BODY[]<0> {%d}\r\n%s)\r\n", len(raw), len(raw), raw)
			case strings.HasPrefix(cmd, "UID STORE 2 +FLAGS.SILENT (\\Seen)"):
				marked.Add(1)
				select {
				case ok := <-allow:
					if !ok {
						fmt.Fprintf(srv, "%s NO read-only\r\n", tag)
						continue
					}
				case <-time.After(3 * time.Second):
					t.Error("read waited for STORE instead of returning the body")
					return
				}
			case strings.HasPrefix(cmd, "UID STORE 2 -FLAGS.SILENT (\\Seen)"):
			default:
				t.Errorf("unexpected or duplicate operation %s", cmd)
				return
			}
			fmt.Fprintf(srv, "%s OK done\r\n", tag)
		}
	}()
	defer func() { close(allow); client.Close(); <-done }()
	m, err := login(client, "local", dummy)
	if err != nil {
		t.Fatal(err)
	}
	c := credential{testAddress, dummy, 1}
	a := app{vault: &testVault{c: c}, account: testAddress, version: 1, box: m}
	defer a.disconnect()
	call := func(q request) response {
		t.Helper()
		q.Email = testAddress
		data, _ := json.Marshal(q)
		var r response
		if err := json.Unmarshal(a.dispatch(context.Background(), data), &r); err != nil || r.Error != "" {
			t.Fatal(err, r.Error)
		}
		return r
	}
	list := call(request{Op: "list"})
	m.finish()
	if len(list.Messages) != 2 || !list.Messages[0].Unread || fetched.Load() != 1 || marked.Load() != 0 || a.images != nil {
		t.Fatal("prefetch must not download large mail, fetch external resources, or change flags")
	}
	read := request{Op: "read", UID: 2, Validity: 9}
	first := call(read)
	if first.Body != "hello" || first.View == nil || len(first.View.Remote) != 1 || first.Receipt == 0 || first.Seen {
		t.Fatal(first)
	}
	allow <- true
	if !call(request{Op: "receipt", Receipt: first.Receipt}).Seen {
		t.Fatal("missing confirmation")
	}
	next := call(read)
	if next.View == nil || first.View.Ticket == next.View.Ticket || !next.Seen || next.Receipt != 0 {
		t.Fatal("stale image handles or repeated STORE")
	}
	call(request{Op: "change", Change: "unread", UID: 2, Validity: 9})
	again := call(read)
	allow <- false
	status := call(request{Op: "receipt", Receipt: again.Receipt})
	if status.Seen || status.Warning != "unseen" {
		t.Fatal("failed confirmation ignored")
	}
	if marked.Load() != 2 || selected.Load() != 1 || fetched.Load() != 1 {
		t.Fatal("extra mailbox round trips")
	}
}

func TestRecentlyOpenedSurvivesNeighborPreviews(t *testing.T) {
	var c readingCache
	for uid := uint32(1); uid <= 70; uid++ {
		c.remember(cachedLetter{uid: uid, raw: []byte("memo")})
		if uid <= 7 {
			c.opened(uid)
		}
		if uid == 6 {
			c.opened(1)
		}
	}
	if len(c.entries) != 30 || c.find(1) == nil || c.find(2) != nil || c.find(3) == nil || c.find(70) == nil {
		t.Fatal("recent opens were displaced or exceeded the page limit")
	}
	c.find(1).until = time.Now().Add(-time.Second)
	c.opened(1)
	c.remember(cachedLetter{uid: 71, raw: []byte("new")})
	if c.find(1) != nil {
		t.Fatal("recent open revived an expired body")
	}
	seen := make(map[uint32]bool)
	for _, entry := range c.entries {
		if seen[entry.uid] {
			t.Fatal("duplicate body", entry.uid)
		}
		seen[entry.uid] = true
	}
	for uid := uint32(80); uid <= 90; uid++ {
		c.remember(cachedLetter{uid: uid, raw: make([]byte, maxBody)})
		c.opened(uid)
	}
	budget := 0
	for _, entry := range c.entries {
		budget += len(entry.raw)
	}
	if budget > bodyBudget || c.find(90) == nil || c.find(89) == nil {
		t.Fatal("body budget or recency lost")
	}
}

func TestReadingCacheLimits(t *testing.T) {
	var c readingCache
	c.remember(cachedLetter{uid: 1, raw: make([]byte, maxBody+1)})
	if c.find(1) != nil {
		t.Fatal("cached oversized message")
	}
	data := make([]byte, maxBody)
	for i := uint32(1); i <= 8; i++ {
		c.remember(cachedLetter{uid: i, raw: data})
	}
	if len(c.entries) != bodyBudget/maxBody || c.find(1) != nil || c.find(8) == nil {
		t.Fatal("cache budget exceeded")
	}
	c.find(8).until = time.Now().Add(-time.Second)
	if c.find(8) != nil {
		t.Fatal("expired body reused")
	}
}

// The second result and final FETCH confirmation are withheld until
// the first open returns. A cache hit must not need either response.
func TestOpenBeforePrefetchCompletes(t *testing.T) {
	c, s := net.Pipe()
	s.SetDeadline(time.Now().Add(5 * time.Second))
	release := make(chan struct{})
	done := make(chan struct{})
	raw := "Content-Type: text/plain\r\n\r\nfirst"
	go func() {
		defer close(done)
		defer s.Close()
		fmt.Fprint(s, "* OK [CAPABILITY IMAP4rev1] hello\r\n")
		rd := bufio.NewReader(s)
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			switch {
			case strings.HasPrefix(cmd, "LOGIN "):
				fmt.Fprintf(s, "%s OK [CAPABILITY IMAP4rev1] logged in\r\n", tag)
				continue
			case strings.HasPrefix(cmd, "SELECT "):
				fmt.Fprint(s, "* 2 EXISTS\r\n* FLAGS (\\Seen)\r\n* OK [UIDVALIDITY 12] valid\r\n")
			case strings.HasPrefix(cmd, "UID FETCH 1:2 "):
				fmt.Fprintf(s, "* 1 FETCH (UID 1 RFC822.SIZE %d FLAGS () BODY[]<0> {%d}\r\n%s)\r\n", len(raw), len(raw), raw)
				select {
				case <-release:
				case <-time.After(2 * time.Second):
					t.Error("click waited for unrelated mail")
					return
				}
				fmt.Fprintf(s, "* 2 FETCH (UID 2 RFC822.SIZE %d FLAGS () BODY[]<0> {%d}\r\n%s)\r\n", len(raw), len(raw), raw)
			case strings.HasPrefix(cmd, "UID STORE 1 +FLAGS.SILENT (\\Seen)"):
			default:
				t.Error("unexpected operation", cmd)
				return
			}
			fmt.Fprintf(s, "%s OK done\r\n", tag)
		}
	}()
	defer func() { c.Close(); <-done }()
	m, err := login(c, "local", dummy)
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	if _, err := m.selectFolder("INBOX", true); err != nil {
		t.Fatal(err)
	}
	m.warm([]summary{{UID: 1, size: int64(len(raw))}, {UID: 2, size: int64(len(raw))}})
	r, err := m.query(request{Op: "read", UID: 1, Validity: 12})
	close(release)
	if err != nil || r.Body != "first" || r.syncSeen == nil {
		t.Fatal("not opened", err, r.Error)
	}
	m.finish()
	if r.syncSeen.err != nil || !m.cache.find(1).seen || m.cache.find(2).seen {
		t.Fatal("incorrect Seen flags")
	}
}
