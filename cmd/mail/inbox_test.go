package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func login(conn net.Conn, user, password string) (*mailbox, error) {
	return loginFor(context.Background(), conn, user, password)
}

// Hold the LOGIN reply until the next command is on the wire. A serial
// client would hit the deadline. No actual credentials leave this pipe.
func pipelineServer(t *testing.T, readOnly bool, result string) net.Conn {
	t.Helper()
	client, server := net.Pipe()
	server.SetDeadline(time.Now().Add(8 * time.Second))
	done := make(chan struct{})
	t.Cleanup(func() { client.Close(); <-done })
	go func() {
		defer close(done)
		defer server.Close()
		fmt.Fprint(server, "* OK [CAPABILITY IMAP4rev1] ready\r\n")
		r := bufio.NewReader(server)
		expect := func(prefix string) string {
			line, err := r.ReadString('\n')
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			if err != nil || !strings.HasPrefix(cmd, prefix+" ") || prefix != "LOGIN" && strings.Trim(cmd[len(prefix)+1:], "\"") != "INBOX" {
				t.Errorf("expected %s (%v)", prefix, err)
				return ""
			}
			return tag
		}
		verb := "SELECT"
		if readOnly {
			verb = "EXAMINE"
		}
		auth := expect("LOGIN")
		open := expect(verb)
		if result == "auth" {
			fmt.Fprintf(server, "%s NO [AUTHENTICATIONFAILED] denied\r\n", auth)
			return
		}
		fmt.Fprintf(server, "%s OK [CAPABILITY IMAP4rev1] welcome\r\n", auth)
		switch result {
		case "slow":
			time.Sleep(4 * time.Second)
		case "drop":
			return
		case "BAD", "NO":
			fmt.Fprintf(server, "%s %s wait for LOGIN\r\n", open, result)
			open = expect(verb)
		}
		for _, validity := range []int{42, 43} {
			fmt.Fprintf(server, "* 5 EXISTS\r\n* OK [UIDVALIDITY %d] valid\r\n%s OK done\r\n", validity, open)
			if result != "stale" || validity == 43 {
				break
			}
			open = expect(verb)
		}
		if line, _ := r.ReadString('\n'); line != "" {
			t.Error("unexpected command after selection")
		}
	}()
	return client
}

func TestInboxPipeline(t *testing.T) {
	for _, mode := range []string{"OK", "BAD", "NO", "auth", "stale", "reader", "readerRetry"} {
		t.Run(mode, func(t *testing.T) {
			readOnly := strings.HasPrefix(mode, "reader")
			ctx := context.WithValue(t.Context(), inboxKey{}, false)
			reply := mode
			if readOnly {
				ctx = readerContext(t.Context(), "INBOX")
				if mode == "readerRetry" {
					reply = "BAD"
				}
			}
			m, err := loginFor(ctx, pipelineServer(t, readOnly, reply), "local", dummy)
			if mode == "auth" {
				if m != nil || !errors.Is(err, errAuth) {
					t.Fatal("login rejection was not preserved", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer m.close()
			if m.opening == nil {
				t.Fatal("missing early selection")
			}
			want := uint32(42)
			if mode == "stale" {
				m.opening.at = time.Now().Add(-4 * time.Second)
				want++
			}
			box, err := m.selectMailbox("INBOX", readOnly)
			if err != nil || box.UIDValidity != want || box.NumMessages != 5 || m.opening != nil || !m.selectedName("INBOX") {
				t.Fatal("wrong selection", box, err)
			}
		})
	}
	if readerContext(t.Context(), "Work").Value(inboxKey{}) != nil {
		t.Fatal("speculative selection in another folder")
	}
}

func TestSlowInboxPipeline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.WithValue(t.Context(), inboxKey{}, false)
		m, err := loginFor(ctx, pipelineServer(t, false, "slow"), "local", dummy)
		if err != nil {
			t.Fatal(err)
		}
		defer m.close()
		box, err := m.selectMailbox("INBOX", false)
		if err != nil || box.UIDValidity != 42 {
			t.Fatal("selection repeated while the page was already waiting", err)
		}
	})
}

func TestBookmarkPipelineDisconnect(t *testing.T) {
	c := credential{testAddress, dummy, 1}
	first := pipelineServer(t, false, "drop")
	call := 0
	dial, cancel := earlyDial(c, func(ctx context.Context, _ credential) (inbox, error) {
		call++
		if call == 1 {
			return loginFor(ctx, first, "local", dummy)
		}
		if ctx.Value(inboxKey{}) != nil {
			t.Error("retried the failed pipeline")
		}
		return &mockInbox{}, nil
	})
	defer cancel()
	a := app{vault: &testVault{c}, connect: dial}
	defer a.disconnect()
	r := a.handle(t.Context(), request{Op: "list", Email: c.email, Folder: "INBOX", Reset: true, Quick: true})
	if call != 2 || r.Error != "" || r.Total != 1 {
		t.Fatal("missing sequential retry", call, r.Error)
	}
}
