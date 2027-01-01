package main

import (
	"bufio"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDiscoveryGrace(t *testing.T) {
	for _, tc := range []struct{ elapsed, want time.Duration }{
		{0, 200}, {60, 200}, {120, 240}, {280, 560}, {300, 600}, {5000, 600},
	} {
		if got := discoveryGrace(tc.elapsed * time.Millisecond); got != tc.want*time.Millisecond {
			t.Fatalf("measured %d ms, got %s, want %d ms", tc.elapsed, got, tc.want)
		}
	}
}

// Model an IMAP server that processes commands in order and spends a long
// time enumerating folders. The first reader should already have its messages.
func TestStartupBeforeFolderList(t *testing.T) {
	t.Run("standard", func(t *testing.T) { checkStartupOrder(t, false, 0) })
	t.Run("special-use rejected", func(t *testing.T) { checkStartupOrder(t, true, 0) })
	t.Run("medium first message", func(t *testing.T) { checkStartupOrder(t, false, warmLimit) })
}

func checkStartupOrder(t *testing.T, reject bool, extra int) {
	t.Helper()
	raw := "Content-Type: text/plain\r\n\r\nready" + strings.Repeat("a", extra)
	client, server := net.Pipe()
	server.SetDeadline(time.Now().Add(8 * time.Second))
	allow := make(chan struct{})
	release := sync.OnceFunc(func() { close(allow) })
	listed := make(chan []string, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		defer server.Close()
		caps := "IMAP4rev1 MOVE"
		if reject {
			caps += " LIST-EXTENDED SPECIAL-USE"
		}
		fmt.Fprintf(server, "* OK [CAPABILITY %s] ready\r\n", caps)
		reader := bufio.NewReader(server)
		var commands []string
		retried := false
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			var out string
			switch {
			case strings.HasPrefix(cmd, "LOGIN "):
				fmt.Fprintf(server, "%s OK [CAPABILITY %s] ready\r\n", tag, caps)
				continue
			case strings.HasPrefix(cmd, "SELECT "):
				out = "* 65 EXISTS\r\n* FLAGS (\\Seen)\r\n* OK [UIDVALIDITY 42] valid\r\n* OK [UIDNEXT 66] next\r\n"
			case strings.HasPrefix(cmd, "FETCH 56:65 "):
				commands = append(commands, "head")
				out = inboxRows(56, 64) + strings.Replace(inboxRows(65, 65), "300000", fmt.Sprint(len(raw)), 1)
			case strings.HasPrefix(cmd, "FETCH 36:55 "):
				if strings.Contains(cmd, "BODYSTRUCTURE") {
					t.Error("older attachment trees queued ahead of first PEEK")
				}
				commands = append(commands, "tail")
				out = inboxRows(36, 55)
			case strings.HasPrefix(cmd, "UID FETCH 65 ") && strings.Contains(cmd, "BODY.PEEK[]"):
				if extra != 0 && !strings.Contains(cmd, fmt.Sprintf("<0.%d>", hintLimit)) {
					t.Errorf("wrong first message allowance: %s", cmd)
				}
				commands = append(commands, "peek")
				out = fmt.Sprintf("* 65 FETCH (UID 65 FLAGS () RFC822.SIZE %d BODYSTRUCTURE %s BODY[]<0> {%d}\r\n%s)\r\n", len(raw), startupText, len(raw), raw)
			case strings.HasPrefix(cmd, "LIST "):
				if strings.Contains(cmd, "SPECIAL-USE") {
					if !reject || retried {
						t.Error("unexpected extended LIST")
						return
					}
					fmt.Fprintf(server, "%s BAD unsupported\r\n", tag)
					retried = true
					continue
				}
				if retried != reject {
					t.Error("missing extended LIST attempt")
				}
				listed <- slices.Clone(commands)
				<-allow
				out = "* LIST () \"/\" INBOX\r\n* LIST (\\Archive) \"/\" Archive\r\n"
			case strings.HasPrefix(cmd, "UID FETCH 36:64 ") && strings.Contains(cmd, "BODYSTRUCTURE"):
				out = "* 64 FETCH (UID 64 BODYSTRUCTURE " + startupDocument + ")\r\n"
			default:
				t.Errorf("unexpected command: %s", cmd)
				return
			}
			fmt.Fprintf(server, "%s%s OK done\r\n", out, tag)
		}
	}()
	defer func() { release(); client.Close(); <-stopped }()
	m, err := login(client, "local", dummy)
	if err != nil {
		t.Fatal(err)
	}
	first := make(chan response, 1)
	go func() {
		r, err := m.query(request{Op: "list", Quick: true, Folder: "INBOX"})
		if err != nil {
			t.Error(err)
		}
		first <- r
	}()
	defer func() { release(); m.close() }()
	select {
	case order := <-listed:
		if !slices.Equal(order, []string{"head", "tail", "peek"}) {
			release()
			<-first
			t.Fatal("folder enumeration jumped ahead of", order)
		}
	case <-time.After(3 * time.Second):
		release()
		<-first
		t.Fatal("folder list did not start")
	}
	select {
	case r := <-first:
		if len(r.Messages) < 10 || !r.Partial {
			t.Fatal("first list must not await folders")
		}
	case <-time.After(2 * time.Second):
		release()
		<-first
		t.Fatal("held first screen behind folders")
	}
	if m.tail != nil {
		waitSpare(t, m.tail.task.done, "remaining rows")
	}
	waitSpare(t, m.warmSignals[65], "latest PEEK")
	q := request{Folder: "INBOX", Validity: 42}
	if r := m.expand(q); len(r.Messages) != 30 || !r.Partial || !r.Messages[0].Unread {
		t.Fatal("slow LIST hid completed rows", r.Warning, len(r.Messages))
	}
	m.drainWarm()
	if b := m.cache.find(65); b == nil || b.seen || b.claim != nil || string(b.raw) != raw {
		t.Fatal("latest PEEK missing or changed flags")
	}
	q.Background = true
	if r := m.expand(q); r.Warning != "busy" {
		t.Fatal("refresh repeated incomplete rows", r.Warning)
	}
	release()
	m.finish()
	r := m.expand(q)
	if len(r.Messages) != 30 || r.Partial || len(r.Folders) != 2 || !r.Messages[1].Attachment || !r.Messages[0].Unread {
		t.Fatal("missing final metadata")
	}
}
