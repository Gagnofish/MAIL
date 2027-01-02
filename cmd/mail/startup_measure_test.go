//go:build measure

package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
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
	if size, _ := strconv.Atoi(os.Getenv("MAIL_DOWNLOAD_KIB")); size >= 256 && size <= 14*1024 {
		payload := make([]byte, size<<10)
		for i := range payload {
			payload[i] = byte(i)
		}
		b64 := base64.StdEncoding.EncodeToString(payload)
		var wire strings.Builder
		for len(b64) > 76 {
			wire.WriteString(b64[:76])
			wire.WriteString("\r\n")
			b64 = b64[76:]
		}
		wire.WriteString(b64)
		measureFile = wire.String()
	}
	a := &app{vault: &testVault{c: credential{testAddress, dummy, 1}}, connect: timingConnect}
	if os.Getenv("MAIL_PRIMARY_ONLY") == "1" {
		// Model a provider that has previously refused an extra reader.
		a.account, a.version = testAddress, 1
		a.reads.retry = time.Now().Add(time.Hour)
	}
	native(a, os.Stdin, os.Stdout)
}

// Only the explicit download benchmark can supply file bytes. The ordinary
// startup benchmark still fails on any attempt to retrieve the attachment.
var measureFile string

var measureRange = regexp.MustCompile("BODY\\.PEEK\\[2\\]<([0-9]+)\\.([0-9]+)>")

func measureAttachment(cmd string, out *strings.Builder, mime string) bool {
	matches := measureRange.FindAllStringSubmatch(cmd, -1)
	if len(measureFile) == 0 || len(matches) == 0 {
		return false
	}
	if strings.Contains(cmd, "BODY.PEEK[2.MIME]") {
		fmt.Fprintf(out, " BODY[2.MIME]<0> {%d}\r\n%s", len(mime), mime)
	}
	for _, match := range matches {
		start, _ := strconv.Atoi(match[1])
		count, _ := strconv.Atoi(match[2])
		if start < 0 || count <= 0 || start > len(measureFile)-count {
			return false
		}
		fmt.Fprintf(out, " BODY[2]<%d> {%d}\r\n%s", start, count, measureFile[start:start+count])
		if split, _ := strconv.Atoi(os.Getenv("MAIL_BREAK_WIRE")); start == 0 && split > 0 && split < count {
			count = split
		}
		fmt.Fprintln(os.Stderr, "attachment", start, count)
	}
	return true
}

