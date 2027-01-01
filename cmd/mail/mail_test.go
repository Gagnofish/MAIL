package main

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func extract(b []byte) (string, bool) { r := parseMail(b, false, request{}); return r.Body, r.Clipped }
func TestMailRendering(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"Subject: test\r\n\r\nplain", "plain"},
		{"Content-Type: text/plain; charset=gbk\r\nContent-Transfer-Encoding: base64\r\n\r\nxOO6ww==", "你好"},
		{"Content-Type: text/html; charset=utf-8\r\n\r\n<title>skip</title><script>bad()</script><div>hello &amp; 你好<br>二</div><img src=\"https://example.org/track\"><style>bad</style>", "hello & 你好\n二"},
		{"Content-Type: multipart/mixed; boundary=abc\r\n\r\n--abc\r\nContent-Disposition: attachment\r\nContent-Type: text/plain\r\n\r\nhidden\r\n--abc\r\nContent-Type: text/plain\r\n\r\nvisible\r\n--abc--\r\n", "visible"},
	} {
		if got, clip := extract([]byte(tc.raw)); got != tc.want || clip {
			t.Errorf("got %q want %q", got, tc.want)
		}
	}
	got, clip := extract([]byte("\r\n" + strings.Repeat("一", textLimit)))
	if !clip || !utf8.ValidString(got) || len(got) > textLimit+3 {
		t.Fatal("bad size limit")
	}
}
func TestReadLongMultilingualMessage(t *testing.T) {
	for _, text := range []string{
		strings.Repeat("mail ", 35000) + "end",
		strings.Repeat("邮件正文", 22000) + "结尾",
		strings.Repeat("📬", textLimit/4),
	} {
		got, clipped := extract([]byte("Content-Type: text/plain; charset=utf-8\r\n\r\n" + text))
		if clipped || got != text {
			t.Fatalf("lost text in %d-byte message", len(text))
		}
	}
}

func TestIMAPReadAndSync(t *testing.T) {
	var marked atomic.Int32
	client, srv := net.Pipe()
	srv.SetDeadline(time.Now().Add(6 * time.Second))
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
				fmt.Fprintf(srv, "%s OK [CAPABILITY IMAP4rev1] logged in\r\n", tag)
				continue
			case strings.HasPrefix(cmd, "LIST "):
				fmt.Fprint(srv, "* LIST () \"/\" \"INBOX\"\r\n")
			case strings.HasPrefix(cmd, "UID STORE 77 +FLAGS.SILENT (\\Seen)"):
				marked.Add(1)
			case strings.HasPrefix(cmd, "EXAMINE "), strings.HasPrefix(cmd, "SELECT "):
				fmt.Fprint(srv, "* 31 EXISTS\r\n* FLAGS (\\Seen \\Flagged)\r\n* OK [UIDVALIDITY 123] valid\r\n")
			case strings.HasPrefix(cmd, "UID SEARCH "):
				if !strings.Contains(cmd, "UNSEEN") || strings.Count(cmd, "OR ") != 3 ||
					!strings.Contains(cmd, "TO ") || !strings.Contains(cmd, "CC ") ||
					!strings.Contains(cmd, "FROM ") || !strings.Contains(cmd, "SUBJECT ") {
					t.Errorf("bad search %q", cmd)
				}
				fmt.Fprint(srv, "* SEARCH 77\r\n")
			case strings.HasPrefix(cmd, "UID FETCH 77 ") && strings.Contains(cmd, fmt.Sprintf("BODY.PEEK[]<0.%d>", rawLimit)):
				raw := "Content-Type: text/plain\r\n\r\nlocal mail"
				fmt.Fprintf(srv, "* 31 FETCH (UID 77 RFC822.SIZE %d BODY[]<0> {%d}\r\n%s)\r\n", len(raw), len(raw), raw)
			case strings.HasPrefix(cmd, "FETCH 2:31 ") || strings.HasPrefix(cmd, "UID FETCH 77 "):
				fmt.Fprint(srv, "* 31 FETCH (UID 77 FLAGS (\\Flagged) INTERNALDATE \"01-Jan-2025 12:00:00 +0000\" ENVELOPE (NIL \"hello\" ((\"test\" NIL \"a\" \"example.org\")) NIL NIL NIL NIL NIL NIL NIL))\r\n")
			default:
				t.Errorf("unexpected command: %q", cmd)
				return
			}
			fmt.Fprintf(srv, "%s OK done\r\n", tag)
		}
	}()
	defer func() { client.Close(); <-done }()
	m, err := login(client, "local", dummy)
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	for _, q := range []request{{Op: "list"}, {Op: "list", Filter: "unread", Search: "hello"}} {
		r, err := m.query(q)
		if err != nil || len(r.Messages) != 1 || r.Validity != 123 {
			t.Fatal(r, err)
		}
		first := r.Messages[0]
		if first.From != "a@example.org" || !first.Starred || !first.Unread || first.UID != 77 {
			t.Error(first)
		}
	}
	if _, err := m.query(request{Op: "read", UID: 77, Validity: 222}); !errors.Is(err, errMissing) {
		t.Fatal("stale UID accepted")
	}
	_, err = m.query(request{Op: "download", UID: 77, Validity: 123, Part: 4})
	if err != nil || marked.Load() != 0 {
		t.Fatal("listing or downloading marked a message")
	}
	r, err := m.query(request{Op: "read", UID: 77, Validity: 123})
	m.finish()
	if err != nil || r.Body != "local mail" || r.Clipped || r.syncSeen == nil || r.syncSeen.err != nil || marked.Load() != 1 {
		t.Error(r, err)
	}
}

