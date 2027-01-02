//go:build reader_smoke

package main

import (
	"bytes"
	"context"
	"image"
	"image/png"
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
	const sampleFile = "MAIL-example.txt"
	const sampleSize = 8 << 20
	if q.Op == "download" {
		if q.UID != uint32(len(samples)+2) || q.Part != sectionOffset+2 || q.Validity != 3 || q.target == nil {
			return fail("missing"), nil
		}
		job := attachmentJob{email: testAddress, generation: 1, vault: &testVault{credential{testAddress, dummy, 1}},
			part: sectionPart{size: sampleSize, deferFile: true, encoding: "binary"}}
		data := bytes.Repeat([]byte("MAIL_OK\n"), sampleSize/8)
		if err := job.write(context.Background(), q.target, sampleFile, bytes.NewReader(data)); err != nil {
			return fail("attachment"), nil
		}
		return response{}, nil
	}
	if q.Op == "read" {
		if q.UID >= 2 && int(q.UID)-2 < len(samples) {
			return response{Seen: true, Body: "Example", View: renderMail(samples[q.UID-2], "", nil)}, nil
		}
		if q.UID == uint32(len(samples)+2) {
			var data bytes.Buffer
			enc := png.Encoder{CompressionLevel: png.NoCompression}
			img := image.NewNRGBA(image.Rect(0, 0, 320, 200))
			for i := 0; i < len(img.Pix); i += 4 {
				img.Pix[i+2], img.Pix[i+3] = 175, 255
			}
			if err := enc.Encode(&data, img); err != nil {
				return response{}, err
			}
			view := renderMail(`<h2>Inline sample</h2><img width="240" src="cid:photo">`, "", map[string]*picture{"photo": {Type: "image/png", Data: data.Bytes()}})
			files := []file{{Name: sampleFile, Size: sampleSize, Part: sectionOffset + 2}}
			return response{Seen: true, Body: "Inline sample", View: view, Mail: &details{Files: files}}, nil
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
	rows = append(rows, summary{UID: uint32(len(samples) + 2), Subject: "Inline", From: "test@example.org"})
	return response{Total: uint32(len(rows)), Validity: 3, Messages: rows, Flags: true, Star: true, Move: true,
		Folders: []folder{{Name: "INBOX", Role: "inbox"}, {Name: "Archive", Role: "archive"}}}, nil
}
