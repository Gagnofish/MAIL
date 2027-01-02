package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const sampleHeader = "Content-Type: application/pdf\r\nContent-Transfer-Encoding: base64\r\nContent-Disposition: attachment; filename*=UTF-8''%E6%B5%8B%E8%AF%95%20%25.pdf\r\n\r\n"

func fileFixture(t *testing.T, wire string, reply func(string) string) (*localPage, request, *mailbox) {
	t.Helper()
	m := transcript(t, "MOVE", reply)
	if _, err := m.selectFolder("INBOX", true); err != nil {
		t.Fatal(err)
	}
	part := sectionPart{path: []int{2, 1}, size: int64(len(wire)), encoding: "base64", deferFile: true}
	raw := mixedParts("Content-Type: text/plain\r\n\r\nNote", sampleHeader)
	m.cache.remember(cachedLetter{uid: 7, raw: raw, seen: true, parts: []sectionPart{{path: []int{1}}, part}})
	v := &testVault{credential{testAddress, dummy, 1}}
	a := &app{vault: tabVault{v, testAddress, 1}, version: 1, account: testAddress, box: m}
	page := &localPage{a: a, tab: &webTab{}, host: "127.0.0.1:6147", token: "local-test-session"}
	page.tab.claimed.Store(true)
	return page, request{Op: "download", Chunked: true, Folder: "INBOX", UID: 7, Validity: 42,
		Email: testAddress, Part: sectionOffset + 2}, m
}

func fileRequest(t *testing.T, p *localPage, q request) *http.Request {
	t.Helper()
	body, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	r, err := http.NewRequestWithContext(t.Context(), "POST", "http://"+p.host+"/api", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Origin", "http://"+p.host)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/octet-stream, application/json")
	r.Header.Set("X-Mail-Session", p.token)
	return r
}

func fileReply(wire string) string {
	return fmt.Sprintf("* 7 FETCH (UID 7 FLAGS () BODY[2.1]<0> {%d}\r\n%s)\r\n", len(wire), wire)
}

func TestFileStreamOneRange(t *testing.T) {
	payload := bytes.Repeat([]byte{0xff, 0, 45, 19, 143, 11, 216}, 526001)
	wire := base64.StdEncoding.EncodeToString(payload)
	var calls atomic.Int32
	p, q, m := fileFixture(t, wire, func(cmd string) string {
		if !strings.HasPrefix(cmd, "UID FETCH 7 ") || !strings.Contains(cmd, fmt.Sprintf("BODY.PEEK[2.1]<0.%d>", len(wire))) ||
			strings.Count(cmd, "BODY.") != 1 {
			t.Error("unexpected IMAP command", cmd)
		}
		calls.Add(1)
		return fileReply(wire)
	})
	for _, header := range []string{"Origin", "X-Mail-Session", "Content-Type"} {
		req := fileRequest(t, p, q)
		req.Header.Del(header)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden || w.Body.Len() > 0 {
			t.Fatal("file without", header)
		}
	}
	for _, change := range []func(*request){
		func(r *request) { r.Email = "other@icloud.com" },
		func(r *request) { r.Validity++ },
		func(r *request) { r.Ticket = "expired" },
		func(r *request) { r.Offset++ },
		func(r *request) { r.Part++ },
	} {
		wrong := q
		change(&wrong)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, fileRequest(t, p, wrong))
		if w.Header().Get("Content-Type") != "application/json" || !strings.Contains(w.Body.String(), "error") {
			t.Error("stale or invalid request accepted", wrong)
		}
	}
	w := httptest.NewRecorder()
	p.ServeHTTP(w, fileRequest(t, p, q))
	name, err := url.PathUnescape(w.Header().Get("X-Mail-Name"))
	if err != nil || name != "测试 %.pdf" || w.Header().Get("Cache-Control") != "no-store" ||
		w.Header().Get("Content-Type") != "application/octet-stream" || w.Header().Get("X-Content-Type-Options") != "nosniff" ||
		!bytes.Equal(w.Body.Bytes(), payload) || calls.Load() != 1 || m.download != nil || p.a.reads.file != nil {
		t.Fatalf("wrong name=%q bytes=%d calls=%d", name, w.Body.Len(), calls.Load())
	}
}