func TestMailboxOperations(t *testing.T) {
	client, srv := net.Pipe()
	srv.SetDeadline(time.Now().Add(8 * time.Second))
	done := make(chan struct{})
	var events []string
	go func() {
		defer close(done)
		defer srv.Close()
		fmt.Fprint(srv, "* OK [CAPABILITY IMAP4rev1 MOVE] ready\r\n")
		r := bufio.NewReader(srv)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			switch {
			case strings.HasPrefix(cmd, "LOGIN "):
				fmt.Fprintf(srv, "%s OK [CAPABILITY IMAP4rev1 MOVE] logged in\r\n", tag)
				continue
			case strings.HasPrefix(cmd, "LIST "):
				fmt.Fprint(srv, "* LIST () \"/\" \"INBOX\"\r\n* LIST (\\Sent) \"/\" \"Out\"\r\n* LIST (\\Drafts) \"/\" \"MyDrafts\"\r\n* LIST (\\Archive) \"/\" \"Archive\"\r\n* LIST (\\Noselect) \"/\" \"Skip\"\r\n")
			case strings.HasPrefix(cmd, "SELECT "), strings.HasPrefix(cmd, "EXAMINE "):
				fmt.Fprint(srv, "* 1 EXISTS\r\n* FLAGS (\\Seen \\Flagged)\r\n* OK [UIDVALIDITY 123] valid\r\n")
			case strings.HasPrefix(cmd, "UID STORE 77 +FLAGS.SILENT (\\Flagged)"):
				events = append(events, "flag")
			case strings.HasPrefix(cmd, "UID MOVE 77 ") && strings.Contains(cmd, "Archive"):
				events = append(events, "move")
			case strings.HasPrefix(cmd, "UID SEARCH "):
				fmt.Fprint(srv, "* SEARCH\r\n")
			case strings.HasPrefix(cmd, "APPEND "):
				switch {
				case strings.Contains(cmd, "MyDrafts") && strings.Contains(cmd, "\\Draft"):
					events = append(events, "draft")
				case strings.Contains(cmd, "Out"):
					events = append(events, "sent")
				default:
					t.Error(cmd)
					return
				}
				fmt.Fprint(srv, "+ continue\r\n")
				raw, err := r.ReadString('\n')
				if err != nil || raw != "test\r\n" {
					t.Error("bad append", err)
					return
				}
			default:
				t.Errorf("unexpected IMAP command: %q", cmd)
				return
			}
			fmt.Fprintf(srv, "%s OK done\r\n", tag)
		}
	}()
	defer func() { client.Close(); <-done }()
	m, err := login(client, "local", dummy)
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	m.discover()
	if len(m.folders) != 4 || m.find("sent") != "Out" {
		t.Fatal(m.folders)
	}
	for _, action := range []string{"star", "move"} {
		r, err := m.query(request{Op: "change", UID: 77, Validity: 123, Change: action, Destination: "Archive"})
		if err != nil || r.Error != "" {
			t.Fatal(r, err)
		}
	}
	for _, draft := range []bool{true, false} {
		if !m.saveCopy(letter{raw: []byte("test"), id: "a@example.org"}, draft) {
			t.Fatal("copy not saved")
		}
	}
	m.close()
	<-done
	if strings.Join(events, " ") != "flag move draft sent" {
		t.Fatal(events)
	}
}
