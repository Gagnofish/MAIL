package main

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"slices"
	"testing"
	"time"
)

// Exercise the private extension path over a full-duplex native pipe while
// the synthetic IMAP server holds the first body. No browser profile or
// external account is involved.
func nativeClickPipe(t *testing.T, f *blockedReader) (net.Conn, <-chan struct{}) {
	t.Helper()
	edge, host := net.Pipe()
	done := make(chan struct{})
	edge.SetDeadline(time.Now().Add(4 * time.Second))
	go func() {
		defer close(done)
		defer host.Close()
		native(f.a, host, host)
	}()
	t.Cleanup(func() {
		edge.Close()
		f.release()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("native reader did not stop")
		}
	})
	return edge, done
}

func nativeClickFirst(t *testing.T, f *blockedReader, edge net.Conn, call, pick uint64) request {
	t.Helper()
	q := request{Op: "read", UID: 1, Email: testAddress, Folder: "INBOX", Validity: 42, Call: call, Pick: pick}
	data, err := json.Marshal(q)
	if err != nil || !writeFrame(edge, data) {
		t.Fatal("write first click", err)
	}
	select {
	case <-f.started:
	case <-time.After(3 * time.Second):
		t.Fatal("first click did not reach IMAP")
	}
	return q
}

func nativeClickReply(t *testing.T, edge net.Conn) (uint64, response) {
	t.Helper()
	var n uint32
	if err := binary.Read(edge, binary.LittleEndian, &n); err != nil || n == 0 || n > 1<<20 {
		t.Fatal("native response missing or too large", n, err)
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(edge, data); err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Call   uint64
		Result response
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Call == 0 {
		if err := json.Unmarshal(data, &envelope.Result); err != nil {
			t.Fatal(err)
		}
	}
	return envelope.Call, envelope.Result
}

func TestNativeClickOvertakesBlockedRead(t *testing.T) {
	f := newBlockedReader(t)
	f.m.cache.remember(cachedLetter{uid: 2, seen: true, raw: []byte("Content-Type: text/plain\r\n\r\ncached")})
	edge, _ := nativeClickPipe(t, f)
	q := nativeClickFirst(t, f, edge, 80, 3)
	q.Call, q.Pick, q.UID = 81, 4, 2
	data, err := json.Marshal(q)
	if err != nil || !writeFrame(edge, data) {
		t.Fatal("could not send the next click", err)
	}
	got := make(map[uint64]response)
	for range 2 {
		call, r := nativeClickReply(t, edge)
		got[call] = r
	}
	if r := got[81]; r.Error != "" || r.Body != "cached" || !r.Seen {
		t.Fatal("current selection", r)
	}
	if r := got[80]; r.Error != "cancel" || r.Body != "" || r.View != nil || r.Receipt != 0 {
		t.Fatal("older selection", r)
	}
	// Neither reply depended on releasing the old FETCH.
	f.release()
	f.a.Lock()
	f.m.finish()
	f.a.Unlock()
	if !slices.Equal(f.events, []string{"peek 1"}) {
		t.Fatal("stale read changed flags", f.events)
	}
}

func TestNativeClickEOF(t *testing.T) {
	f := newBlockedReader(t)
	edge, done := nativeClickPipe(t, f)
	nativeClickFirst(t, f, edge, 90, 1)
	edge.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("native EOF waited for the blocked PEEK")
	}
	if f.a.box != nil || f.m.direct != nil || f.a.reads.stop != nil || f.a.images != nil || f.a.seenTasks != nil {
		t.Fatal("abandoned native session kept a read or mailbox state")
	}
}

func TestNativeClickLegacyOrder(t *testing.T) {
	for _, test := range []struct {
		name       string
		call, pick uint64
	}{
		{"no call ID", 0, 1},
		{"no selection number", 71, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newBlockedReader(t)
			edge, _ := nativeClickPipe(t, f)
			nativeClickFirst(t, f, edge, test.call, test.pick)
			// Queue a cheap command behind a legacy read. Its reply cannot
			// precede that read, even though ping requires no mailbox lock.
			sent := make(chan bool, 1)
			go func() { sent <- writeFrame(edge, []byte(`{"op":"ping","call":72}`)) }()
			f.release()
			if call, r := nativeClickReply(t, edge); call != test.call || r.Error != "" || r.Body != "body 1" {
				t.Fatal("legacy read order", call, r.Error)
			}
			if !<-sent {
				t.Fatal("write ping")
			}
			if call, r := nativeClickReply(t, edge); call != 72 || r.Error != "" {
				t.Fatal("ping", call, r.Error)
			}
		})
	}
}
