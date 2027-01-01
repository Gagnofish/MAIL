package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestBrowserTabSession(t *testing.T) {
	a := &app{vault: &testVault{c: credential{testAddress, dummy, 1}}, language: "zh-CN"}
	browser, pipe := net.Pipe()
	defer browser.Close()
	browser.SetDeadline(time.Now().Add(8 * time.Second))
	done := make(chan struct{})
	go func() { defer close(done); defer pipe.Close(); native(a, pipe, pipe) }()
	if !writeFrame(browser, []byte(`{"op":"openWeb"}`)) {
		t.Fatal("launch")
	}
	read := func() map[string]string {
		t.Helper()
		var size uint32
		if binary.Read(browser, binary.LittleEndian, &size) != nil || size > 2048 {
			t.Fatal("invalid signal")
		}
		var event map[string]string
		if json.NewDecoder(io.LimitReader(browser, int64(size))).Decode(&event) != nil {
			t.Fatal("signal")
		}
		return event
	}
	event := read()
	addr, err := url.Parse(event["url"])
	if err != nil || event["event"] != "open" || addr.Hostname() != "127.0.0.1" || addr.Path != "/mail" || len(addr.Fragment) < 24 || addr.RawQuery != "" {
		t.Fatal("wrong handoff")
	}
	origin := "http://" + addr.Host
	client := &http.Client{Timeout: 3 * time.Second}
	post := func(route, source, key, body string, status int) []byte {
		t.Helper()
		req, _ := http.NewRequest("POST", origin+route, strings.NewReader(body))
		req.Header.Set("Origin", source)
		req.Header.Set("Content-Type", "application/json")
		if route == "/start" {
			req.Header.Set("X-Mail-Launch", key)
		} else {
			req.Header.Set("X-Mail-Session", key)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != status || resp.Header.Get("Access-Control-Allow-Origin") != "" || bytes.Contains(data, []byte(dummy)) {
			t.Fatalf("unexpected %s status: %d", route, resp.StatusCode)
		}
		return data
	}
	page, err := client.Get(origin + "/mail")
	if err != nil {
		t.Fatal(err)
	}
	content, _ := io.ReadAll(page.Body)
	page.Body.Close()
	if page.Header.Get("Cross-Origin-Embedder-Policy") != "credentialless" || page.Header.Get("Cache-Control") != "no-store" || bytes.Contains(content, []byte(addr.Fragment)) || bytes.Contains(content, []byte(testAddress)) {
		t.Fatal("unsafe reader page")
	}
	post("/start", "https://example.org", addr.Fragment, "", 403)
	post("/start", origin, "bad", "", 403)
	var key map[string]string
	if json.Unmarshal(post("/start", origin, addr.Fragment, "", 200), &key) != nil || len(key["session"]) != 64 ||
		key["email"] != testAddress || key["language"] != "zh-CN" || key["error"] != "" {
		t.Fatal("session")
	}
	post("/start", origin, addr.Fragment, "", 403)
	const probe = `{"op":"state"}`
	post("/api", origin, addr.Fragment, probe, 403)
	post("/api", "https://example.org", key["session"], probe, 403)
	post("/api", origin, key["session"], `{"op":"setup"}`, 403)
	post("/api", origin, key["session"], `{"op":"leave"}`, 200)
	if !bytes.Contains(post("/api", origin, key["session"], probe, 200), []byte(testAddress)) {
		t.Fatal("lost session on reload")
	}
	signal := make(chan string, 1)
	go func() {
		var frameSize uint32
		var message map[string]string
		if binary.Read(browser, binary.LittleEndian, &frameSize) == nil && frameSize < 2048 {
			json.NewDecoder(io.LimitReader(browser, int64(frameSize))).Decode(&message)
		}
		signal <- message["event"]
	}()
	post("/api", origin, key["session"], `{"op":"webLogin"}`, 200)
	if <-signal != "login" {
		t.Fatal("login not returned to extension")
	}
	browser.Close()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("tab left a listener")
	}
	if c, err := net.DialTimeout("tcp", addr.Host, time.Second); err == nil {
		c.Close()
		t.Fatal("listener still open")
	}
}

func TestWebAccountBoundary(t *testing.T) {
	original := &testVault{c: credential{testAddress, dummy, 1}}
	v := tabVault{original, testAddress, 1}
	original.c.version++
	if c, _ := v.load(); c.email != "" || c.password != "" {
		t.Fatal("reader inherited changed credential")
	}
	if v.forget() == nil || original.c.email == "" {
		t.Fatal("removed another session")
	}
	if v.save(credential{}) == nil {
		t.Fatal("reader replaced credential")
	}
}

func TestClaimRechecksOriginalAccount(t *testing.T) {
	for _, next := range []credential{{}, {testAddress, dummy, 2}, {"other@icloud.com", dummy, 1}} {
		store := &testVault{c: next}
		a := &app{vault: tabVault{store, testAddress, 1}, language: "en"}
		p := &localPage{a: a, host: "127.0.0.1:64500", token: "session", tab: &webTab{launch: "once"}}
		r := httptest.NewRequest("POST", "http://"+p.host+"/start", nil)
		r.Header.Set("Origin", "http://"+p.host)
		r.Header.Set("X-Mail-Launch", "once")
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		var state map[string]string
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &state) != nil ||
			state["session"] != "session" || state["email"] != "" || strings.Contains(w.Body.String(), dummy) {
			t.Fatal("stale tab received another account's details")
		}
	}
}

func TestArtworkBoundary(t *testing.T) {
	for _, addr := range []string{
		"https://www.gstatic.com/images/branding/googlelogo/2x/googlelogo_color_74x24dp.png",
		"https://avatars.githubusercontent.com/u/123?s=32&v=4",
		"https://services.google.com/fh/files/emails/image.png",
	} {
		if publicArtwork(addr) != addr {
			t.Error("missing static asset", addr)
		}
	}
	for _, addr := range []string{
		"https://www.gstatic.com.example.org/logo.png",
		"https://www.gstatic.com:8443/logo.png",
		"https://www.gstatic.com/a.png?user=test",
		"http://www.gstatic.com/asset.png",
		"https://www.gstatic.com/foo/../bar.png",
		"https://www.gstatic.com/%2Flogo.png",
		"https://www.google.com/other/logo.png",
		"https://avatars.githubusercontent.com/u/12?user=1",
		"https://avatars.githubusercontent.com/u/12?v=foo",
		"https://github.com/notifications/beacon/123.gif",
		"https://127.0.0.1/logo.png",
		"https://www.gstatic.com@localhost/logo.png",
	} {
		if publicArtwork(addr) != "" {
			t.Error("unexpected public route", addr)
		}
	}
}
