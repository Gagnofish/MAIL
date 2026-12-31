package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"
)

const pixel64 = "R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw=="

func TestLetterViews(t *testing.T) {
	raw := "MIME-Version: 1.0\r\nContent-Type: multipart/related; boundary=outer\r\n\r\n" +
		"--outer\r\nContent-Type: multipart/alternative; boundary=inner\r\n\r\n" +
		"--inner\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nplain\r\n" +
		"--inner\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" +
		`<html><head><style>.bg {background-image:url('cid:photo%40mail')} @media(max-width:640px){.bg{width:100%}}</style></head><body bgcolor="#123456"><table><tr><td class="bg" background="https://cdn.example.org/bg.png"><img src="cid:photo@mail"><img src="cid:photo@mail"><img src="small.jpg"><a href="https://apple.com/">查看</a>图文</td></tr></table></body></html>` +
		"\r\n--inner--\r\n--outer\r\nContent-Type: image/gif\r\nContent-ID: <photo@mail>\r\nContent-Transfer-Encoding: base64\r\nContent-Disposition: inline\r\n\r\n" + pixel64 +
		"\r\n--outer\r\nContent-Type: image/gif\r\nContent-Location: small.jpg\r\nContent-Transfer-Encoding: base64\r\n\r\n" + pixel64 +
		"\r\n--outer\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=doc.pdf\r\n\r\nfile\r\n--outer--\r\n"
	r := parseMail([]byte(raw), false, request{Op: "read"})
	if r.Body != "plain" || r.View == nil || len(r.View.Images) != 2 || len(r.View.remote) != 1 || len(r.View.Remote) != 1 || len(r.Mail.Files) != 1 {
		t.Fatalf("bad multipart result: %+v, %+v", r.Mail, r.View)
	}
	h := r.View.HTML
	for _, s := range []string{`bgcolor="#123456"`, `class="bg"`, `<table>`, `@media`, "图文", "noopener noreferrer", "Content-Security-Policy"} {
		if !strings.Contains(h, s) {
			t.Errorf("missing %s in %s", s, h)
		}
	}
	if strings.Count(h, r.View.Images[0].Key) != 3 || strings.Contains(h, "cdn.example.org") {
		t.Fatal(h)
	}
	attach := parseMail([]byte(raw), false, request{Op: "download", Part: r.Mail.Files[0].Part})
	if attach.File == nil || string(attach.File.Data) != "file" {
		t.Fatal("lost attachment")
	}
}
func TestNoActiveContent(t *testing.T) {
	v := renderMail(`<script>alert(1)</script><style>p{color:blue}</style><body onload=bad()><form action="https://a.example"><input type=password></form><iframe srcdoc="text"></iframe><meta http-equiv=refresh content="0;https://a.example"><img onerror="bad()" src="javascript:bad()"><svg onload=bad()></svg><a href="javascript:bad()">no</a><p style="background:url(https://cdn.example.org/a.png)">ok</p></body>`, "", nil)
	if v == nil || len(v.remote) != 1 {
		t.Fatal(v)
	}
	for _, bad := range []string{"<script", "<iframe", "<svg", "onerror", "bad()", "<input", "<form", "http-equiv=\"refresh", "javascript:", "https://cdn.example.org/"} {
		if strings.Contains(v.HTML, bad) {
			t.Error(bad, v.HTML)
		}
	}
	if !strings.Contains(v.HTML, "p{color:blue}") || strings.Index(v.HTML, "p{color:blue}") < strings.Index(v.HTML, "Content-Security-Policy") {
		t.Fatal(v.HTML)
	}
}

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
func TestExternalImages(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "::1", "::ffff:10.0.0.1", "0.0.0.0", "192.168.1.9", "169.254.169.254", "172.20.0.5", "100.64.1.2", "fc00::1", "fe80::1", "ff00::1"} {
		if publicIP(netip.MustParseAddr(s)) {
			t.Errorf("not public: %s", s)
		}
	}
	calls := 0
	client := &http.Client{Transport: fixtureTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Scheme != "https" || req.Method != "GET" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" || req.Referer() != "" {
			t.Fatal("unexpected request")
		}
		data, _ := base64.StdEncoding.DecodeString(pixel64)
		if req.URL.Path == "/html" {
			data = []byte("<html>text</html>")
		}
		return &http.Response{Body: io.NopCloser(bytes.NewReader(data)), StatusCode: 200, Header: make(http.Header)}, nil
	})}
	for _, u := range []string{"file:///abc", "https://127.0.0.1/a", "https://localhost/a", "http://test.internal/a", "https://a.example:99/a", "https://user@a.example/a", "https://[::1]/a"} {
		if pic, why := getImage(context.Background(), client, source{"key", u}); pic.Type != "" || why != "blocked" {
			t.Fatal(u)
		}
	}
	if calls != 0 {
		t.Fatal("blocked URLs contacted")
	}
	if got, _ := getImage(context.Background(), client, source{"key", "http://cdn.example.org/a"}); got.Type != "image/gif" || got.Key != "key" {
		t.Fatal(got)
	}
	if pic, why := getImage(context.Background(), client, source{"key", "https://cdn.example.org/html"}); pic.Type != "" || why != "format" {
		t.Fatal("html accepted")
	}
	q := imageQueue{folder: "INBOX", ticket: "test", uid: 1, validity: 2, sources: []source{{"a", "https://cdn.example.org/a"}}}
	req := request{Folder: "INBOX", Ticket: "test", UID: 1, Validity: 2}
	if !q.matches(req) {
		t.Fatal("message not accepted")
	}
	req.UID = 2
	if q.matches(req) {
		t.Fatal("wrong message accepted")
	}
	r := q.selectKeys([]string{"a"})
	r.loadBatch(context.Background(), client)
	if len(r.Images) != 1 || len(r.Failures) != 0 || r.Images[0].Key != "a" {
		t.Fatal(r)
	}
}

func TestPlainTextWithPhoto(t *testing.T) {
	raw := "Content-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\nContent-Type: text/plain\r\n\r\n<fake>hello\r\n--x\r\nContent-Disposition: inline\r\nContent-Type: image/gif\r\nContent-Transfer-Encoding: base64\r\n\r\n" + pixel64 + "\r\n--x--\r\n"
	r := parseMail([]byte(raw), false, request{Op: "read"})
	if r.View == nil || len(r.View.Images) != 1 || !strings.Contains(r.View.HTML, "&lt;fake&gt;hello") || !strings.Contains(r.View.HTML, "<img ") {
		t.Fatal(r.View)
	}
}
