package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestProxySelection(t *testing.T) {
	for _, tc := range []struct{ settings, except, want string }{
		{"127.0.0.1:7890", "<local>", "http://127.0.0.1:7890"},
		{"http=proxy:8080;https=secure:8123", "*.local;*.elsewhere.test", "http://secure:8123"},
		{"http=proxy:8080", "", ""},
		{"socks5://localhost:1080", "", "socks5://localhost:1080"},
		{"example.org:80", "*.EXAMPLE.ORG; <local>", ""},
		{"proxy:8080", "https://images.example.org:443", ""},
	} {
		u, err := manualProxy("images.example.org", tc.settings, tc.except)
		got := ""
		if u != nil {
			got = u.String()
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: got %s, %v", tc.settings, got, err)
		}
	}
	for _, bad := range []string{"ftp://server", "file:///bad", "http://proxy:wrong", "http://proxy/extra"} {
		if _, err := manualProxy("images.example.org", bad, ""); err == nil {
			t.Fatal("invalid proxy accepted")
		}
	}
}

func TestProxyTunnelScope(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		if r.Method != "CONNECT" || r.Host != "images.example.org:443" || r.Referer() != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected tunnel request")
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	routes := newImageRoutes()
	routes.choose = func(*http.Request) (*url.URL, error) { return url.Parse(server.URL) }
	client := &http.Client{Transport: routes}
	for _, h := range []string{"localhost", "127.1", "127.0.0.1", "192.168.1.1", "[::ffff:127.0.0.1]", "169.254.169.254", "169。254。169。254", "test.LOCAL.", "test.localhost", "0x7f.0x0.0x0.0x1"} {
		_, why := getImage(context.Background(), client, source{"a", "https://" + h + "/a"})
		if why != "blocked" {
			t.Errorf("unsafe address %s: %s", h, why)
		}
	}
	if attempts.Load() != 0 {
		t.Fatal("tunnel to local address")
	}
	_, why := getImage(context.Background(), client, source{"a", "https://images.example.org/a?private=1"})
	if attempts.Load() != 1 || why != "network" {
		t.Fatal("proxy not used as expected", why)
	}
}

func TestPublicCache(t *testing.T) {
	const uri = "https://images.example.org/common.png"
	png, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVQYV2NgYAAAAAMAASsJTYQAAAAASUVORK5CYII=")
	pack := func(address string) ([]byte, string) {
		data, _ := json.Marshal(publicCache{address: publicImage{PNG: png, Expires: 500}})
		digest := sha256.Sum256(data)
		return data, hex.EncodeToString(digest[:])
	}
	data, check := pack(uri)
	c := verifyCache(data, check)
	if !bytes.Equal(c.lookup(uri, 499), png) || c.lookup(uri, 500) != nil || c.lookup(uri+"?user=demo", 100) != nil {
		t.Fatal("wrong cache key or expiry")
	}
	if verifyCache(append(data, ' '), check) != nil {
		t.Fatal("modified file accepted")
	}
	for _, address := range []string{"https://localhost/i.png", "http://images.example.org/p.png", uri + "?user=demo", uri + "#tag"} {
		if verifyCache(pack(address)) != nil {
			t.Error("invalid entry accepted")
		}
	}
}

