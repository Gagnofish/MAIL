package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed NOTICES.txt edge/index.html edge/app.js edge/style.css edge/*.svg edge/*.png edge/manifest.json edge/open.js
var assets embed.FS

const (
	extensionOrigin = "chrome-extension://agcnhjkkojeofegngaamdoppigaopkae/"
	hostName        = "local.icloud.mail"
	requestLimit    = 18 << 20
)

// Only the registered extension can launch a browser session. Retain the
// private RPC transport for sign-in, older tabs and loopback failures.
func native(a *app, in io.Reader, out io.Writer) {
	// The upload expiry timer may run even after the reader reaches EOF.
	defer func() {
		a.Lock()
		defer a.Unlock()
		a.disconnect()
	}()
	ctx, cancel := context.WithCancel(context.Background())
	var writers sync.WaitGroup
	defer writers.Wait()
	defer cancel()
	// Keep legacy commands in order. Give numbered clicks their own slots:
	// the newer selection must reach readClick while an older FETCH waits,
	// even if every image/receipt worker is occupied.
	var output sync.Mutex
	clicks := make(chan struct{}, 2)
	polls := make(chan struct{}, 1)
	background := make(chan struct{}, 10)
	send := func(call uint64, r response) bool {
		data := r.encode(ctx)
		output.Lock()
		defer output.Unlock()
		if call != 0 {
			data, _ = json.Marshal(struct {
				Call   uint64          `json:"call"`
				Result json.RawMessage `json:"result"`
			}{call, data})
		}
		return writeReply(out, data)
	}
	for first := true; ; first = false {
		var n uint32
		if binary.Read(in, binary.LittleEndian, &n) != nil || n == 0 || n > requestLimit {
			return
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(in, b); err != nil {
			return
		}
		if first && n < 256 {
			var hello struct{ Op string }
			if json.Unmarshal(b, &hello) == nil && hello.Op == "openWeb" {
				serveTab(a, in, out)
				return
			}
		}
		var q request
		err := json.Unmarshal(b, &q)
		clear(b)
		call := q.Call
		if err == nil && call != 0 && (q.inboxPoll() || (q.Op == "expand" && q.WaitRows)) {
			select {
			case polls <- struct{}{}:
				writers.Go(func() {
					defer func() { <-polls }()
					if ctx.Err() == nil {
						r := a.handle(ctx, q)
						if ctx.Err() == nil && !send(call, r) {
							cancel()
						}
					}
				})
			default:
				if !send(call, response{Warning: "busy"}) {
					return
				}
			}
			continue
		}
		if err == nil && q.Op == "read" && q.Pick != 0 && call != 0 {
			// Backpressure only while both slots are occupied. Never reject
			// the newest selection just because an older one is winding down.
			select {
			case clicks <- struct{}{}:
			case <-ctx.Done():
				return
			}
			writers.Go(func() {
				defer func() { <-clicks }()
				if ctx.Err() != nil {
					return
				}
				r := a.handle(ctx, q)
				if ctx.Err() == nil && !send(call, r) {
					cancel()
				}
			})
			continue
		}
		r := fail("input")
		if err == nil {
			r = a.handle(ctx, q)
		}
		if call != 0 && (r.updateWork != nil || r.checkSeen != nil || len(r.batch) > 0) {
			select {
			case background <- struct{}{}:
				writers.Add(1)
				go func() {
					defer writers.Done()
					defer func() { <-background }()
					if !send(call, r) {
						cancel()
					}
				}()
				continue
			default:
				r = fail("network")
			}
		}
		if ctx.Err() != nil || !send(call, r) {
			return
		}
	}
}

func writeReply(out io.Writer, reply []byte) bool {
	if len(reply) <= 900000 {
		return writeFrame(out, reply)
	}
	// Edge limits each native-to-browser frame to 1 MiB.
	for len(reply) > 0 {
		size := min(len(reply), 600000)
		data := base64.StdEncoding.EncodeToString(reply[:size])
		reply = reply[size:]
		end := "false"
		if len(reply) == 0 {
			end = "true"
		}
		if !writeFrame(out, []byte(`{"chunk":"`+data+`","end":`+end+`}`)) {
			return false
		}
	}
	return true
}

func writeFrame(w io.Writer, b []byte) bool {
	if binary.Write(w, binary.LittleEndian, uint32(len(b))) != nil {
		return false
	}
	n, err := w.Write(b)
	return err == nil && n == len(b)
}

type localPage struct {
	tab         *webTab
	a           *app
	host, token string
	last        atomic.Int64
}

func (p *localPage) touch() { p.last.Store(time.Now().Unix()) }

func (p *localPage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-DNS-Prefetch-Control", "off")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; frame-src 'self'; connect-src 'self'; frame-ancestors 'none'; form-action 'none'; base-uri 'none'")
	if p.tab != nil && r.URL.Path == "/mail" {
		// On supported browsers, omit credentials for cross-origin no-cors
		// image loads. The mail iframe itself still blocks every remote URL.
		h.Set("Cross-Origin-Embedder-Policy", "credentialless")
		h.Set("Content-Security-Policy", strings.Replace(h.Get("Content-Security-Policy"),
			"img-src 'self' data: blob:;", "img-src 'self' data: blob: https://www.gstatic.com https://ssl.gstatic.com https://www.google.com/images/branding/ https://services.google.com/fh/files/emails/ https://avatars.githubusercontent.com;", 1))
	}
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	if r.Host != p.host {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if p.tab != nil && r.URL.Path == "/start" {
		p.claim(w, r)
		return
	}
	if r.URL.Path == "/api" {
		if r.Method != "POST" || r.Header.Get("Origin") != "http://"+p.host ||
			r.Header.Get("Content-Type") != "application/json" ||
			subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Mail-Session")), []byte(p.token)) != 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, requestLimit))
		if err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		p.touch()
		h.Set("Content-Type", "application/json")
		defer clear(data)
		if p.tab != nil {
			p.serveTabAPI(w, r, data)
		} else {
			w.Write(p.a.dispatch(r.Context(), data))
		}
		p.touch()
		return
	}
	if r.Method != "GET" {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	path := r.URL.Path
	if path == "/" || (p.tab != nil && path == "/mail") {
		path = "/index.html"
	}
	ext := map[string]string{".js": "text/javascript", ".html": "text/html", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png"}
	pos := strings.LastIndex(path, ".")
	if pos < 0 || ext[path[pos:]] == "" {
		http.NotFound(w, r)
		return
	}
	b, err := assets.ReadFile("edge" + path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	h.Set("Content-Type", mime.FormatMediaType(ext[path[pos:]], nil))
	w.Write(b)
}

// The executable opens a fresh, unguessable page session. Only the fragment
// contains the random capability. The web app immediately removes it.
func localServer(a *app) (net.Listener, *localPage, *http.Server, error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, nil, nil, err
	}
	var key [32]byte
	rand.Read(key[:])
	p := &localPage{a: a, host: l.Addr().String(), token: hex.EncodeToString(key[:])}
	p.touch()
	s := &http.Server{Handler: p, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		IdleTimeout: 45 * time.Second, MaxHeaderBytes: 8192}
	return l, p, s, nil
}

func portable(a *app, open func(string) error) error {
	l, p, s, err := localServer(a)
	if err != nil {
		return err
	}
	defer l.Close()
	defer s.Close()
	done := make(chan error, 1)
	go func() { done <- s.Serve(l) }()
	if err := open("http://" + p.host + "/#" + p.token); err != nil {
		return err
	}
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-tick.C:
			if time.Since(time.Unix(p.last.Load(), 0)) > 3*time.Minute && a.TryLock() {
				a.disconnect()
				a.Unlock()
				return nil
			}
		}
	}
}
