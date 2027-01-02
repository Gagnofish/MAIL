package main

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"os"
	"strings"
	"sync/atomic"
)

// A matching marker means "try the full address first". Only the generation
// of the saved credential is stored. Missing or stale hints mean short first.
const fullNameMarker = "imap-full"

type imapProfile struct {
	vault
	dir string
	// A setup request has no generation until save succeeds. app.handle
	// serializes setups. Concurrent dials for saved accounts never touch this.
	setupFull atomic.Bool
	session   atomic.Pointer[imapSession]
}

// Share one in-memory TLS ticket cache only between readers of the same
// account generation. The server decides whether to resume. Every socket
// still performs its own IMAP authentication and mailbox selection.
type imapSession struct {
	email   string
	version int64
	cache   tls.ClientSessionCache
}

func (p *imapProfile) tlsConfig(c credential) *tls.Config {
	cfg := &tls.Config{ServerName: mailHost, MinVersion: tls.VersionTLS12}
	if c.version == 0 {
		return cfg
	}
	s := p.session.Load()
	if s == nil || s.version != c.version || s.email != c.email {
		s = &imapSession{email: c.email, version: c.version, cache: tls.NewLRUClientSessionCache(1)}
		p.session.Store(s)
	}
	cfg.ClientSessionCache = s.cache
	return cfg
}

func (p *imapProfile) fullFirst(version int64) bool {
	if p.dir == "" || version == 0 {
		return false
	}
	root, err := os.OpenRoot(p.dir)
	if err != nil {
		return false
	}
	defer root.Close()
	info, err := root.Lstat(fullNameMarker)
	if err != nil || !info.Mode().IsRegular() || info.Size() != 8 {
		return false
	}
	data, err := root.ReadFile(fullNameMarker)
	return err == nil && len(data) == 8 && int64(binary.LittleEndian.Uint64(data)) == version
}

// A dial may complete after account replacement or logout. Check the
// credential again and never rewrite it just to change the login order.
func (p *imapProfile) remember(c credential, full bool) {
	if p.dir == "" {
		return
	}
	root, err := os.OpenRoot(p.dir)
	if err != nil {
		return
	}
	defer root.Close()
	saved, err := p.vault.load()
	if err != nil || saved.email != c.email || saved.password != c.password ||
		(c.version != 0 && saved.version != c.version) {
		return
	}
	if !full || saved.version == 0 {
		_ = root.Remove(fullNameMarker)
		return
	}
	_ = writeSetupFile(root, fullNameMarker, binary.LittleEndian.AppendUint64(nil, uint64(saved.version)))
}

func (p *imapProfile) save(c credential) error {
	full := p.setupFull.Swap(false)
	if err := p.vault.save(c); err != nil {
		return err
	}
	p.session.Store(nil)
	p.remember(c, full)
	return nil
}

func (p *imapProfile) forget() error {
	p.setupFull.Store(false)
	if err := p.vault.forget(); err != nil {
		return err
	}
	p.session.Store(nil)
	p.remember(credential{}, false)
	return nil
}

// iCloud accepts a short name for some accounts and requires the entire
// address for others. Only an authentication rejection justifies a retry.
func (p *imapProfile) authenticate(ctx context.Context, c credential, attempt func(string) (inbox, error)) (inbox, error) {
	short, _, _ := strings.Cut(c.email, "@")
	full := p.fullFirst(c.version)
	for i := range 2 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		user := short
		if full {
			user = c.email
		}
		box, err := attempt(user)
		if err == nil {
			if err := ctx.Err(); err != nil {
				box.close()
				return nil, err
			}
			if c.version == 0 {
				p.setupFull.Store(full)
			} else if i != 0 {
				p.remember(c, full)
			}
			return box, nil
		}
		if !errors.Is(err, errAuth) {
			return nil, err
		}
		full = !full
	}
	return nil, errAuth
}
