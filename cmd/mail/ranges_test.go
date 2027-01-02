package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Use real IMAP framing and a virtual clock. Deliberately make the first
// range in each batch arrive last. All data must reach one decoder without
// reordering or a second download of the sample.
func TestAdaptiveAttachment(t *testing.T) {
	payload := make([]byte, 1876543)
	for i := range payload {
		payload[i] = byte(i*17 + i/265)
	}
	wire := base64.StdEncoding.EncodeToString(payload)
	rangeRE := regexp.MustCompile(`BODY\.PEEK\[2\.1\]<([0-9]+)\.([0-9]+)>`)
	for _, mode := range []string{"fast", "range cap", "per reader", "shared", "custom folder", "third refused", "refused", "wrong mailbox", "wrong offset", "bad status", "slow login"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, q, primary := fileFixture(t, wire, func(cmd string) string {
					t.Errorf("unexpected file on main connection %q", cmd)
					return "# NO unexpected\r\n"
				})
				if mode == "custom folder" {
					q.Folder = "Receipts"
					if _, err := primary.c.Select(q.Folder, nil).Wait(); err != nil || !primary.selectedName(q.Folder) {
						t.Fatal("custom folder", err)
					}
					primary.cache.folder = q.Folder
					if primary.cacheableFolder(q.Folder) {
						t.Fatal("test must use a mailbox without background previews")
					}
				}
				var total, dials, rejected atomic.Int64
				var sessions []*mailbox
				for lane := range maxFileReaders {
					m := transcript(t, "MOVE", func(cmd string) string {
						if strings.HasPrefix(cmd, "EXAMINE ") {
							if mode == "custom folder" && !strings.Contains(cmd, "Receipts") {
								t.Error("reader selected a different folder")
							}
							if mode == "wrong mailbox" && lane == 1 {
								return "* 65 EXISTS\r\n* OK [UIDVALIDITY 43] replaced\r\n"
							}
							return "* 65 EXISTS\r\n* OK [UIDVALIDITY 42] valid\r\n"
						}
						match := rangeRE.FindStringSubmatch(cmd)
						if !strings.HasPrefix(cmd, "UID FETCH 7 ") || len(match) != 3 || mode == "wrong mailbox" && lane == 1 {
							t.Error("bad read", lane, cmd)
							return "# NO unexpected\r\n"
						}
						at, _ := strconv.Atoi(match[1])
						size, _ := strconv.Atoi(match[2])
						if mode == "range cap" && size > wireBlock {
							rejected.Add(1)
							return "# NO smaller ranges required\r\n"
						}
						chunk := wire[at : at+size]
						total.Add(int64(size))
						delay := 100 * time.Millisecond
						switch {
						case at == 0 && mode != "fast" && mode != "range cap":
							delay = 1200 * time.Millisecond
						case mode == "shared" && at >= 2*fileProbe:
							delay *= 2
						case lane > 0:
							delay /= 2
						}
						time.Sleep(delay)
						status := "# OK done\r\n"
						if lane == 1 {
							switch mode {
							case "wrong offset":
								at--
							case "bad status":
								status = "# NO failed\r\n"
							}
						}
						return fmt.Sprintf("* 7 FETCH (UID 7 BODY[2.1]<%d> {%d}\r\n%s)\r\n%s", at, size, chunk, status)
					})
					sessions = append(sessions, m)
				}
				defer p.a.disconnect()
				p.a.connect = func(ctx context.Context, c credential) (inbox, error) {
					lane := dials.Add(1) - 1
					if c.email != q.Email || c.version != 1 || lane >= maxFileReaders {
						t.Error("invalid login or excess reader", lane)
						return nil, errAuth
					}
					if lane == 2 && mode == "third refused" {
						return nil, errAuth
					}
					if lane == 1 {
						switch mode {
						case "refused":
							return nil, errAuth
						case "slow login":
							<-ctx.Done()
							return nil, ctx.Err()
						}
					}
					return sessions[lane], nil
				}
				req := fileRequest(t, p, q)
				out := httptest.NewRecorder()
				if mode == "bad status" || mode == "wrong offset" {
					defer func() {
						if v := recover(); v != http.ErrAbortHandler || out.Body.Len() == 0 || out.Body.Len() >= len(payload) {
							t.Fatalf("failed range did not abort the HTTP stream: %v, %d bytes", v, out.Body.Len())
						}
					}()
					p.ServeHTTP(out, req)
					return
				}
				p.ServeHTTP(out, req)
				want := int64(2)
				switch mode {
				case "per reader", "custom folder", "third refused":
					want = 3
				case "fast", "range cap":
					want = 1
				}
				if mode == "range cap" && rejected.Load() != 1 {
					t.Fatal("expected a single large request to be refused")
				}
				if dials.Load() != want || total.Load() != int64(len(wire)) || !bytes.Equal(out.Body.Bytes(), payload) {
					t.Fatalf("readers %d, want %d, wire %d, decoded %d", dials.Load(), want, total.Load(), out.Body.Len())
				}
				if p.a.reads.other == nil || p.a.reads.other.box != sessions[0] || p.a.reads.file != nil {
					t.Fatal("original read-only connection was not restored")
				}
				for i := 1; i < int(want); i++ {
					if mode == "third refused" && i == 2 {
						continue
					}
					if mode != "refused" && mode != "slow login" && !completed(sessions[i].c.Closed()) {
						t.Fatal("additional session retained after download")
					}
				}
			})
		})
	}
}

