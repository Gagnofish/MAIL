package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

type launchInbox struct {
	mockInbox
	done chan struct{}
}

func (b *launchInbox) close() { close(b.done) }

func TestEarlyDial(t *testing.T) {
	saved := credential{testAddress, dummy, 1}
	t.Run("one use", func(t *testing.T) {
		started := make(chan struct{})
		first, next := &mockInbox{}, &mockInbox{}
		dial, cancel := earlyDial(saved, func(ctx context.Context, c credential) (inbox, error) {
			if c != saved {
				return nil, errAuth
			}
			select {
			case <-started:
				return next, nil
			default:
				close(started)
				return first, nil
			}
		})
		defer cancel()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("startup did not start a connection")
		}
		if b, err := dial(t.Context(), saved); err != nil || b != first {
			t.Fatal("missed the early connection", err)
		}
		cancel()
		if b, err := dial(t.Context(), saved); err != nil || b != next || first.closed {
			t.Fatal("claimed connection was closed or reused", err)
		}
	})
	t.Run("canceled request", func(t *testing.T) {
		stopped := make(chan struct{})
		dial, cancel := earlyDial(saved, func(ctx context.Context, _ credential) (inbox, error) {
			<-ctx.Done()
			close(stopped)
			return nil, ctx.Err()
		})
		defer cancel()
		ctx, stop := context.WithCancel(t.Context())
		stop()
		if b, err := dial(ctx, saved); err != context.Canceled || b != nil {
			t.Fatal("canceled claim", err)
		}
		select {
		case <-stopped:
		case <-time.After(2 * time.Second):
			t.Fatal("startup still connecting after cancellation")
		}
	})
	for _, tc := range []struct {
		name string
		next credential
	}{
		{"abandoned tab", credential{}},
		{"new login", credential{testAddress, dummy, 2}},
		{"different account", credential{"other@icloud.com", dummy, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stale := &launchInbox{done: make(chan struct{})}
			fresh := &mockInbox{}
			dial, cancel := earlyDial(saved, func(_ context.Context, c credential) (inbox, error) {
				if c == saved {
					return stale, nil
				}
				if c != tc.next {
					return nil, errAuth
				}
				return fresh, nil
			})
			defer cancel()
			if tc.next.email == "" {
				cancel()
			} else if b, err := dial(t.Context(), tc.next); err != nil || b != fresh {
				t.Fatal("wrong connection after a credential change", err)
			}
			select {
			case <-stale.done:
			case <-time.After(2 * time.Second):
				t.Fatal("unclaimed connection was not closed")
			}
		})
	}
}

func TestOriginalMessageDownload(t *testing.T) {
	const header = "Subject: =?utf-8?B?5rWL6K+V?=\r\nContent-Type: text/plain\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n"
	raw := header + strings.Repeat("=41=42=43\r\n", transferBlock/11+2)
	m := transcript(t, "MOVE", func(cmd string) string {
		if strings.HasPrefix(cmd, "UID FETCH 7 ") && strings.Contains(cmd, "BODY.PEEK[]") {
			return fmt.Sprintf("* 7 FETCH (UID 7 RFC822.SIZE %d BODY[]<0> {%d}\r\n%s)\r\n", len(raw), len(raw), raw)
		}
		return ""
	})
	if _, err := m.selectFolder("INBOX", true); err != nil {
		t.Fatal(err)
	}
	// A preview assembled from MIME sections is not the original wire message.
	m.cache.remember(cachedLetter{uid: 7, raw: []byte("preview"), parts: []sectionPart{{}}})
	q := request{Op: "download", Chunked: true, UID: 7, Validity: 42, Folder: "INBOX"}
	r, err := m.query(q)
	if err != nil || r.Error != "" || r.File == nil || r.File.Name != "MAIL-7.eml" || r.File.Part != 0 || len(r.File.Data) != transferBlock || r.Next == "" || r.Progress >= 100 {
		t.Fatal("bad initial block", r.Error, err)
	}
	q.Ticket, q.Offset = r.Next, transferBlock
	wrong := q
	wrong.Part = 1
	if bad, err := m.query(wrong); err != nil || bad.Error != "attachment" || bad.File != nil {
		t.Fatal("original ticket accepted for an attachment", bad.Error, err)
	}
	last, err := m.query(q)
	if err != nil || last.Error != "" || last.File == nil || last.File.Name != r.File.Name || last.Next != "" || last.Progress != 100 || m.download != nil {
		t.Fatal("bad final block", last.Error, err)
	}
	if !bytes.Equal(append(r.File.Data, last.File.Data...), []byte(raw)) {
		t.Fatal("download changed the RFC 822 source")
	}
	if replay, err := m.query(q); err != nil || replay.Error != "attachment" || replay.File != nil {
		t.Fatal("accepted a completed ticket", replay.Error, err)
	}
}

func TestOriginalMessageRejectsTruncation(t *testing.T) {
	for _, tc := range []struct{ name, reply string }{
		{"short", "RFC822.SIZE 100 BODY[]<0> {7}\r\npartial"},
		{"wrong size", "RFC822.SIZE 3 BODY[]<0> {7}\r\npartial"},
		{"empty", "BODY[]<0> {0}\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := transcript(t, "MOVE", func(cmd string) string {
				if strings.HasPrefix(cmd, "UID FETCH 7 ") && strings.Contains(cmd, "BODY.PEEK[]") {
					return "* 7 FETCH (UID 7 " + tc.reply + ")\r\n"
				}
				return ""
			})
			r, err := m.query(request{Op: "download", Chunked: true, UID: 7, Validity: 42, Folder: "INBOX"})
			if err != nil || r.Error != "incomplete" || r.File != nil || r.Next != "" || m.download != nil || m.cache.find(7) != nil {
				t.Fatal("returned or cached a partial original", r.Error, err)
			}
		})
	}
}

func TestListReadFilter(t *testing.T) {
	m := transcript(t, "MOVE", func(cmd string) string {
		switch {
		case cmd == "UID SEARCH SEEN":
			return "* SEARCH 7\r\n"
		case strings.HasPrefix(cmd, "UID FETCH 7 ") && strings.Contains(cmd, "ENVELOPE"):
			return "* 7 FETCH (UID 7 FLAGS (\\Seen) ENVELOPE (NIL \"read\" NIL NIL NIL NIL NIL NIL NIL NIL))\r\n"
		}
		return ""
	})
	c := credential{testAddress, dummy, 1}
	a := app{vault: &testVault{c: c}, box: m, account: c.email, version: c.version}
	r := a.handle(t.Context(), request{Op: "list", Email: c.email, Filter: "read", Quick: true})
	if r.Error != "" || r.Total != 1 || len(r.Messages) != 1 || r.Messages[0].UID != 7 || r.Messages[0].Unread || r.Partial || r.Cached {
		t.Fatal("incorrect read filter", r)
	}
}