func TestIndependentImageRetries(t *testing.T) {
	v := renderMail(`<table><tr><td background=https://images.example.org/bg.png><img src=https://images.example.org/photo.png width=60%><img src=https://images.example.org/photo.png width=100%><img src=https://other.example.org/icon width=24></td></tr></table>`, "", nil)
	if len(v.Remote) != 3 || strings.Count(v.HTML, v.Remote[1]) != 2 {
		t.Fatal("expected one handle for both widths")
	}
	data, _ := json.Marshal(v)
	if strings.Contains(string(data), "example.org") {
		t.Fatal("leaked source address")
	}
	cred := credential{testAddress, dummy, 1}
	a := &app{vault: &testVault{c: cred}, account: cred.email, version: 1,
		images: &imageQueue{folder: "INBOX", uid: 3, validity: 4, ticket: v.Ticket, sources: v.remote}}
	q := request{Op: "pictures", Email: testAddress, UID: 3, Validity: 4, Ticket: v.Ticket, Keys: v.Remote}
	var calls atomic.Int32
	var restored atomic.Bool
	client := &http.Client{Transport: fixtureTransport(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		if req.URL.Path == "/icon" && !restored.Load() {
			return nil, context.DeadlineExceeded
		}
		png, _ := base64.StdEncoding.DecodeString(pixel64)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(png)), Header: http.Header{}}, nil
	})}
	ctx := context.Background()
	first := a.handle(ctx, q)
	first.loadBatch(ctx, client)
	if len(first.Images) != 2 || len(first.Failures) != 1 || first.Failures[0].Reason != "timeout" || first.Failures[0].Key != v.Remote[2] {
		t.Fatal(first)
	}
	for _, bad := range [][]string{nil, {"https://images.example.org/another.png"}, {v.Remote[0], v.Remote[0]}, {v.Remote[1], "other"}} {
		q.Keys = bad
		if r := a.handle(ctx, q); r.Error != "input" || len(r.batch) != 0 {
			t.Fatal("invalid batch accepted")
		}
	}
	restored.Store(true)
	q.Keys = []string{first.Failures[0].Key}
	retry := a.handle(ctx, q)
	retry.loadBatch(ctx, client)
	if calls.Load() != 4 || len(retry.Images) != 1 || retry.Images[0].Key != v.Remote[2] {
		t.Fatal("expected only one retry")
	}
	q.Ticket = "other"
	if a.handle(ctx, q).Error != "missing" {
		t.Fatal("stale view allowed")
	}
	q.Ticket = v.Ticket
	a.disconnect()
	if a.handle(ctx, q).Error != "missing" {
		t.Fatal("disconnected view allowed")
	}
}

func TestNoPersistentImageCache(t *testing.T) {
	const address = "https://images.example.org/banner"
	var hits int
	client := &http.Client{Transport: fixtureTransport(func(r *http.Request) (*http.Response, error) {
		hits++
		gif, _ := base64.StdEncoding.DecodeString(pixel64)
		return &http.Response{StatusCode: 200, Request: r, Header: http.Header{"Cache-Control": {"public, max-age=600"}}, Body: io.NopCloser(bytes.NewReader(gif))}, nil
	})}
	cache := &imageCache{}
	for _, key := range []string{"first", "second"} {
		p, err := fetchImage(context.Background(), client, source{key, address}, cache)
		if err != "" || p.Key != key || p.Type != "image/gif" {
			t.Fatal(p, err)
		}
	}
	if hits != 1 {
		t.Fatal("same artwork loaded twice")
	}
	if cache.lookup(source{"other", address + "?recipient=1"}).Type != "" {
		t.Fatal("URL mismatch")
	}
	if cache.entries[0].until.After(time.Now().Add(keepFor)) {
		t.Fatal("excessive TTL")
	}
	cache.entries[0].until = time.Now().Add(-time.Second)
	if cache.lookup(source{"a", address}).Type != "" {
		t.Fatal("stale image reused")
	}
	for _, cc := range []string{"", "no-cache, max-age=300", "no-store, max-age=30", "private, max-age=60", "max-age=0", "max-age=5"} {
		now := time.Now()
		if imageExpiry(http.Header{"Cache-Control": {cc}, "Age": {"10"}}, now).After(now) {
			t.Error("bad expiry for", cc)
		}
	}
}

func TestImageRedirectPolicy(t *testing.T) {
	for _, address := range []string{"http://images.example.org:80/img", "https://images.example.org/img"} {
		r, _ := http.NewRequest("GET", address, nil)
		r.Header.Set("Referer", "https://example.org")
		if imageClient.CheckRedirect(r, nil) != nil || r.URL.String() != "https://images.example.org/img" || r.Referer() != "" {
			t.Fatal("unable to upgrade image redirect")
		}
	}
	for _, address := range []string{"http://127.0.0.1:80/file", "http://localhost/img", "https://a.example.org:444/img", "file:///x"} {
		r, _ := http.NewRequest("GET", address, nil)
		if imageClient.CheckRedirect(r, nil) == nil {
			t.Fatal("unsafe redirect accepted")
		}
	}
	if imageError(dnsImage) != "dns" || imageError(blockedImage) != "blocked" || imageError(invalidProxy) != "proxy" {
		t.Fatal("failure misclassified")
	}
}

