package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise the whole accepted-message path with a fake final SMTP response
// and a local IMAP server. No credentials or messages leave the test.
func TestSentFlags(t *testing.T) {
	for _, tc := range []struct{ name, change, permanent, mode, want string }{
		{"reply", "answered", `\Seen \Answered`, "", `\Answered`},
		{"forward", "forwarded", `\Seen $FORWARDED`, "", "$Forwarded"},
		{"keyword wildcard", "forwarded", `\Seen \*`, "", "$Forwarded"},
		{"no wildcard for system flags", "answered", `\Seen \*`, "", ""},
		{"flags fallback", "answered", "", "", `\Answered`},
		{"unsupported", "forwarded", `\Seen`, "", ""},
		{"rejected store", "answered", `\Answered`, "deny", `\Answered`},
		{"readonly", "answered", `\Answered`, "readonly", ""},
		{"other folder", "answered", `\Answered`, "other", ""},
		{"stale validity", "answered", `\Answered`, "stale", ""},
		{"no uid", "answered", `\Answered`, "missing", ""},
		{"unrelated change", "read", `\Seen \Answered`, "", ""},
		{"new message", "", `\Seen \Answered`, "", ""},
		{"draft", "answered", `\Answered`, "draft", ""},
		{"lost SMTP receipt", "answered", `\Answered`, "uncertain", ""},
		{"rejected SMTP", "forwarded", `$Forwarded`, "rejected", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, server := net.Pipe()
			server.SetDeadline(time.Now().Add(6 * time.Second))
			done := make(chan struct{})
			var accepted, drained atomic.Bool
			var events []string
			go func() {
				defer close(done)
				defer server.Close()
				fmt.Fprint(server, "* OK [CAPABILITY IMAP4rev1] test\r\n")
				rd := bufio.NewReader(server)
				for {
					line, err := rd.ReadString('\n')
					if err != nil {
						return
					}
					tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
					status := "OK done"
					switch {
					case strings.HasPrefix(cmd, "LOGIN "):
						status = "OK [CAPABILITY IMAP4rev1] logged in"
					case strings.HasPrefix(cmd, "SELECT "):
						events = append(events, "select")
						fmt.Fprint(server, "* 1 EXISTS\r\n* FLAGS (\\Seen \\Answered $Forwarded \\Flagged)\r\n* OK [UIDVALIDITY 42] valid\r\n")
						if tc.permanent != "" {
							fmt.Fprintf(server, "* OK [PERMANENTFLAGS (%s)] flags\r\n", tc.permanent)
						}
						if tc.mode == "readonly" {
							status = "OK [READ-ONLY] selected"
						}
					case strings.HasPrefix(cmd, "UID STORE "):
						if !accepted.Load() || !drained.Load() {
							t.Error("STORE before SMTP acceptance or pending FETCH completion")
						}
						events = append(events, cmd)
						if tc.mode == "deny" {
							status = "NO flag refused"
						}
					case strings.HasPrefix(cmd, "EXAMINE ") && strings.Contains(cmd, "Sent"):
						events = append(events, "sent")
						fmt.Fprint(server, "* 0 EXISTS\r\n* OK [UIDVALIDITY 88] valid\r\n")
					case strings.HasPrefix(cmd, "UID SEARCH "):
						events = append(events, "search")
						fmt.Fprint(server, "* SEARCH\r\n")
					case strings.HasPrefix(cmd, "APPEND "):
						if tc.mode == "draft" {
							if !strings.Contains(cmd, "Drafts") || !strings.Contains(cmd, `\Draft`) {
								t.Error("wrong draft destination", cmd)
							}
						} else if !accepted.Load() || !strings.Contains(cmd, "Sent") {
							t.Error("unexpected sent copy", cmd)
						}
						events = append(events, "append")
						n, err := strconv.Atoi(strings.TrimSuffix(cmd[strings.LastIndex(cmd, "{")+1:], "}"))
						if err != nil || n <= 0 || n > 8192 {
							t.Error("bad literal", cmd)
							return
						}
						fmt.Fprint(server, "+ continue\r\n")
						if _, err := io.CopyN(io.Discard, rd, int64(n+2)); err != nil {
							t.Error(err)
							return
						}
					default:
						t.Error("unexpected IMAP command", cmd)
						return
					}
					fmt.Fprintf(server, "%s %s\r\n", tag, status)
				}
			}()
			defer func() { client.Close(); <-done }()
			m, err := login(client, "local", dummy)
			if err != nil {
				t.Fatal(err)
			}
			defer m.close()
			if _, err := m.selectFolder("INBOX", true); err != nil {
				t.Fatal(err)
			}
			m.folders = []folder{{"Sent", "sent"}, {"Drafts", "drafts"}}
			// Finish an already-collected background command before writing any flag.
			pending := make(chan struct{})
			close(pending)
			m.pending = &imapTask{done: pending}
			m.afterTask = func() { drained.Store(true) }
			c := credential{testAddress, dummy, 1}
			a := &app{box: m, account: c.email, version: c.version, connect: func(context.Context, credential) (inbox, error) { t.Error("extra login"); return nil, errAuth }}
			q := request{Op: "send", Folder: "INBOX", UID: 77, Validity: 42, Change: tc.change, Email: testAddress, SendID: "once", Compose: &outgoing{To: "recipient@example.org", Body: "body"}}
			switch tc.mode {
			case "other":
				q.Folder = "Archive"
			case "stale":
				q.Validity++
			case "missing":
				q.UID = 0
			case "draft":
				q.Op = "draft"
			}
			var smtpCalls int
			smtp := func(context.Context, credential, letter) string {
				smtpCalls++
				if tc.mode == "uncertain" || tc.mode == "rejected" {
					return tc.mode
				}
				accepted.Store(true)
				return ""
			}
			if q.Op == "send" && !a.reserveSend(q.SendID) {
				t.Fatal("could not reserve send")
			}
			a.Lock()
			r := a.submitWith(t.Context(), c, q, smtp)
			a.Unlock()
			m.close()
			<-done
			want := []string{"select"}
			if tc.want != "" {
				want = append(want, "UID STORE 77 +FLAGS.SILENT ("+tc.want+")")
			}
			wantErr := ""
			switch tc.mode {
			case "draft":
				want = append(want, "append")
			case "uncertain", "rejected":
				wantErr = tc.mode
			default:
				want = append(want, "sent", "search", "append")
			}
			if r.Error != wantErr || r.Warning != "" || !slices.Equal(events, want) {
				t.Fatalf("error=%q warning=%q commands=%v want=%v", r.Error, r.Warning, events, want)
			}
			if q.Op == "draft" && smtpCalls != 0 || q.Op == "send" && (smtpCalls != 1 || a.reserveSend(q.SendID)) {
				t.Fatal("SMTP retried or send reservation lost", smtpCalls)
			}
		})
	}
}
