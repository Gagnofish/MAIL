package main

import (
	"bytes"
	"crypto/rand"
	"html"
	"io"
	"strings"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/mail"
)

// index is the unchanged leaf number used by mail.Reader and downloads.
type bodyPiece struct {
	index                 int
	plain, rich, location string
	photo                 *picture
	marker                string
}

// mail.Reader flattens nested containers. Only mixed messages with multiple
// text leaves need a second look at their structure. Stop before any trailing
// attachments and never read a second copy of a decoded body.
func groupAlternatives(raw []byte, r *mail.Reader, pieces []bodyPiece, last int) {
	var first *bodyPiece
	merge := func(p *bodyPiece) {
		if p.photo != nil {
			return
		}
		if first == nil {
			first = p
			return
		}
		// Prefer the last supported version of each representation.
		if p.rich != "" {
			first.rich, first.location = p.rich, p.location
		} else {
			first.plain = p.plain
		}
		p.plain, p.rich = "", ""
	}
	if typ, _, _ := r.Header.ContentType(); typ == "multipart/alternative" {
		for i := range pieces {
			merge(&pieces[i])
		}
		return
	}
	root, err := message.Read(bytes.NewReader(raw))
	if err != nil {
		return
	}
	depth, leaf, next := -1, 0, 0
	_ = root.Walk(func(path []int, e *message.Entity, err error) error {
		if len(path) > 32 || (err != nil && !message.IsUnknownCharset(err)) {
			return io.EOF
		}
		if len(path) <= depth {
			depth, first = -1, nil
		}
		typ, _, _ := e.Header.ContentType()
		if strings.HasPrefix(typ, "multipart/") {
			if typ == "multipart/alternative" && depth < 0 {
				depth = len(path)
			}
			return nil
		}
		leaf++
		if leaf == pieces[next].index {
			if depth >= 0 {
				merge(&pieces[next])
			}
			next++
		}
		if leaf >= last {
			return io.EOF
		}
		return nil
	})
}

func composeBody(raw []byte, r *mail.Reader, pieces []bodyPiece) (string, string, string) {
	if len(pieces) == 1 && pieces[0].photo == nil {
		p := pieces[0]
		if p.plain == "" {
			p.plain = plainHTML(p.rich)
		}
		return p.plain, p.rich, p.location
	}
	texts, last := 0, 0
	hasHTML := false
	for _, p := range pieces {
		if p.photo == nil {
			texts++
			last = p.index
			hasHTML = hasHTML || p.rich != ""
		}
	}
	if texts > 1 {
		groupAlternatives(raw, r, pieces, last)
	}
	var plain, rich strings.Builder
	var location string
	for i, p := range pieces {
		if p.photo != nil {
			// Defer placement until the sanitizer has resolved CID, srcset
			// and background references. An actual reference wins over the
			// MIME position. Never copy sender-provided markup into a slot.
			if p.index < last {
				pieces[i].marker = `<span id="` + rand.Text() + `"></span>`
				rich.WriteString(pieces[i].marker)
			}
			continue
		}
		if p.plain == "" && p.rich != "" {
			p.plain = plainHTML(p.rich)
		}
		if p.plain != "" {
			if plain.Len() > 0 {
				plain.WriteByte('\n')
			}
			plain.WriteString(p.plain)
		}
		if p.rich != "" {
			if location == "" {
				location = p.location
			}
			rich.WriteString(p.rich)
		} else if p.plain != "" && (hasHTML || texts < len(pieces)) {
			rich.WriteString(`<div style="white-space:pre-wrap">`)
			rich.WriteString(html.EscapeString(short(p.plain, textLimit)))
			rich.WriteString(`</div>`)
		}
	}
	if rich.Len() == 0 && texts < len(pieces) {
		rich.WriteString("<div></div>") // A photo-only message still needs a view.
	}
	return plain.String(), rich.String(), location
}