func timingConnect(ctx context.Context, _ credential) (inbox, error) {
	delay := 120 * time.Millisecond
	rate := time.Duration(4 << 20)
	if os.Getenv("MAIL_HIGH_LATENCY") == "1" {
		delay, rate = 280*time.Millisecond, 1<<20
	}
	complex := os.Getenv("MAIL_MIME") == "1"
	attachment := os.Getenv("MAIL_FILE") == "1" || measureFile != ""
	fileSize, encoding := 8<<20, "BINARY"
	fileMIME := "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=example.pdf\r\n"
	if measureFile != "" {
		fileSize, encoding = len(measureFile), "BASE64"
		fileMIME += "Content-Transfer-Encoding: base64\r\n"
		if ms, err := strconv.Atoi(os.Getenv("MAIL_RTT_MS")); err == nil && ms >= 0 {
			delay = time.Duration(ms) * time.Millisecond
		}
		if speed, err := strconv.Atoi(os.Getenv("MAIL_RATE_MIB")); err == nil && speed > 0 {
			rate = time.Duration(speed << 20)
		}
	}
	fileMIME += "\r\n"
	var medium string
	if os.Getenv("MAIL_MEDIUM") == "1" {
		// The wire message exceeds the usual warm limit. Its decoded text
		// still fits in the plain-text reader without truncation.
		medium = "From: Sender <sender@example.org>\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
			base64.StdEncoding.EncodeToString([]byte("Message "+strings.Repeat("z", 128<<10)))
	}
	if complex {
		rate = 768 << 10
	}
	select {
	case <-time.After(2 * delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	client, srv := net.Pipe()
	srv.SetDeadline(time.Now().Add(20 * time.Minute))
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
			throughput := rate
			disconnect := false
			if measureFile != "" && strings.Contains(r.data, " BODY[2]<") {
				if kb, _ := strconv.Atoi(os.Getenv("MAIL_ATTACHMENT_KIB_S")); kb > 0 {
					throughput = time.Duration(kb << 10)
				}
				if split, _ := strconv.Atoi(os.Getenv("MAIL_BREAK_WIRE")); split > 0 &&
					strings.Contains(r.data, " BODY[2]<0>") && split < len(measureFile) {
					if start := strings.Index(r.data, "}\r\n"+measureFile[:76]); start >= 0 && start+3+split < len(r.data) {
						r.data = r.data[:start+3+split]
						disconnect = true
					}
				}
			}
			start := time.Now()
			for i := 0; i < len(r.data); {
				end := len(r.data)
				if measureFile != "" {
					end = min(end, i+(32<<10))
				}
				time.Sleep(time.Until(start.Add(time.Duration(end) * time.Second / throughput)))
				if _, err := io.WriteString(srv, r.data[i:end]); err != nil {
					return
				}
				i = end
			}
			if disconnect {
				return
			}
		}
	}()
	go func() {
		defer close(queue)
		reader := bufio.NewReader(srv)
		seen := map[int]string{}
		slow, _ := strconv.Atoi(os.Getenv("MAIL_SLOW_UID"))
		// A stress case for a bandwidth-limited inbox. The older rows
		// have detailed MIME trees. No attachment bodies are transferred.
		var tree strings.Builder
		if complex {
			tree.WriteString(`(("TEXT" "PLAIN" NIL NIL NIL "7BIT" 100 2 NIL NIL NIL NIL)`)
			for i := range 24 {
				name := fmt.Sprintf("%s-%02d.pdf", strings.Repeat("example-", 18), i)
				fmt.Fprintf(&tree, `("APPLICATION" "PDF" ("NAME" %q) NIL NIL "BASE64" 524288 NIL ("ATTACHMENT" ("FILENAME" %q)) NIL NIL)`, name, name)
			}
			tree.WriteString(` "MIXED" NIL NIL NIL NIL)`)
		}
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
			case cmd == "NOOP":
				// Same 120 ms round trip, no change to EXISTS.
			case strings.HasPrefix(cmd, "LIST "):
				if os.Getenv("MAIL_SLOW_LIST") == "1" {
					deadline = deadline.Add(350 * time.Millisecond)
				}
				fmt.Fprint(&out, "* LIST () \"/\" INBOX\r\n* LIST (\\Trash) \"/\" Trash\r\n* LIST (\\Archive) \"/\" Archive\r\n")
			case strings.HasPrefix(cmd, "UID SEARCH "):
				fmt.Fprint(&out, "* SEARCH 62 63 64 65\r\n")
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
						large := attachment && i == 65
						if medium != "" && i == 65 {
							body = medium
						}
						if i == slow {
							// Keep this one larger than the prefetch limit. Only
							// the explicit click should cause a slow download.
							body += strings.Repeat("a", 230<<10)
							if strings.Contains(cmd, "BODY.PEEK[]") {
								deadline = deadline.Add(800 * time.Millisecond)
							}
						}
						fmt.Fprintf(&out, "* %d FETCH (UID %d FLAGS (%s)", i, i, seen[i])
						files := complex && i >= 36 && i <= 55 && i != 47
						if strings.Contains(cmd, "RFC822.SIZE") {
							size := len(body)
							if large {
								size = fileSize + 500
							} else if files {
								size = 13 << 20
							}
							fmt.Fprintf(&out, " RFC822.SIZE %d", size)
						}
						if strings.Contains(cmd, "ENVELOPE") {
							fmt.Fprintf(&out, ` ENVELOPE (NIL "Subject %d" (("Sender" NIL "sender" "example.org")) NIL NIL NIL NIL NIL NIL NIL)`, i)
						}
						const note = "Message with attachment"
						if large && strings.Contains(cmd, "BODYSTRUCTURE") {
							fmt.Fprintf(&out, ` BODYSTRUCTURE (("TEXT" "PLAIN" NIL NIL NIL "7BIT" %d 1 NIL NIL NIL NIL)("APPLICATION" "PDF" NIL NIL NIL %q %d NIL ("ATTACHMENT" NIL) NIL NIL) "MIXED" NIL NIL NIL NIL)`, len(note), encoding, fileSize)
						} else if files && strings.Contains(cmd, "BODYSTRUCTURE") {
							fmt.Fprint(&out, " BODYSTRUCTURE ", tree.String())
						} else if strings.Contains(cmd, "BODYSTRUCTURE") {
							fmt.Fprintf(&out, ` BODYSTRUCTURE ("TEXT" "PLAIN" NIL NIL NIL "7BIT" %d 8192 NIL NIL NIL NIL)`, len(body))
						}
						if large && strings.Contains(cmd, "BODY.PEEK[") {
							if strings.Contains(cmd, "BODY.PEEK[2]") && measureAttachment(cmd, &out, fileMIME) {
								fmt.Fprint(&out, ")\r\n")
								continue
							}
							if strings.Contains(cmd, "BODY.PEEK[]") || strings.Contains(cmd, "BODY.PEEK[2]") {
								fmt.Fprintln(os.Stderr, "unexpected large file download")
								return
							}
							for _, part := range []struct{ name, value string }{
								{"HEADER", "From: Sender <sender@example.org>\r\n\r\n"},
								{"1.MIME", "Content-Type: text/plain; charset=utf-8\r\n\r\n"},
								{"1", note},
								{"2.MIME", fileMIME},
							} {
								fmt.Fprintf(&out, " BODY[%s]<0> {%d}\r\n%s", part.name, len(part.value), part.value)
							}
						} else if strings.Contains(cmd, "BODY.PEEK[]") {
							if files {
								fmt.Fprintln(os.Stderr, "unexpected attachment fetch")
								return
							}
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
