package main

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// The greeting's capabilities expire at LOGIN. Hold the new CAPABILITY
// until both the visible page and its first PEEK have reached the reader.
func TestFirstScreenBeforeCapabilities(t *testing.T) {
	for _, caps := range []string{"MOVE", "UIDPLUS", "IDLE"} {
		t.Run(caps, func(t *testing.T) {
			client, server := net.Pipe()
			server.SetDeadline(time.Now().Add(4 * time.Second))
			requested, allow, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(allow) })
			const raw = "Content-Type: text/plain\r\n\r\nready"
			go func() {
				defer close(stopped)
				defer server.Close()
				fmt.Fprint(server, "* OK [CAPABILITY IMAP4rev1 MOVE UIDPLUS] ready\r\n")
				rd := bufio.NewReader(server)
				var pending string
				for {
					line, err := rd.ReadString('\n')
					if err != nil {
						return
					}
					tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
					switch {
					case strings.HasPrefix(cmd, "LOGIN "):
						// Omit inline capabilities to force a post-login query.
					case cmd == "CAPABILITY" && pending == "":
						pending = tag
						close(requested)
						continue
					case strings.HasPrefix(cmd, "SELECT "):
						fmt.Fprint(server, "* 1 EXISTS\r\n* FLAGS (\\Seen \\Flagged \\Deleted)\r\n* OK [UIDVALIDITY 42] valid\r\n* OK [UIDNEXT 2] next\r\n")
					case strings.HasPrefix(cmd, "FETCH 1 "):
						fmt.Fprint(server, strings.Replace(inboxRows(1, 1), "300000", fmt.Sprint(len(raw)), 1))
					case strings.HasPrefix(cmd, "UID FETCH 1 ") && strings.Contains(cmd, "BODY.PEEK[]"):
						fmt.Fprintf(server, "* 1 FETCH (UID 1 FLAGS () RFC822.SIZE %d BODYSTRUCTURE %s BODY[]<0> {%d}\r\n%s)\r\n%s OK done\r\n", len(raw), startupText, len(raw), raw, tag)
						select {
						case <-allow:
						case <-time.After(3 * time.Second):
							t.Error("cached page blocked on CAPABILITY")
							return
						}
						fmt.Fprintf(server, "* CAPABILITY IMAP4rev1 %s\r\n%s OK done\r\n", caps, pending)
						continue
					case strings.HasPrefix(cmd, "LIST "):
						fmt.Fprint(server, "* LIST () \"/\" INBOX\r\n* LIST (\\Archive) \"/\" Stored\r\n")
					default:
						t.Errorf("unexpected command %s", cmd)
						return
					}
					fmt.Fprintf(server, "%s OK done\r\n", tag)
				}
			}()
			defer func() { release(); client.Close(); <-stopped }()
			m, err := login(client, "local", dummy)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { release(); m.close() }()
			waitSpare(t, requested, "post-login CAPABILITY")
			first, err := m.query(request{Op: "list", Quick: true})
			if err != nil {
				t.Fatal(err)
			}
			waitSpare(t, m.warmSignals[1], "first PEEK before CAPABILITY")
			q := request{Folder: "INBOX", Validity: 42}
			cached := m.expand(q)
			for _, r := range []response{first, cached} {
				if len(r.Messages) != 1 || !r.Partial || !r.Flags || !r.Star || r.Move || r.Purge {
					t.Fatal("expected rows and flag commands only while capabilities are unknown")
				}
			}
			release()
			m.finish()
			r := m.expand(q)
			if r.Partial || len(r.Folders) != 2 || r.Move != (caps != "IDLE") || r.Purge || !r.Flags || !r.Star {
				t.Fatal("final commands did not match post-login capabilities")
			}
		})
	}
}
