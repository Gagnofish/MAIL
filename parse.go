package main

import (
	"bytes"
	"html"
	"io"
	"strconv"
	"strings"
	"unicode"

	"github.com/emersion/go-message/mail"
)

const maxInlineImages = 10 << 20

type file struct {
	Approx   int64 `json:"approx,omitempty"`
	Size     int64 `json:"size,omitempty"`
	embedded *picture
	Name     string `json:"name"`
	Part     int    `json:"part,omitempty"`
	Data     []byte `json:"data,omitempty"`
}
type details struct {
	To    string `json:"to,omitempty"`
	Cc    string `json:"cc,omitempty"`
	Bcc   string `json:"bcc,omitempty"`
	Reply string `json:"reply,omitempty"`
	ID    string `json:"id,omitempty"`
	Files []file `json:"files,omitempty"`
}

func filename(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || strings.ContainsRune("/\\:*?\"<>|", r) {
			return '_'
		}
		return r
	}, name)
	name = strings.Trim(name, " .")
	if name == "" {
		return "attachment.bin"
	}
	return short(name, 190)
}

func parseMail(raw []byte, incomplete bool, q request) response {
	r, _ := mail.CreateReader(bytes.NewReader(raw))
	if r == nil {
		return fail("decode")
	}
	defer r.Close()
	list := func(k string) string {
		addrs, _ := r.Header.AddressList(k)
		var out []string
		for _, a := range addrs {
			if len(out) >= 100 {
				break
			}
			if validAddress(a.Address) {
				out = append(out, a.Address)
			}
		}
		return strings.Join(out, ", ")
	}
	id, _ := r.Header.MessageID()
	d := &details{To: list("To"), Cc: list("Cc"), Bcc: list("Bcc"), Reply: list("Reply-To"), ID: short(id, 512)}
	if d.Reply == "" {
		d.Reply = list("From")
	}
	var plain, rich, location string
	parts := map[string]*picture{}
	imageBytes := 0
	var inline []*picture
	clip := incomplete
	for i := 1; ; i++ {
		part, err := r.NextPart()
		if part == nil {
			break
		}
		// Keep raw MIME part numbers separate from server section IDs.
		// Never silently forward a message with a truncated attachment list.
		if i > sectionOffset {
			clip = true
			break
		}
		var consumed int64
		if q.Op != "download" && err == nil && imageBytes < maxInlineImages {
			id, loc := part.Header.Get("Content-ID"), partLocation(part.Header.Get("Content-Location"))
			ct := strings.ToLower(part.Header.Get("Content-Type"))
			_, inBody := part.Header.(*mail.InlineHeader)
			inBody = inBody || part.Header.Get("Content-Disposition") == ""
			if (inBody || id != "" || loc != "") && (strings.HasPrefix(ct, "image/") || ((id != "" || loc != "") && strings.HasPrefix(ct, "application/octet-stream"))) {
				data, readErr := io.ReadAll(io.LimitReader(part.Body, int64(maxInlineImages-imageBytes+1)))
				consumed = int64(len(data))
				imageBytes += len(data)
				typ := pictureType(data)
				if readErr == nil && typ != "" && imageBytes <= maxInlineImages {
					p := &picture{Type: typ, Data: data, location: loc}
					if inBody {
						inline = append(inline, p)
					}
					if id != "" {
						parts[partID(id)] = p
					}
					if loc != "" {
						parts[loc] = p
					}
				}
			}
		}
		switch h := part.Header.(type) {
		case *mail.InlineHeader:
			if q.Op == "download" {
				continue
			}
			typ, _, _ := h.ContentType()
			if typ != "text/plain" && typ != "text/html" {
				continue
			}
			b, _ := io.ReadAll(io.LimitReader(part.Body, 1<<20))
			if len(b) >= 1<<20 {
				clip = true
			}
			s := strings.TrimSpace(string(b))
			if typ == "text/plain" && plain == "" {
				plain = s
			}
			if typ == "text/html" && rich == "" {
				rich = s
				location = part.Header.Get("Content-Location")
			}
		case *mail.AttachmentHeader:
			if incomplete || err != nil {
				continue
			}
			name, _ := h.Filename()
			f := file{Name: filename(name), Part: i}
			f.embedded = parts[partID(h.Get("Content-ID"))]
			if f.embedded == nil {
				f.embedded = parts[partLocation(h.Get("Content-Location"))]
			}
			if q.Op == "download" && q.Part == i {
				return legacyDownload(f, part.Body)
			}
			// Count already available small parts only. Deferred payloads
			// get their server metadata later, without fetching their body.
			if q.Op != "download" && len(raw) <= splitThreshold {
				if n, err := io.Copy(io.Discard, part.Body); err == nil {
					f.Size = consumed + n
				}
			} else if f.embedded != nil {
				f.Size = int64(len(f.embedded.Data))
			}
			d.Files = append(d.Files, f)
		}
	}
	if q.Op == "download" {
		return fail("missing")
	}
	if plain == "" {
		plain = plainHTML(rich)
	}
	// A phone can send an inline photo alongside plain text with no HTML
	// or CID reference. Render that case without interpreting the text as HTML.
	if rich == "" && len(inline) > 0 {
		rich = `<div style="white-space:pre-wrap">` + html.EscapeString(short(plain, textLimit)) + `</div>`
	}
	v := renderMail(rich, location, parts)
	if v != nil && len(inline) > 0 {
		var photos strings.Builder
		for _, p := range inline {
			if p.Key != "" {
				continue
			}
			p.Key = "mailasset-" + v.Ticket + "-i" + strconv.Itoa(len(v.Images))
			v.Images = append(v.Images, *p)
			photos.WriteString(`<img style="display:block;max-width:100%;height:auto;margin:12px auto" src="` + p.Key + `" alt="">`)
		}
		if end := strings.LastIndex(v.HTML, "</body>"); end >= 0 && photos.Len() > 0 {
			v.HTML = v.HTML[:end] + photos.String() + v.HTML[end:]
		}
	}
	if v != nil {
		// Referenced MIME images are already visible in the message.
		kept := d.Files[:0]
		for _, f := range d.Files {
			if f.embedded != nil && f.embedded.Key != "" && f.Name == "attachment.bin" {
				continue
			}
			f.embedded = nil
			kept = append(kept, f)
		}
		d.Files = kept
	}
	return response{View: v, Body: short(plain, textLimit), Mail: d, Clipped: clip || len(plain) > textLimit}
}
