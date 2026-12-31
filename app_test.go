package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

const testAddress = "demo@icloud.com"
const dummy = "test-only-fake-data"

type testVault struct{ c credential }

func (v *testVault) load() (credential, error) { return v.c, nil }
func (v *testVault) save(c credential) error   { c.version = v.c.version + 1; v.c = c; return nil }
func (v *testVault) forget() error             { v.c = credential{}; return nil }

type mockInbox struct {
	closed bool
	failed bool
}

func (i *mockInbox) query(q request) (response, error) {
	if i.closed || i.failed {
		return response{}, io.EOF
	}
	return response{Total: 1, Body: "ok"}, nil
}
func (i *mockInbox) close() { i.closed = true }

func TestCredentialLifecycle(t *testing.T) {
	ctx := context.Background()
	v := &testVault{}
	dials := 0
	connect := func(_ context.Context, c credential) (inbox, error) {
		dials++
		if c.password != dummy {
			return nil, errAuth
		}
		return &mockInbox{}, nil
	}
	a := app{vault: v, connect: connect}
	setup := request{Op: "setup", Email: testAddress}
	expect := func(q request, code string) {
		t.Helper()
		if got := a.handle(ctx, q); got.Error != code {
			t.Fatalf("%s: %v", q.Op, got)
		}
	}
	expect(request{Op: "setup", Email: "x@example.com"}, "address")
	setup.AppPassword = "invalid"
	expect(setup, "format")
	expect(request{Op: "setup", Email: testAddress}, "format")
	if dials != 0 {
		t.Fatal("invalid passwords must not be sent")
	}
	setup.AppPassword = "fake-bbbb-cccc-dddd"
	expect(setup, "auth")
	if v.c.email != "" {
		t.Fatal("failed login saved")
	}
	setup.AppPassword = dummy
	expect(setup, "")
	if v.c.email != testAddress {
		t.Fatal("no saved account")
	}
	setup.AppPassword = "fake-bbbb-cccc-dddd"
	expect(request{Op: "setup", Email: "different@me.com", AppPassword: "fake-bbbb-cccc-dddd"}, "auth")
	if v.c.email != testAddress || v.c.password != dummy {
		t.Fatal("failed switch replaced an account")
	}

	a.disconnect()

	a2 := &app{vault: v, connect: connect}
	if r := a2.handle(ctx, request{Op: "state"}); r.Email != testAddress {
		t.Fatal(r)
	}
	q := request{Op: "list", Email: testAddress}
	if r := a2.handle(ctx, q); r.Total != 1 {
		t.Fatal("automatic login failed", r)
	}
	previous := a2.box.(*mockInbox)
	previous.failed = true
	if r := a2.handle(ctx, q); r.Total != 1 || !previous.closed {
		t.Fatal("stale connection not replaced", r)
	}
	previous = a2.box.(*mockInbox)
	expect(request{Op: "forget", Email: "other@icloud.com"}, "changed")
	expect(request{Op: "forget", Email: testAddress}, "")
	if r := a2.handle(ctx, q); r.Error != "changed" || !previous.closed {
		t.Fatal("other session remained signed in", r)
	}
	if v.c.password != "" {
		t.Fatal("password persisted after forget")
	}
}
func TestOriginChecks(t *testing.T) {
	v := &testVault{c: credential{testAddress, dummy, 2}}
	p := &localPage{host: "127.0.0.1:56789", token: "private", a: &app{vault: v}}
	url := "http://" + p.host
	post := func(host, origin, token, typ, body string, want int) {
		t.Helper()
		req := httptest.NewRequest("POST", url+"/api", strings.NewReader(body))
		req.Host = host
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", typ)
		req.Header.Set("X-Mail-Session", token)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, req)
		if w.Code != want || strings.Contains(w.Body.String(), dummy) || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal(w)
		}
		if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Fatal("missing protection")
		}
		if want == 200 && !strings.Contains(w.Body.String(), testAddress) {
			t.Fatal(w)
		}
	}
	const typ = "application/json"
	const data = `{"op":"state"}`
	post(p.host, url, p.token, typ, data, 200)
	post(p.host, "https://example.org", p.token, typ, data, 403)
	post("example.org", url, p.token, typ, data, 403)
	post(p.host, url, "", typ, data, 403)
	post(p.host, url, p.token, "text/plain", data, 403)
	post(p.host, url, p.token, typ, strings.Repeat("z", requestLimit+1), 413)
}

func TestNativeFrames(t *testing.T) {
	a := &app{vault: &testVault{c: credential{testAddress, dummy, 2}}}
	var in, out bytes.Buffer
	for _, req := range []string{`{"op":"state"}`, `{"op":"password"}`} {
		binary.Write(&in, binary.LittleEndian, uint32(len(req)))
		in.WriteString(req)
	}
	binary.Write(&in, binary.LittleEndian, uint32(0xffffffff))
	native(a, &in, &out)
	if bytes.Contains(out.Bytes(), []byte(dummy)) {
		t.Fatal("secret returned")
	}
	for _, want := range []response{{Email: testAddress}, {Error: "input"}} {
		var n uint32
		var r response
		if binary.Read(&out, binary.LittleEndian, &n) != nil || json.Unmarshal(out.Next(int(n)), &r) != nil || r.Email != want.Email || r.Error != want.Error {
			t.Fatal(r)
		}
	}
	if out.Len() != 0 {
		t.Fatal("extra frame")
	}
}

func TestSendReplay(t *testing.T) {
	a := &app{vault: &testVault{c: credential{testAddress, dummy, 1}}}
	defer a.disconnect()
	// An invalid recipient stops the first request before any network I/O.
	q := request{Op: "send", Email: testAddress, SendID: "one", Compose: &outgoing{To: "invalid"}}
	if r := a.handle(context.Background(), q); r.Error != "recipient" {
		t.Fatal(r.Error)
	}
	if r := a.handle(context.Background(), q); r.Error != "uncertain" {
		t.Fatal("replay reached sender", r.Error)
	}
	q.SendID = "different"
	if r := a.handle(context.Background(), q); r.Error != "recipient" {
		t.Fatal("different action blocked", r.Error)
	}
}
