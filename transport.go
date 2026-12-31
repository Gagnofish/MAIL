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

// Native messaging is used only for the optional Edge extension.
// The browser launches this process with private pipes. No listener is needed.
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
	// Mailbox operations are issued in order. Image requests and Seen
	// acknowledgements run outside the pipe reader, so a slow image cannot
	// hold up a later click. Keep multi-frame replies together.
	var output sync.Mutex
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
	for {
		var n uint32
		if binary.Read(in, binary.LittleEndian, &n) != nil || n == 0 || n > requestLimit {
			return
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(in, b); err != nil {
			return
		}
		call, r := a.prepare(ctx, b)
		clear(b)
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
	a           *app
	host, token string
	last        atomic.Int64
}

func (p *localPage) touch() { p.last.Store(time.Now().Unix()) }

func (p *localPage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; frame-src 'self'; connect-src 'self'; frame-ancestors 'none'; form-action 'none'; base-uri 'none'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	if r.Host != p.host {
		w.WriteHeader(http.StatusForbidden)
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
		w.Write(p.a.dispatch(r.Context(), data))
		p.touch()
		return
	}
	if r.Method != "GET" {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	path := r.URL.Path
	if path == "/" {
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
func portable(a *app, open func(string) error) error {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer l.Close()
	var key [32]byte
	rand.Read(key[:])
	p := &localPage{a: a, host: l.Addr().String(), token: hex.EncodeToString(key[:])}
	p.touch()
	s := &http.Server{Handler: p, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		IdleTimeout: 45 * time.Second, MaxHeaderBytes: 8192}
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
