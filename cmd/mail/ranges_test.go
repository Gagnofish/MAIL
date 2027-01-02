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
	for _, mode := range []string{"fast", "range cap", "per reader", "shared", "uneven", "custom folder", "third refused", "refused", "wrong mailbox", "wrong offset", "bad status", "slow login", "delayed login"} {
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
				var total, dials, rejected, requests atomic.Int64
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
						requests.Add(1)
						delay := 100 * time.Millisecond
						switch {
						case at == 0 && mode != "fast" && mode != "range cap":
							delay = 1200 * time.Millisecond
						case mode == "uneven":
							delay = delay * time.Duration(size) / fileProbe
							if lane == 1 {
								delay *= 2
							}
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
						case "delayed login":
							// The first probe finishes before this login.
							time.Sleep(170 * time.Millisecond)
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
				case "per reader", "uneven", "custom folder", "third refused", "delayed login":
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
				if mode == "fast" {
					// A recent good result saves a round trip on this
					// connection. Expiry forces the next fresh probe.
					for i, want := range []int64{1, 2} {
						if i > 0 {
							p.a.reads.other.fastUntil = time.Now().Add(-time.Second)
						}
						requests.Store(0)
						out := httptest.NewRecorder()
						p.ServeHTTP(out, fileRequest(t, p, q))
						if requests.Load() != want || dials.Load() != 1 || !bytes.Equal(out.Body.Bytes(), payload) {
							t.Fatalf("follow-up download %d: requests = %d, want %d", i, requests.Load(), want)
						}
					}
				} else if !p.a.reads.other.fastUntil.IsZero() && mode == "range cap" {
					t.Fatal("large range rejected but marked fast")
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

func TestBalancedFileRanges(t *testing.T) {
	const block = 128 << 10
	r := &fileReaders{boxes: make([]*mailbox, 3)}
	if sizes := r.balanced(block, 3*block/2); sizes != (rangeSizes{block / 2, block / 2, block / 2}) {
		t.Fatalf("last window %v", sizes)
	}
	r.cost = [3]time.Duration{time.Second, 2 * time.Second, 20 * time.Second}
	if sizes := r.balanced(block, 3*block); sizes != (rangeSizes{block, block / 2, block / 4}) {
		t.Fatalf("weighted ranges %v", sizes)
	}
	for _, left := range []int64{1, 16<<10 - 1, 16 << 10, block - 1, block, 3*block + 7} {
		sizes := r.balanced(block, left)
		if sizes[0] <= 0 || sizes[0] > block || sizes[0] < sizes[1] || sizes[1] < sizes[2] ||
			sizes[0]+sizes[1]+sizes[2] != min(left, block+block/2+block/4) {
			t.Fatalf("remainder %d: %v", left, sizes)
		}
	}
}

// A read error releases go-imap's decoder before FetchCommand.Close.
// Interrupt the socket itself, including in the buffered secondary range,
// to exercise that cleanup under the race detector.
func TestFileRangeInterruptedSocket(t *testing.T) {
	const block = 8192
	wire := strings.Repeat("abc", 2*block/3+1)[:2*block]
	for _, cut := range []int{-1, 0, 1, 3181, block - 1, block} {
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
				if cut >= 0 {
					fmt.Fprintf(server, "* 7 FETCH (UID 7 BODY[2.1]<%d> {%d}\r\n%s", block, block, wire[block:block+cut])
				}
			}()
			broken, err := login(client, "local", dummy)
			if err != nil {
				t.Fatal(err)
			}
			defer broken.close()
			first := transcript(t, "MOVE", func(cmd string) string { return fileReply(wire[:block]) })
			got := max(0, cut)
			replacement := transcript(t, "MOVE", func(cmd string) string {
				if strings.HasPrefix(cmd, "EXAMINE ") {
					return "* 65 EXISTS\r\n* OK [UIDVALIDITY 42] valid\r\n"
				}
				if !strings.Contains(cmd, fmt.Sprintf("BODY.PEEK[2.1]<%d.%d>", block+got, block-got)) {
					t.Errorf("wrong continuation %q", cmd)
				}
				return fmt.Sprintf("* 7 FETCH (UID 7 BODY[2.1]<%d> {%d}\r\n%s)\r\n", block+got, block-got, wire[block+got:])
			})
			job := &attachmentJob{email: testAddress, generation: 1, vault: &testVault{credential{testAddress, dummy, 1}},
				folder: "INBOX", uid: 7, validity: 42, part: sectionPart{path: []int{2, 1}, size: int64(len(wire))},
				connect: func(ctx context.Context, _ credential) (inbox, error) {
					if ctx.Value(inboxKey{}) != nil {
						t.Error("resume must use a sequential login and EXAMINE")
					}
					return replacement, nil
				},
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
