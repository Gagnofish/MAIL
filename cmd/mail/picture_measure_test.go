//go:build measure

package main

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"testing"
)

// Exercise the real per-tab session with a large CID image already in
// memory. This isolates host-to-browser transfer and rendering from IMAP.
type photoTimingInbox struct{ data []byte }

func (*photoTimingInbox) close() {}
func (b *photoTimingInbox) query(q request) (response, error) {
	switch q.Op {
	case "list":
		return response{Validity: 1, Total: 1, Messages: []summary{
			{UID: 25, Subject: "Photo", From: "photo@example.org"},
		}}, nil
	case "read":
		v := renderMail(`<body><h2>Picture test</h2><img width="480" height="320" src="cid:photo"><p>Caption</p></body>`, "", map[string]*picture{"photo": {Type: "image/png", Data: b.data}})
		return response{View: v, Seen: true, Body: "Picture test\nCaption"}, nil
	}
	return response{}, nil
}

func TestPhotoTiming(t *testing.T) {
	if os.Getenv("MAIL_TIMING") != "1" {
		t.Skip("run via tools/picture_timing.py")
	}
	var data bytes.Buffer
	img := image.NewNRGBA(image.Rect(0, 0, 1536, 1024))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i] = byte(i >> 10)
		img.Pix[i+1] = byte(i >> 4)
		img.Pix[i+2] = 175
		img.Pix[i+3] = 255
	}
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&data, img); err != nil {
		t.Fatal(err)
	}
	a := &app{vault: &testVault{c: credential{testAddress, dummy, 1}}, connect: func(context.Context, credential) (inbox, error) { return &photoTimingInbox{data.Bytes()}, nil }}
	native(a, os.Stdin, os.Stdout)
}
