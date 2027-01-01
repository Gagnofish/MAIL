//go:build reader_smoke && windows

package main

import (
	"context"
	"net/http"
	"os"
	"testing"
)

// A disposable test host. Keep the real native protocol, listener, session
// checks, rendering and assets, without accessing iCloud or Windows credentials.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == extensionOrigin {
		imageClient.Transport = fixtureTransport(func(*http.Request) (*http.Response, error) {
			return nil, dnsImage
		})
		a := &app{
			vault:   &testVault{c: credential{testAddress, dummy, 1}},
			connect: func(context.Context, credential) (inbox, error) { return readerFixture{}, nil },
		}
		native(a, os.Stdin, os.Stdout)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type readerFixture struct{}

func (readerFixture) close() {}
func (readerFixture) query(q request) (response, error) {
	samples := paperSamples()
	if q.Op == "read" {
		if q.UID >= 2 && int(q.UID)-2 < len(samples) {
			return response{Seen: true, Body: "Example", View: renderMail(samples[q.UID-2], "", nil)}, nil
		}
		return response{Seen: true, Body: "Sample mail", View: renderMail(`<style>@font-face{src:url('https://example.org/font')}</style>
        <p>Sample mail</p>
        <img width="60%" src="https://www.gstatic.com/mail-test/sample.png">
        <img height="1" width="1" src="https://example.org/open">`, "", nil)}, nil
	}
	rows := []summary{{UID: 1, Subject: "Hello", From: "test@example.org"}}
	for i := range samples {
		rows = append(rows, summary{UID: uint32(i + 2), Subject: "Layout sample", From: "test@example.org"})
	}
	return response{Total: uint32(len(rows)), Validity: 3, Messages: rows}, nil
}
