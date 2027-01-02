package main

import (
	"bytes"
	"io"
	"path"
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

// Some mailers put a Content-ID on every document and give every
// attachment the generic binary type. Keep possible artwork, including
// unknown or missing extensions. Only known document formats opt out.
func possibleArtwork(typ, name string) bool {
	if typ != "application/octet-stream" {
		return strings.HasPrefix(typ, "image/")
	}
	switch strings.ToLower(path.Ext(strings.TrimSpace(name))) {
	case ".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx",
		".odt", ".ods", ".odp", ".csv", ".rtf", ".zip", ".rar", ".7z", ".tar", ".gz":
		return false
	}
	return true
}

// Many scanners and phone clients call PDF documents and photos "inline".
// Keep the text body and referenced artwork separate from downloadable
// files. Image formats the browser cannot show still need a download.
func inlineFilename(typ, name string, linked bool) string {
	var fallback string
	switch typ {
	case "", "text/plain", "text/html":
		return ""
	case "application/pdf":
		fallback = "attachment.pdf"
	case "text/calendar":
		fallback = "invite.ics"
	case "text/vcard", "text/x-vcard":
		fallback = "contact.vcf"
	case "image/heic", "image/heif", "image/tiff":
		fallback = "image." + strings.TrimPrefix(typ, "image/")
	default:
		if linked && possibleArtwork(typ, name) {
			return ""
		}
	}
	if strings.TrimSpace(name) == "" {
		return fallback
	}
	return name
}

// The list, old whole-message downloads and current chunked downloads must
// agree on the exact same MIME leaf. Never make the HTML body a file.
func filePart(header mail.PartHeader) (string, bool) {
	switch h := header.(type) {
	case *mail.AttachmentHeader:
		name, _ := h.Filename()
		return filename(name), true
	case *mail.InlineHeader:
		typ, _, _ := h.ContentType()
		name, _ := (&mail.AttachmentHeader{Header: h.Header}).Filename()
		name = inlineFilename(typ, name, h.Get("Content-ID") != "" || h.Get("Content-Location") != "")
		if name != "" {
			return filename(name), true
		}
	}
	return "", false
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
	var body []bodyPiece
	var plainBytes, richBytes int
	parts := map[string]*picture{}
	imageBytes := 0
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
		var pictureSize int64
		if q.Op != "download" && err == nil && imageBytes < maxInlineImages {
			id, loc := part.Header.Get("Content-ID"), partLocation(part.Header.Get("Content-Location"))
			ct := strings.ToLower(part.Header.Get("Content-Type"))
			_, inBody := part.Header.(*mail.InlineHeader)
			inBody = inBody || part.Header.Get("Content-Disposition") == ""
			if (inBody || id != "" || loc != "") && (strings.HasPrefix(ct, "image/") || ((id != "" || loc != "") && strings.HasPrefix(ct, "application/octet-stream"))) {
				data, readErr := io.ReadAll(io.LimitReader(part.Body, int64(maxInlineImages-imageBytes+1)))
				consumed = int64(len(data))
				// A generic binary document with an unrelated CID must
				// not spend the image allowance of later visible photos.
				typ := pictureType(data)
				if readErr == nil && imageBytes+len(data) <= maxInlineImages {
					pictureSize = consumed
				}
				if pictureSize > 0 && typ != "" {
					imageBytes += len(data)
					p := &picture{Type: typ, Data: data, location: loc}
					if inBody {
						body = append(body, bodyPiece{index: i, photo: p})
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
		if h, ok := part.Header.(*mail.InlineHeader); ok {
			typ, params, _ := h.ContentType()
			if typ == "text/plain" || typ == "text/html" {
				if q.Op == "download" {
					continue
				}
				// Apply the existing decoding budget across all pieces of each
				// representation, not once for every MIME part.
				used := &plainBytes
				if typ == "text/html" {
					used = &richBytes
				}
				left := (1 << 20) - *used
				b, readErr := io.ReadAll(io.LimitReader(part.Body, int64(left+1)))
				if readErr != nil || len(b) > left {
					clip = true
					b = b[:min(len(b), left)]
				}
				*used += len(b)
				s := string(b)
				if strings.TrimSpace(s) == "" {
					continue
				}
				if typ == "text/plain" {
					if strings.EqualFold(params["format"], "flowed") {
						s = flowedText(s, strings.EqualFold(params["delsp"], "yes"))
					}
					// Keep intentional indentation and signature delimiters. Strip
					// only the outer line breaks often added by MIME generators.
					body = append(body, bodyPiece{index: i, plain: strings.Trim(s, "\r\n")})
				} else {
					body = append(body, bodyPiece{index: i, rich: strings.TrimSpace(s), location: h.Get("Content-Location")})
				}
				continue
			}
		}
		if incomplete || err != nil {
			continue
		}
		if name, ok := filePart(part.Header); ok {
			f := file{Name: name, Part: i}
			f.embedded = parts[partID(part.Header.Get("Content-ID"))]
			if f.embedded == nil {
				f.embedded = parts[partLocation(part.Header.Get("Content-Location"))]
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
			} else if pictureSize > 0 {
				f.Size = pictureSize
			}
			d.Files = append(d.Files, f)
		}
	}
	if q.Op == "download" {
		return fail("missing")
	}
	plain, rich, location := composeBody(raw, r, body)
	v := renderMail(rich, location, parts)
	if v != nil {
		var photos strings.Builder
		var positions []string
		for _, piece := range body {
			p := piece.photo
			if p == nil {
				continue
			}
			var image string
			if p.Key == "" {
				p.Key = "mailasset-" + v.Ticket + "-i" + strconv.Itoa(len(v.Images))
				v.Images = append(v.Images, *p)
				image = `<img style="display:block;max-width:100%;height:auto;margin:12px auto" src="` + p.Key + `" alt="">`
			}
			if piece.marker != "" {
				positions = append(positions, piece.marker, image)
			} else {
				photos.WriteString(image)
			}
		}
		if len(positions) != 0 {
			v.HTML = strings.NewReplacer(positions...).Replace(v.HTML)
		}
		if photos.Len() > 0 {
			if end := strings.LastIndex(v.HTML, "</body>"); end >= 0 {
				v.HTML = v.HTML[:end] + photos.String() + v.HTML[end:]
			}
		}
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