func TestFileStreamRejectsLateFailure(t *testing.T) {
	for _, tc := range []string{"server refuses", "invalid encoding", "short encoding", "late account replacement"} {
		t.Run(tc, func(t *testing.T) {
			data := strings.Repeat("YWJj", 56000)
			switch tc {
			case "invalid encoding":
				data += "!!!="
			case "short encoding":
				data += "YWJ"
			}
			p, q, _ := fileFixture(t, data, func(cmd string) string {
				resp := fileReply(data)
				if tc == "server refuses" {
					resp += "# NO file unavailable\r\n"
				}
				return resp
			})
			if tc == "late account replacement" {
				v := &testVault{credential{testAddress, dummy, 1}}
				checks := 0
				p.a.vault = &observedVault{v, func() {
					checks++
					if checks == 3 {
						v.c.version++
					}
				}}
			}
			s := httptest.NewUnstartedServer(p)
			p.host = s.Listener.Addr().String()
			s.Start()
			defer s.Close()
			res, err := s.Client().Do(fileRequest(t, p, q))
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			partial, err := io.ReadAll(res.Body)
			if len(partial) == 0 || err == nil {
				t.Fatalf("browser could accept an incomplete download (%d bytes, %v)", len(partial), err)
			}
		})
	}
}

func TestFileStreamFallbackBeforeFirstByte(t *testing.T) {
	data := strings.Repeat("YWJj", 370000)
	var ranges atomic.Int32
	p, q, _ := fileFixture(t, data, func(cmd string) string {
		switch ranges.Add(1) {
		case 1:
			return "# NO range too large\r\n"
		case 2:
			if !strings.Contains(cmd, "BODY.PEEK[2.1.MIME]") || !strings.Contains(cmd, "BODY.PEEK[2.1]<0.1048576>") {
				t.Error("did not fall back to the original chunk size", cmd)
			}
			return fmt.Sprintf("* 7 FETCH (UID 7 BODY[2.1.MIME]<0> {%d}\r\n%s BODY[2.1]<0> {%d}\r\n%s)\r\n", len(sampleHeader), sampleHeader, wireBlock, data[:wireBlock])
		}
		return ""
	})
	w := httptest.NewRecorder()
	p.ServeHTTP(w, fileRequest(t, p, q))
	var resp response
	if w.Header().Get("Content-Type") != "application/json" || json.Unmarshal(w.Body.Bytes(), &resp) != nil ||
		resp.Next == "" || resp.File == nil || len(resp.File.Data) != transferBlock || ranges.Load() != 2 {
		t.Fatalf("could not switch protocols before transfer %s (%d bytes)", resp.Error, w.Body.Len())
	}
}

func TestFileStreamDoesNotOwnWindow(t *testing.T) {
	for _, mode := range []string{"finish", "cancel", "sign out"} {
		t.Run(mode, func(t *testing.T) {
			data := strings.Repeat("YWJj", 16000)
			started, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			p, q, m := fileFixture(t, data, func(cmd string) string {
				if strings.HasPrefix(cmd, "UID FETCH 7 ") {
					close(started)
					<-release
					return fileReply(data)
				}
				return ""
			})
			defer unblock()
			m.cache.remember(cachedLetter{uid: 9, seen: true, raw: []byte("Content-Type: text/plain\r\n\r\nNext")})
			out := httptest.NewRecorder()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req := fileRequest(t, p, q).WithContext(ctx)
			done := make(chan struct{})
			go func() { defer close(done); p.ServeHTTP(out, req) }()
			waitSpare(t, started, "file start")
			for _, validity := range []uint32{0, 42} {
				refresh := p.a.handle(t.Context(), request{Op: "list", Email: testAddress, Folder: "INBOX", Background: true, Validity: validity})
				if refresh.Warning != "downloading" {
					t.Fatalf("an automatic refresh queued behind the attachment %+v", refresh)
				}
			}
			click := make(chan response, 1)
			go func() {
				click <- p.a.handle(t.Context(), request{Op: "read", Pick: 1, Email: testAddress, Folder: "INBOX", UID: 9, Validity: 42})
			}()
			select {
			case r := <-click:
				if r.Body != "Next" || !r.Seen {
					t.Fatal("wrong click", r.Error)
				}
			case <-time.After(time.Second):
				t.Fatal("blocked cached click")
			}
			switch mode {
			case "finish":
				unblock()
			case "cancel":
				cancel()
			case "sign out":
				if r := p.a.handle(t.Context(), request{Op: "forget", Email: testAddress}); r.Error != "" {
					t.Fatal("sign out", r.Error)
				}
			}
			waitSpare(t, done, "file finish")
			if (mode == "finish") != (out.Header().Get("Content-Type") == "application/octet-stream") || p.a.reads.file != nil {
				t.Fatal("incorrect transfer outcome")
			}
		})
	}
}