func TestPicturesCancelOnlyCurrentTicket(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	view, stop := context.WithCancel(context.Background())
	c := credential{testAddress, dummy, 1}
	a := &app{vault: &testVault{c: c}, account: c.email, version: 1,
		images: &imageQueue{ctx: view, cancel: stop, folder: "INBOX", uid: 5, validity: 9, ticket: "new", sources: []source{{"pic", "https://test.example.org/inside"}}}}
	defer a.disconnect()
	q := request{Op: "pictures", UID: 5, Validity: 9, Email: testAddress, Ticket: "new", Keys: []string{"pic"}}
	r := a.handle(ctx, q)
	start, done := make(chan struct{}), make(chan struct{})
	client := &http.Client{Transport: fixtureTransport(func(req *http.Request) (*http.Response, error) {
		close(start)
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}
	go func() { r.loadBatch(ctx, client); close(done) }()
	select {
	case <-start:
	case <-ctx.Done():
		t.Fatal("no image fetch")
	}
	q.Op = "cancelPictures"
	q.Ticket = "previous"
	a.handle(ctx, q)
	if view.Err() != nil {
		t.Fatal("old view canceled new images")
	}
	q.Ticket = "new"
	a.handle(ctx, q)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("old fetch left running")
	}
	if r.Error != "cancel" || len(r.Images) != 0 || len(r.Failures) != 0 || a.images != nil {
		t.Fatal("stale picture response")
	}
}

func TestSyntheticImageIP(t *testing.T) {
	fake := netip.MustParseAddr("198.18.0.4")
	for _, host := range []string{"assets.example.org", "media.example.net", "xn--fsq.example.com"} {
		if ip, ok := syntheticImageIP(host, []netip.Addr{fake}); !ok || ip != fake {
			t.Fatal(host)
		}
	}
	if publicIP(fake) || safeHost(fake.String()) {
		t.Fatal("synthetic address treated as public")
	}
	for _, host := range []string{"localhost", "internal.lan", "198.18.0.9", "mail.local", "192.168.1.1", "::ffff:7f00:1", "10.0.0.1."} {
		if _, ok := syntheticImageIP(host, []netip.Addr{fake}); ok {
			t.Fatal(host)
		}
	}
	for _, raw := range []string{"198.18.0.0", "198.18.0.1", "198.18.0.2", "198.18.0.3", "198.18.255.255", "198.20.0.1", "0.0.0.0", "10.0.0.7", "127.0.0.1", "192.168.1.1", "169.254.169.254", "::1", "fc00::1"} {
		ip := netip.MustParseAddr(raw)
		for _, ips := range [][]netip.Addr{{ip}, {ip, fake}, nil} {
			if _, ok := syntheticImageIP("cdn.example.org", ips); ok {
				t.Error(raw)
			}
		}
	}
}

func TestPictureQueueOnlyIncludesArtwork(t *testing.T) {
	v := renderMail(`<style>
        @font-face {font-family:Demo; src:url("https://fonts.example.org/font?id=1") format("woff2")}
        @font-face{src:url(https://assets.example.org/cloud.woff2)}
        .hero{background-image:url(//cdn.example.org/panel)}
        </style>
        <img src="https://new.example.org/logo@2x.png" width="140" height="42">
        <img src="https://new.example.org/open?r=one" width="1" height="1">
        <img src="https://new.example.org/open?r=two" style="height:1px!important;width: 1px !important;">
        <img src="https://new.example.org/banner" width="1" height="1" style="width:60%;height:auto" srcset="//images.example.org/full.webp 2x">
        <img src="https://images.example.org/strip.svg.png" width="1" height="30">
        <img src="https://cdn.example.org/panel" width="60%">`, "", nil)
	if v == nil || len(v.remote) != 5 || len(v.Remote) != 5 {
		t.Fatalf("wrong image queue: %+v", v)
	}
	for _, img := range v.remote {
		if strings.Contains(img.address, "open?") || strings.Contains(img.address, "font") || strings.Contains(img.address, "woff") {
			t.Error("non-artwork queued")
		}
	}
	if strings.Contains(v.HTML, "example.org") || strings.Contains(v.HTML, "@font-face") {
		t.Fatal("unfiltered network URL in frame")
	}
}
