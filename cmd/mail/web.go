package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// A launch grants access to just the account and vault generation that
// opened the tab. Re-authentication is handled by the extension, never by
// the HTTP page that third-party translation scripts can access.
type tabVault struct {
	vault
	email   string
	version int64
}

func (v tabVault) load() (credential, error) {
	c, err := v.vault.load()
	if c.email != v.email || c.version != v.version {
		return credential{}, err
	}
	return c, err
}

func (v tabVault) save(credential) error { return errAuth }

func (v tabVault) forget() error {
	c, err := v.load()
	if err != nil || c.email == "" {
		return errAuth
	}
	return v.vault.forget()
}

type webTab struct {
	launch  string
	claimed atomic.Bool
	notify  func(string)
	leaving atomic.Int64
	ready   sync.Once
}

func (p *localPage) claim(w http.ResponseWriter, r *http.Request) {
	t := p.tab
	if r.Method != "POST" || r.Header.Get("Origin") != "http://"+p.host ||
		subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Mail-Launch")), []byte(t.launch)) != 1 ||
		!t.claimed.CompareAndSwap(false, true) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	p.touch()
	w.Header().Set("Content-Type", "application/json")
	// A successful one-use claim is already bound to this tab's vault
	// generation. Include the same verified state as the subsequent POST
	// so a fresh favorite needs one fewer loopback round trip. A reload
	// still probes the vault, as does every mailbox request.
	state := p.a.handle(r.Context(), request{Op: "state"})
	json.NewEncoder(w).Encode(map[string]string{
		"session": p.token, "email": state.Email, "language": state.Language, "error": state.Error,
	})
}

func (p *localPage) serveTabAPI(w http.ResponseWriter, r *http.Request, data []byte) {
	var q request
	if !p.tab.claimed.Load() || json.Unmarshal(data, &q) != nil || q.Op == "setup" || q.AppPassword != "" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	switch q.Op {
	case "leave":
		// A reload follows with a fresh state request. A navigation away
		// releases the listener even if the browser keeps the tab open.
		p.tab.leaving.Store(time.Now().Unix())
		io.WriteString(w, "{}")
		return
	case "webLogin":
		p.tab.notify("login")
		io.WriteString(w, "{}")
		return
	case "state":
		p.tab.leaving.Store(0)
	}
	if q.Op == "download" && q.Chunked && q.Ticket == "" && q.Offset == 0 &&
		r.Header.Get("Accept") == "application/octet-stream, application/json" {
		q.target = &fileTarget{w: w}
	}
	resp := p.a.handle(r.Context(), q)
	if q.target != nil && q.target.started {
		if resp.Error != "" {
			// Do not terminate the chunked response successfully on a late
			// IMAP, decoder, account or network error. Edge rejects the read.
			panic(http.ErrAbortHandler)
		}
		return
	}
	// Only the normal authenticated POST may request picture bytes. No
	// image URLs, extra listeners, address parameters or GET access.
	if q.Op == "pictures" && len(q.Keys) == 1 && r.Header.Get("Accept") == "image/*, application/json" && resp.Error == "" {
		resp.loadBatch(r.Context(), imageClient)
		resp.batch, resp.viewCtx = nil, nil
		if len(resp.Images) == 1 {
			img := resp.Images[0]
			if img.Key == q.Keys[0] && img.Type != "" && pictureType(img.Data) == img.Type {
				w.Header().Set("Content-Type", img.Type)
				w.Write(img.Data)
				return
			}
		}
	}
	if resp.updateWork != nil {
		resp.Update = resp.updateWork(r.Context())
		resp.updateWork = nil
		if resp.Update != nil && resp.Update.State == "ready" {
			p.tab.ready.Do(func() { p.tab.notify("updated") })
		}
	}
	w.Write(resp.encode(r.Context()))
}

// The service worker keeps its native pipe for exactly this tab. The
// first frame is the only one which can start a loopback listener.
func serveTab(a *app, in io.Reader, out io.Writer) {
	language := a.interfaceLanguage()
	var mu sync.Mutex
	post := func(event string, addr string) bool {
		msg := map[string]string{"event": event, "url": addr}
		if event == "signin" || event == "open" {
			msg["language"] = language
		}
		b, _ := json.Marshal(msg)
		mu.Lock()
		defer mu.Unlock()
		return writeFrame(out, b)
	}
	c, err := a.vault.load()
	if err != nil || c.email == "" {
		post("signin", "")
		return
	}
	a.vault = tabVault{a.vault, c.email, c.version}
	l, p, s, err := localServer(a)
	if err != nil {
		post("unavailable", "")
		return
	}
	defer l.Close()
	defer s.Close()
	// Overlap DNS, TCP, TLS and IMAP authentication with Edge's navigation.
	// The one-use connection is bound to this vault generation and tab.
	if a.connect != nil && address.MatchString(c.email) && appPassword.MatchString(c.password) {
		dial, cancel := earlyDial(c, a.connect)
		defer cancel()
		a.connect = dial
	}
	t := &webTab{launch: rand.Text(), notify: func(event string) { post(event, "") }}
	p.tab = t
	ended := make(chan struct{}, 2)
	go func() { s.Serve(l); ended <- struct{}{} }()
	go func() {
		var one [1]byte
		in.Read(one[:])
		ended <- struct{}{}
	}()
	if !post("open", "http://"+p.host+"/mail#"+t.launch) {
		return
	}
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ended:
			return
		case now := <-tick.C:
			if !t.claimed.Load() && now.Unix()-p.last.Load() > 45 {
				return
			}
			if left := t.leaving.Load(); left != 0 && now.Unix()-left >= 12 {
				return
			}
		}
	}
}

// Only the mailbox owner consumes this dial. A closed or abandoned tab
// cancels the dial or closes the unclaimed connection without retaining a
// password in the replacement function.
func earlyDial(c credential, connectFn func(context.Context, credential) (inbox, error)) (func(context.Context, credential) (inbox, error), context.CancelFunc) {
	type result struct {
		box inbox
		err error
	}
	ready := make(chan result)
	ctx, cancel := context.WithCancel(context.Background())
	email, version := c.email, c.version
	go func(c credential) {
		box, err := connectFn(ctx, c)
		// A bookmark always opens INBOX. Send SELECT as soon as login
		// succeeds, overlapping tab startup even on a slower browser.
		// No headers or bodies are requested until the page authenticates.
		if m, ok := box.(*mailbox); ok && err == nil && ctx.Err() == nil {
			stop := context.AfterFunc(ctx, func() { m.conn.Close() })
			m.openingAt = time.Now()
			m.opening = m.c.Select("INBOX", nil)
			stop()
		}
		select {
		case ready <- result{box, err}:
		case <-ctx.Done():
			if box != nil {
				box.close()
			}
		}
	}(c)
	first := true
	return func(req context.Context, next credential) (inbox, error) {
		if !first {
			return connectFn(req, next)
		}
		first = false
		defer cancel()
		if next.email != email || next.version != version {
			cancel()
			return connectFn(req, next)
		}
		select {
		case r := <-ready:
			return r.box, r.err
		case <-req.Done():
			return nil, req.Err()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}, cancel
}