func TestFileStreamOwnsBorrowedReader(t *testing.T) {
	for _, mode := range []string{"restore", "inbox reconnect", "sign out"} {
		t.Run(mode, func(t *testing.T) {
			const wire = "YWJj"
			p, q, m := fileFixture(t, wire, func(string) string { return "" })
			started, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			spare := transcript(t, "MOVE", func(cmd string) string {
				if strings.HasPrefix(cmd, "EXAMINE ") {
					return "* 65 EXISTS\r\n* FLAGS (\\Seen)\r\n* OK [UIDVALIDITY 42] valid\r\n"
				}
				if !strings.Contains(cmd, "BODY.PEEK[2.1]<0.4>") {
					t.Errorf("unexpected helper command %s", cmd)
					return "# NO rejected\r\n"
				}
				close(started)
				<-release
				return fileReply(wire)
			})
			defer unblock()
			a := p.a
			defer func() { a.Lock(); defer a.Unlock(); a.disconnect() }()
			a.connect = func(context.Context, credential) (inbox, error) { return spare, nil }
			a.Lock()
			ready := a.startSpare(m, credential{testAddress, dummy, 1})
			a.Unlock()
			waitSpare(t, ready, "reader login")
			out := httptest.NewRecorder()
			req := fileRequest(t, p, q)
			done := make(chan struct{})
			go func() { defer close(done); p.ServeHTTP(out, req) }()
			waitSpare(t, started, "helper file")
			a.Lock()
			if mode == "inbox reconnect" {
				a.dropMailbox()
			} else if mode == "sign out" {
				a.disconnect()
			}
			a.Unlock()
			unblock()
			waitSpare(t, done, "helper finish")
			if (mode != "sign out") != (out.Body.String() == "abc") {
				t.Fatalf("wrong result %q", out.Body.String())
			}
			if (mode == "restore") != (a.reads.other != nil) || a.reads.file != nil {
				t.Fatal("leaked or lost the helper")
			}
		})
	}
}

func TestFileStreamAfterDisplayExpiry(t *testing.T) {
	wire := strings.Repeat("YWJj", 20000)
	var calls atomic.Int32
	p, q, m := fileFixture(t, wire, func(cmd string) string {
		if calls.Add(1) == 1 {
			if !strings.Contains(cmd, "BODY.PEEK[2.1.MIME]") || strings.Count(cmd, "BODY.") != 1 {
				t.Error("expected only the header", cmd)
			}
			return fmt.Sprintf("* 7 FETCH (UID 7 BODY[2.1.MIME]<0> {%d}\r\n%s)\r\n", len(sampleHeader), sampleHeader)
		}
		if !strings.Contains(cmd, "BODY.PEEK[2.1]<0.80000>") || strings.Count(cmd, "BODY.") != 1 {
			t.Error("expected only the file", cmd)
		}
		return fileReply(wire)
	})
	m.cache.plans = map[uint32][]sectionPart{7: m.cache.find(7).parts}
	m.cache.entries = nil
	out := httptest.NewRecorder()
	p.ServeHTTP(out, fileRequest(t, p, q))
	if calls.Load() != 2 || !bytes.Equal(out.Body.Bytes(), bytes.Repeat([]byte("abc"), 20000)) {
		t.Fatalf("file after expiry %d calls, %d bytes", calls.Load(), out.Body.Len())
	}
}

