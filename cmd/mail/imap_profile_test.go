package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

func checkLoginOrder(t *testing.T, p *imapProfile, c credential, accepted string, want ...string) {
	t.Helper()
	var tried []string
	box, err := p.authenticate(t.Context(), c, func(user string) (inbox, error) {
		tried = append(tried, user)
		if user != accepted {
			return nil, errAuth
		}
		return &mockInbox{}, nil
	})
	if !slices.Equal(tried, want) {
		t.Fatalf("attempts %v, want %v", tried, want)
	}
	if accepted == "" {
		if !errors.Is(err, errAuth) || box != nil {
			t.Fatal("expected login failure")
		}
	} else if err != nil || box == nil {
		t.Fatal("login failed", err)
	}
}

func TestIMAPSetupPreference(t *testing.T) {
	dir := t.TempDir()
	v := &testVault{}
	p := &imapProfile{vault: v, dir: dir}
	c := credential{email: testAddress, password: dummy}
	path := filepath.Join(dir, fullNameMarker)
	checkLoginOrder(t, p, c, testAddress, "demo", testAddress)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("must wait for successful credential storage")
	}
	if err := p.save(c); err != nil {
		t.Fatal(err)
	}
	marker, err := os.ReadFile(path)
	if err != nil || len(marker) != 8 || int64(binary.LittleEndian.Uint64(marker)) != v.c.version {
		t.Fatal("expected exactly one generation")
	}
	next := &imapProfile{vault: v, dir: dir}
	checkLoginOrder(t, next, v.c, testAddress, testAddress)
	checkLoginOrder(t, next, v.c, "", testAddress, "demo")
	checkLoginOrder(t, next, v.c, testAddress, testAddress)
	checkLoginOrder(t, next, v.c, "demo", testAddress, "demo")
	checkLoginOrder(t, next, v.c, "demo", "demo")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("short name needs no marker")
	}
}

func TestIMAPExistingAccountAndReplacement(t *testing.T) {
	old := credential{testAddress, dummy, 17}
	v := &testVault{c: old}
	p := &imapProfile{vault: v, dir: t.TempDir()}
	checkLoginOrder(t, p, old, testAddress, "demo", testAddress)
	if v.c != old {
		t.Fatal("learning login order must not rewrite stored credentials")
	}
	v.c.version++ // External reset, same address and password.
	checkLoginOrder(t, p, v.c, "demo", "demo")
	newAccount := credential{email: "other@me.com", password: dummy}
	checkLoginOrder(t, p, newAccount, newAccount.email, "other", newAccount.email)
	if err := p.save(newAccount); err != nil {
		t.Fatal(err)
	}
	p.remember(old, false)
	checkLoginOrder(t, p, v.c, newAccount.email, newAccount.email)
	if err := p.forget(); err != nil {
		t.Fatal(err)
	}
	p.remember(old, true)
	if _, err := os.Stat(filepath.Join(p.dir, fullNameMarker)); !os.IsNotExist(err) {
		t.Fatal("logout retained preference")
	}
}

func TestIMAPPreferenceErrors(t *testing.T) {
	v := &testVault{c: credential{testAddress, dummy, 11}}
	p := &imapProfile{vault: v, dir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(p.dir, fullNameMarker), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	checkLoginOrder(t, p, v.c, testAddress, "demo", testAddress)
	attempts := 0
	_, err := p.authenticate(t.Context(), v.c, func(string) (inbox, error) {
		attempts++
		return nil, io.EOF
	})
	if err != io.EOF || attempts != 1 || !p.fullFirst(v.c.version) {
		t.Fatal("network failure changed the preference or retried")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	box := &mockInbox{}
	_, err = p.authenticate(ctx, v.c, func(string) (inbox, error) { cancel(); return box, nil })
	if !errors.Is(err, context.Canceled) || !box.closed {
		t.Fatal("canceled connection retained")
	}
	for _, dir := range []string{filepath.Join(p.dir, "missing"), ""} {
		q := &imapProfile{vault: v, dir: dir}
		checkLoginOrder(t, q, v.c, testAddress, "demo", testAddress)
	}
}

func TestIMAPConcurrentDials(t *testing.T) {
	v := &testVault{c: credential{testAddress, dummy, 12}}
	p := &imapProfile{vault: v, dir: t.TempDir()}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			box, err := p.authenticate(t.Context(), v.c, func(user string) (inbox, error) {
				if user == testAddress {
					return &mockInbox{}, nil
				}
				return nil, errAuth
			})
			if err != nil {
				t.Error(err)
				return
			}
			box.close()
		})
	}
	wg.Wait()
	checkLoginOrder(t, p, v.c, testAddress, testAddress)
}

func TestReaderTLSReuse(t *testing.T) {
	for _, version := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
		t.Run(tls.VersionName(version), func(t *testing.T) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
			server.TLS = &tls.Config{MinVersion: version, MaxVersion: version}
			server.StartTLS()
			defer server.Close()
			roots := x509.NewCertPool()
			roots.AddCert(server.Certificate())
			c := credential{email: testAddress, version: 1}
			p := &imapProfile{vault: &testVault{c: c}}
			dial := func(want bool) {
				cfg := p.tlsConfig(c)
				if cfg.ServerName != mailHost || cfg.InsecureSkipVerify || cfg.MinVersion < tls.VersionTLS12 {
					t.Fatal("IMAP certificate policy changed")
				}
				cfg.ServerName = "127.0.0.1"
				cfg.RootCAs = roots
				tr := &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}
				defer tr.CloseIdleConnections()
				resp, err := (&http.Client{Transport: tr}).Get(server.URL)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if resp.TLS.DidResume != want {
					t.Fatalf("resumed %v, expected %v", resp.TLS.DidResume, want)
				}
			}
			dial(false)
			dial(true)
			c.version++
			dial(false)
			dial(true)
			c.email = "another@icloud.com"
			dial(false)
			if err := p.forget(); err != nil {
				t.Fatal(err)
			}
			dial(false)
			if p.tlsConfig(credential{}).ClientSessionCache != nil {
				t.Fatal("setup kept a session")
			}
		})
	}
}
