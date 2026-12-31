package main

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHintAndLightRefresh(t *testing.T) {
	conn, srv := net.Pipe()
	srv.SetDeadline(time.Now().Add(6 * time.Second))
	raw := "Content-Type: text/html; charset=utf-8\r\n\r\n<img src=https://example.org/image.png><p>hi</p>" + strings.Repeat(" ", 145<<10)
	var fetched, listed, stamps atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer srv.Close()
		fmt.Fprint(srv, "* OK [CAPABILITY IMAP4rev1] fixture\r\n")
		r := bufio.NewReader(srv)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			switch {
			case strings.HasPrefix(cmd, "LOGIN "):
				fmt.Fprintf(srv, "%s OK [CAPABILITY IMAP4rev1] welcome\r\n", tag)
				continue
			case strings.HasPrefix(cmd, "LIST "):
				listed.Add(1)
				fmt.Fprint(srv, "* LIST () \"/\" \"INBOX\"\r\n")
			case strings.HasPrefix(cmd, "SELECT "):
				fmt.Fprint(srv, "* 1 EXISTS\r\n* FLAGS (\\Seen)\r\n* OK [UIDVALIDITY 8] valid\r\n* OK [UIDNEXT 88] next\r\n")
			case strings.HasPrefix(cmd, "FETCH 1 ") || strings.HasPrefix(cmd, "FETCH 1:1 "):
				if stamps.Add(1) == 1 {
					if !strings.Contains(cmd, "BODYSTRUCTURE") {
						t.Error("no attachment metadata")
					}
					if !strings.Contains(cmd, "ENVELOPE") {
						t.Error("no initial envelope")
					}
					fmt.Fprintf(srv, "* 1 FETCH (UID 87 FLAGS () RFC822.SIZE %d ENVELOPE (NIL \"hello\" NIL NIL NIL NIL NIL NIL NIL NIL) BODYSTRUCTURE ((\"TEXT\" \"PLAIN\" NIL NIL NIL \"7BIT\" 5 1 NIL NIL NIL NIL)(\"APPLICATION\" \"PDF\" NIL NIL NIL \"BASE64\" 270000 NIL (\"ATTACHMENT\" NIL) NIL NIL) \"MIXED\" NIL NIL NIL NIL))\r\n", len(raw))
				} else {
					if strings.Contains(cmd, "ENVELOPE") || strings.Contains(cmd, "BODYSTRUCTURE") || !strings.Contains(cmd, "FLAGS") {
						t.Error("not a lightweight refresh")
					}
					fmt.Fprint(srv, "* 1 FETCH (UID 87 FLAGS (\\Seen \\Flagged))\r\n")
				}
			case strings.HasPrefix(cmd, "UID FETCH 87 ") && strings.Contains(cmd, "BODY.PEEK[]<0.262144>"):
				fetched.Add(1)
				fmt.Fprintf(srv, "* 1 FETCH (UID 87 FLAGS () RFC822.SIZE %d BODY[]<0> {%d}\r\n%s)\r\n", len(raw), len(raw), raw)
			default:
				t.Errorf("unexpected command %s", cmd)
				return
			}
			fmt.Fprintf(srv, "%s OK done\r\n", tag)
		}
	}()
	defer func() { conn.Close(); <-done }()
	m, err := login(conn, "test", dummy)
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	r, err := m.query(request{Op: "list"})
	if err != nil || len(r.Messages) != 1 || !r.Messages[0].Unread {
		t.Fatal(err, r)
	}
	hint := request{Op: "hint", Folder: "INBOX", UID: 87, Validity: 8}
	for _, q := range []request{{Folder: "INBOX", UID: 87, Validity: 9}, {Folder: "Trash", UID: 87, Validity: 8}, {Folder: "INBOX", UID: 88, Validity: 8}} {
		m.hint(q)
	}
	if m.pending != nil {
		t.Fatal("unexpected speculative request")
	}
	m.hint(hint)
	m.finish()
	m.hint(hint)
	if fetched.Load() != 1 || m.cache.find(87) == nil || m.cache.find(87).seen {
		t.Fatal("hover must be read-only and deduplicated")
	}
	list, err := m.query(request{Op: "list", Background: true})
	if err != nil || len(list.Messages) != 1 || !list.Messages[0].Attachment || !list.Messages[0].Starred || list.Messages[0].Unread || list.Messages[0].Subject != "hello" || listed.Load() != 1 {
		t.Fatal("metadata merge failed", err, list)
	}
	// A slow Seen acknowledgement for another UID must not delay a cache hit.
	release := make(chan struct{})
	m.acknowledgements = []*imapTask{{done: release}}
	timer := time.AfterFunc(time.Second, func() { t.Error("waited for unrelated Seen"); close(release) })
	read, err := m.query(request{Op: "read", UID: 87, Validity: 8})
	if timer.Stop() {
		close(release)
	}
	if err != nil || !read.Seen || read.Body != "hi" || len(read.View.Remote) != 1 {
		t.Fatal(err, read)
	}
}

func TestPreparedViewIsolation(t *testing.T) {
	var c readingCache
	c.remember(cachedLetter{uid: 7, raw: []byte("Content-Type: text/html\r\n\r\n<img src=https://cdn.example.org/banner>")})
	b := c.find(7)
	v := b.prepare().View
	cache := new(imageCache)
	cache.put(v.remote[0], picture{Type: "image/png", Data: []byte("png")}, time.Now().Add(time.Minute))
	v.includeRecent(cache)
	if len(v.Images) != 1 || len(v.remote) != 0 || len(v.Remote) != 0 || !strings.Contains(v.HTML, v.Images[0].Key) {
		t.Fatal("expected an inline cache hit")
	}
	other := b.prepare().View
	if v.Ticket == other.Ticket || len(other.Images) != 0 || len(other.Remote) != 1 || other.remote[0].key != other.Remote[0] {
		t.Fatal("cache leaked between views")
	}
}