func TestFileReuseCompleteInlinePart(t *testing.T) {
	p, q, m := fileFixture(t, "YWJj", func(cmd string) string { return "" })
	b := m.cache.find(q.UID)
	b.parts = append(b.parts, sectionPart{path: []int{3}, size: 4})
	b.raw = mixedParts("Content-Type: text/plain\r\n\r\nNote", sampleHeader,
		"Content-Type: image/png\r\nContent-Disposition: inline; filename=stamp.png\r\nContent-Transfer-Encoding: base64\r\n\r\nYWJj")
	for _, never := range []int{0, 1, 2, 3, sectionOffset, sectionOffset + 2, sectionOffset + 4} {
		if _, ok := b.fileIndex(never); ok {
			t.Fatal("offered synthetic data as an original", never)
		}
	}
	q.Part = sectionOffset + 3
	out := httptest.NewRecorder()
	p.ServeHTTP(out, fileRequest(t, p, q))
	var r response
	if json.Unmarshal(out.Body.Bytes(), &r) != nil || r.File == nil || r.File.Name != "stamp.png" ||
		r.File.Part != q.Part || string(r.File.Data) != "abc" || r.Next != "" {
		t.Fatalf("wrong inline file %q", out.Body.String())
	}
}

type breakAfterWrite struct {
	bytes.Buffer
	stop func()
	size atomic.Int64
}

func (b *breakAfterWrite) Write(p []byte) (int, error) {
	n, err := b.Buffer.Write(p)
	b.size.Add(int64(n))
	b.stop()
	return n, err
}

func TestFileStreamResume(t *testing.T) {
	for _, mode := range []string{"continue", "folder replaced", "account replaced", "wrong offset", "second failure"} {
		t.Run(mode, func(t *testing.T) {
			wire := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("mail-0123456789"), 50001))
			p, q, m := fileFixture(t, wire, func(cmd string) string { return fileReply(wire) })
			out := &breakAfterWrite{stop: sync.OnceFunc(func() { m.conn.Close() })}
			var fetches atomic.Int32
			next := transcript(t, "MOVE", func(cmd string) string {
				if cmd == "EXAMINE INBOX" || cmd == "EXAMINE \"INBOX\"" {
					validity := 42
					if mode == "folder replaced" {
						validity++
					}
					return fmt.Sprintf("* 65 EXISTS\r\n* FLAGS (\\Seen)\r\n* OK [UIDVALIDITY %d] valid\r\n", validity)
				}
				at := out.size.Load()
				want := fmt.Sprintf("BODY.PEEK[2.1]<%d.%d>", at, int64(len(wire))-at)
				if at <= 0 || at >= int64(len(wire)) || !strings.HasPrefix(cmd, "UID FETCH 7 ") || !strings.Contains(cmd, want) || fetches.Add(1) != 1 {
					t.Errorf("unexpected resume %q, want %q", cmd, want)
					return "# NO invalid\r\n"
				}
				if mode == "second failure" {
					return "# NO unavailable\r\n"
				}
				body := wire[at:]
				if mode == "wrong offset" {
					at--
				}
				return fmt.Sprintf("* 7 FETCH (UID 7 BODY[2.1]<%d> {%d}\r\n%s)\r\n", at, len(body), body)
			})
			dials := 0
			job := attachmentJob{email: q.Email, generation: 1, vault: p.a.vault, folder: q.Folder,
				uid: q.UID, validity: q.Validity, part: m.cache.find(q.UID).parts[1],
				connect: func(_ context.Context, c credential) (inbox, error) {
					dials++
					if mode == "account replaced" {
						p.a.vault.(tabVault).vault.(*testVault).c.version++
					}
					return next, nil
				},
			}
			err := job.receive(t.Context(), m, out)
			wantFetch := mode != "folder replaced" && mode != "account replaced"
			if (err == nil) != (mode == "continue") || (out.String() == wire) != (mode == "continue") ||
				dials != 1 || (fetches.Load() == 1) != wantFetch {
				t.Fatalf("dials=%d fetches=%d received=%d err=%v", dials, fetches.Load(), out.Len(), err)
			}
		})
	}
}
