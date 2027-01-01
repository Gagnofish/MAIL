//go:build reader_smoke && windows

package main

import (
	"context"
	"os"
	"testing"
)

// A disposable test host. Keep the real native protocol, listener, session
// checks, rendering and assets, without accessing iCloud or Windows credentials.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == extensionOrigin {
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
	if q.Op == "read" {
		return response{Seen: true, Body: "Sample mail", View: renderMail("<p>Sample mail</p>", "", nil)}, nil
	}
	return response{Total: 1, Validity: 3, Messages: []summary{{UID: 1, Subject: "Hello", From: "test@example.org"}}}, nil
}