// A read error releases go-imap's decoder before FetchCommand.Close.
// Interrupt the socket itself, including in the buffered secondary range,
// to exercise that cleanup under the race detector.
func TestFileRangeInterruptedSocket(t *testing.T) {
	const block = 8192
	wire := strings.Repeat("abc", 2*block/3+1)[:2*block]
	for _, cut := range []int{1, 3181, block - 1, block} {
		t.Run(strconv.Itoa(cut), func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			go func() {
				defer server.Close()
				server.SetDeadline(time.Now().Add(8 * time.Second))
				fmt.Fprint(server, "* OK [CAPABILITY IMAP4rev1] welcome\r\n")
				input := bufio.NewReader(server)
				line, err := input.ReadString('\n')
				if err != nil {
					return
				}
				tag, _, _ := strings.Cut(line, " ")
				fmt.Fprintf(server, "%s OK [CAPABILITY IMAP4rev1] welcome\r\n", tag)
				if _, err = input.ReadString('\n'); err != nil {
					return
				}
				fmt.Fprintf(server, "* 7 FETCH (UID 7 BODY[2.1]<%d> {%d}\r\n%s", block, block, wire[block:block+cut])
			}()
			broken, err := login(client, "local", dummy)
			if err != nil {
				t.Fatal(err)
			}
			defer broken.close()
			first := transcript(t, "MOVE", func(cmd string) string { return fileReply(wire[:block]) })
			replacement := transcript(t, "MOVE", func(cmd string) string {
				if strings.HasPrefix(cmd, "EXAMINE ") {
					return "* 65 EXISTS\r\n* OK [UIDVALIDITY 42] valid\r\n"
				}
				if !strings.Contains(cmd, fmt.Sprintf("BODY.PEEK[2.1]<%d.%d>", block+cut, block-cut)) {
					t.Errorf("wrong continuation %q", cmd)
				}
				return fmt.Sprintf("* 7 FETCH (UID 7 BODY[2.1]<%d> {%d}\r\n%s)\r\n", block+cut, block-cut, wire[block+cut:])
			})
			job := &attachmentJob{email: testAddress, generation: 1, vault: &testVault{credential{testAddress, dummy, 1}},
				folder: "INBOX", uid: 7, validity: 42, part: sectionPart{path: []int{2, 1}, size: int64(len(wire))},
				connect: func(context.Context, credential) (inbox, error) { return replacement, nil },
			}
			r := fileReaders{attachmentJob: job, original: first, boxes: []*mailbox{first, broken}}
			defer r.keep(0)
			var out bytes.Buffer
			err = r.batch(t.Context(), &out, 0, block)
			if cut == block {
				if err == nil || r.retried || out.Len() != block {
					t.Fatal("accepted an unconfirmed complete literal")
				}
			} else if err != nil || !r.retried || out.String() != wire {
				t.Fatalf("resume failed: %v, %d bytes", err, out.Len())
			}
		})
	}
}
