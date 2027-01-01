//go:build measure

package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Paired with tools/startup_test.py. The real native protocol, loopback
// session and client speak to a synthetic IMAP connection only.
func TestTimingTab(t *testing.T) {
	if os.Getenv("MAIL_TIMING") != "1" {
		t.Skip("run via tools/startup_test.py")
	}
	a := &app{vault: &testVault{c: credential{testAddress, dummy, 1}}, connect: timingConnect}
	native(a, os.Stdin, os.Stdout)
}

func timingConnect(ctx context.Context, _ credential) (inbox, error) {
	const delay = 120 * time.Millisecond
	select {
	case <-time.After(2 * delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	client, srv := net.Pipe()
	srv.SetDeadline(time.Now().Add(25 * time.Second))
	type response struct {
		at   time.Time
		data string
	}
	queue := make(chan response, 32)
	go func() {
		defer srv.Close()
		fmt.Fprint(srv, "* OK [CAPABILITY IMAP4rev1 MOVE] ready\r\n")
		for r := range queue {
			time.Sleep(time.Until(r.at))
			time.Sleep(time.Duration(len(r.data)) * time.Second / (4 << 20))
			if _, err := io.WriteString(srv, r.data); err != nil {
				return
			}
		}
	}()
	go func() {
		defer close(queue)
		reader := bufio.NewReader(srv)
		seen := map[int]string{}
		slow, _ := strconv.Atoi(os.Getenv("MAIL_SLOW_UID"))
		raw := "From: Sender <sender@example.org>\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nMessage " + strings.Repeat("abcde\r\n", 8192)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			deadline := time.Now().Add(delay)
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			var out strings.Builder
			switch {
			case strings.HasPrefix(cmd, "LOGIN "):
				if os.Getenv("MAIL_CAPS") == "inline" {
					queue <- response{deadline, tag + " OK [CAPABILITY IMAP4rev1 MOVE] welcome\r\n"}
					continue
				}
			case cmd == "CAPABILITY":
				fmt.Fprint(&out, "* CAPABILITY IMAP4rev1 MOVE\r\n")
			case strings.HasPrefix(cmd, "LIST "):
				fmt.Fprint(&out, "* LIST () \"/\" INBOX\r\n* LIST (\\Trash) \"/\" Trash\r\n* LIST (\\Archive) \"/\" Archive\r\n")
			case strings.HasPrefix(cmd, "SELECT "), strings.HasPrefix(cmd, "EXAMINE "):
				fmt.Fprint(&out, "* 65 EXISTS\r\n* FLAGS (\\Seen \\Flagged)\r\n* OK [UIDVALIDITY 42] valid\r\n* OK [UIDNEXT 66] next\r\n")
			case strings.HasPrefix(cmd, "FETCH "), strings.HasPrefix(cmd, "UID FETCH "):
				for _, set := range strings.Split(strings.Fields(strings.TrimPrefix(cmd, "UID "))[1], ",") {
					lo, hi, both := strings.Cut(set, ":")
					first, _ := strconv.Atoi(lo)
					last := first
					if both {
						last, _ = strconv.Atoi(hi)
					}
					if first < 1 || last > 65 || last < first {
						return
					}
					for i := first; i <= last; i++ {
						body := raw
						if i == slow {
							// Keep this one larger than the prefetch limit. Only
							// the explicit click should cause a slow download.
							body += strings.Repeat("a", 230<<10)
							if strings.Contains(cmd, "BODY.PEEK[]") {
								deadline = deadline.Add(800 * time.Millisecond)
							}
						}
						fmt.Fprintf(&out, "* %d FETCH (UID %d FLAGS (%s)", i, i, seen[i])
						if strings.Contains(cmd, "RFC822.SIZE") {
							fmt.Fprintf(&out, " RFC822.SIZE %d", len(body))
						}
						if strings.Contains(cmd, "ENVELOPE") {
							fmt.Fprintf(&out, ` ENVELOPE (NIL "Subject %d" (("Sender" NIL "sender" "example.org")) NIL NIL NIL NIL NIL NIL NIL)`, i)
						}
						if strings.Contains(cmd, "BODYSTRUCTURE") {
							fmt.Fprintf(&out, ` BODYSTRUCTURE ("TEXT" "PLAIN" NIL NIL NIL "7BIT" %d 8192 NIL NIL NIL NIL)`, len(body))
						}
						if strings.Contains(cmd, "BODY.PEEK[]") {
							fmt.Fprintf(&out, " BODY[]<0> {%d}\r\n%s", len(body), body)
						}
						fmt.Fprint(&out, ")\r\n")
					}
				}
			case strings.HasPrefix(cmd, "UID STORE "):
				id, _ := strconv.Atoi(strings.Fields(cmd)[2])
				seen[id] = "\\Seen"
			default:
				fmt.Fprintln(os.Stderr, "unexpected", cmd)
				return
			}
			fmt.Fprintf(&out, "%s OK done\r\n", tag)
			queue <- response{deadline, out.String()}
		}
	}()
	return login(client, "local", dummy)
}
