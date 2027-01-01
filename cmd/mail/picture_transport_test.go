package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDeferredPictures(t *testing.T) {
	vault := &testVault{c: credential{testAddress, dummy, 1}}
	a := &app{vault: vault, account: testAddress, version: 1, box: &mockInbox{}}
	defer a.disconnect()
	p := &localPage{a: a, host: "127.0.0.1:6171", token: "test-only", tab: &webTab{}}
	p.tab.claimed.Store(true)
	small, _ := base64.StdEncoding.DecodeString(pixel64)
	large := append(bytes.Clone(small), make([]byte, 150<<10)...)
	kind := pictureType(small)
	v := renderMail(`<b>Hi</b><img src="cid:large"><img src="cid:small"><img src="cid:large"><img src="https://example.org/one">`, "",
		map[string]*picture{"small": {Data: small, Type: kind}, "large": {Data: large, Type: kind}})
	if v == nil || len(v.Images) != 2 || len(v.Remote) != 1 {
		t.Fatal("incomplete sample")
	}
	key, remote := v.Images[0].Key, v.Remote[0]
	q := request{Op: "pictures", Email: testAddress, Folder: "INBOX", UID: 15, Validity: 2, Ticket: v.Ticket, Keys: []string{key}}
	a.openPictures(q, v)
	encoded, err := json.Marshal(v)
	if err != nil || len(encoded) > 5000 || len(v.Images) != 1 || !bytes.Equal(v.Images[0].Data, small) ||
		len(v.Remote) != 2 || len(a.images.embedded) != 1 || !bytes.Contains(encoded, []byte(key)) || bytes.Contains(encoded, []byte("example.org")) {
		t.Fatal("wrong first paint", len(encoded))
	}
	for _, keys := range [][]string{{key, key}, {key, "invalid"}, {remote, remote}, {key, remote, key}} {
		r := a.images.selectKeys(keys)
		if r.Error != "input" || len(r.Images) != 0 || len(r.batch) != 0 {
			t.Fatal("bad or duplicate keys accepted")
		}
	}
	r := a.images.selectKeys([]string{key, remote})
	if len(r.Images) != 1 || len(r.batch) != 1 || r.batch[0].key != remote {
		t.Fatal("mixed batch")
	}
	post := func(req request, token string, binary bool) *httptest.ResponseRecorder {
		data, _ := json.Marshal(req)
		h := httptest.NewRequest("POST", "http://"+p.host+"/api", bytes.NewReader(data))
		h.Header.Set("Origin", "http://"+p.host)
		h.Header.Set("Content-Type", "application/json")
		h.Header.Set("X-Mail-Session", token)
		if binary {
			h.Header.Set("Accept", "image/*, application/json")
		}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, h)
		return w
	}
	if w := post(q, "wrong", true); w.Code != http.StatusForbidden || w.Body.Len() != 0 {
		t.Fatal("accepted without session")
	}
	w := post(q, p.token, true)
	if w.Code != 200 || w.Header().Get("Content-Type") != kind || !bytes.Equal(large, w.Body.Bytes()) ||
		w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("binary image mismatch or cacheable")
	}
	var old response
	if json.Unmarshal(post(q, p.token, false).Body.Bytes(), &old) != nil || len(old.Images) != 1 || !bytes.Equal(old.Images[0].Data, large) {
		t.Fatal("old client fallback failed")
	}
	for _, change := range []func(*request){func(r *request) { r.Ticket = "old" }, func(r *request) { r.UID++ }, func(r *request) { r.Validity++ }, func(r *request) { r.Folder = "Sent" }} {
		stale := q
		change(&stale)
		if w := post(stale, p.token, true); w.Header().Get("Content-Type") != "application/json" || !bytes.Contains(w.Body.Bytes(), []byte("missing")) {
			t.Fatal("bad ticket or view")
		}
	}
	pending := a.handle(t.Context(), q)
	a.handle(t.Context(), request{Op: "list", Email: testAddress, Folder: "INBOX", Reset: true})
	if a.images != nil || !bytes.Equal(pending.encode(t.Context()), []byte(`{"error":"cancel"}`)) {
		t.Fatal("sent photo after navigation")
	}
}
