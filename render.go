package main

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// All pictures in the frame use opaque handles. The caller can request only
// the current message's known keys, never supply an arbitrary URL to fetch.
type view struct {
	HTML   string    `json:"html"`
	Ticket string    `json:"ticket"`
	Images []picture `json:"images,omitempty"`
	Remote []string  `json:"remote,omitempty"`
	remote []source
}

type picture struct {
	Key  string `json:"key"`
	Type string `json:"type"`
	Data []byte `json:"data"`
}

type source struct{ key, address string }

type renderer struct {
	v         *view
	parts     map[string]*picture
	locations map[string]*picture
	known     map[string]string
	base      *url.URL
}

func pictureType(b []byte) string {
	switch typ := http.DetectContentType(b); typ {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp", "image/x-icon":
		return typ
	}
	if len(b) >= 12 && (string(b[4:12]) == "ftypavif" || string(b[4:12]) == "ftypavis") {
		return "image/avif"
	}
	return ""
}

func partID(s string) string {
	s = strings.Trim(strings.TrimSpace(s), "<>")
	if unescaped, err := url.PathUnescape(s); err == nil {
		s = unescaped
	}
	return strings.ToLower(strings.Trim(s, "<>"))
}

func webAddress(s string, base *url.URL) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 8192 || strings.ContainsAny(s, "\r\n\t\\") || strings.HasPrefix(s, "#") {
		return ""
	}
	if strings.HasPrefix(s, "//") {
		s = "https:" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	if !u.IsAbs() && base != nil {
		u = base.ResolveReference(u)
	}
	if u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return u.String()
}

// Content-Location in multipart/related and the HTML reference can use
// different relative forms of one address. Only resolve against the
// message's own base, never guess by filename or contact the origin.
func (r *renderer) indexLocations() {
	if r.base == nil || len(r.parts) == 0 {
		return
	}
	r.locations = make(map[string]*picture)
	for name, pic := range r.parts {
		if addr := webAddress(name, r.base); addr != "" {
			key := partID(addr)
			if prior, ok := r.locations[key]; ok && prior != pic {
				r.locations[key] = nil // Ambiguous aliases cannot substitute for an exact part.
			} else {
				r.locations[key] = pic
			}
		}
	}
}

func (r *renderer) inline(pic *picture) string {
	if pic.Key == "" {
		pic.Key = "mailasset-" + r.v.Ticket + "-i" + strconv.Itoa(len(r.v.Images))
		r.v.Images = append(r.v.Images, *pic)
	}
	return pic.Key
}

func (r *renderer) image(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if len(raw) > 5 && strings.EqualFold(raw[:5], "data:") {
		if m := dataImage.FindStringSubmatch(raw); m != nil {
			return raw
		}
		return ""
	}
	if len(raw) > 8192 {
		return ""
	}
	cid := len(raw) >= 4 && strings.EqualFold(raw[:4], "cid:")
	id := raw
	if cid {
		id = raw[4:]
	}
	if len(r.parts) > 0 {
		if p := r.parts[partID(id)]; p != nil {
			return r.inline(p)
		}
	}
	if cid {
		return ""
	}
	remote := webAddress(raw, r.base)
	if remote == "" {
		return ""
	}
	if len(r.parts) > 0 {
		key := partID(remote)
		if p := r.parts[key]; p != nil {
			return r.inline(p)
		}
		if p := r.locations[key]; p != nil {
			return r.inline(p)
		}
	}
	if prior := r.known[remote]; prior != "" {
		return prior
	}
	if len(r.known) >= 96 {
		return ""
	}
	key := "mailasset-" + r.v.Ticket + "-r" + strconv.Itoa(len(r.known))
	r.known[remote] = key
	if data := cachedPNG(remote); data != nil {
		r.v.Images = append(r.v.Images, picture{Key: key, Type: "image/png", Data: data})
		return key
	}
	r.v.remote = append(r.v.remote, source{key, remote})
	r.v.Remote = append(r.v.Remote, key)
	return key
}

var dataImage = regexp.MustCompile(`(?i)^data:image/(png|gif|jpeg|jpg|webp|avif|bmp|x-icon);base64,[a-z0-9+/=\r\n]+$`)

var srcDescriptor = regexp.MustCompile(`^(?:[1-9][0-9]*w|(?:[0-9]+(?:\.[0-9]+)?|\.[0-9]+)x)$`)

func (r *renderer) srcset(value string) string {
	const spaces = " \t\r\n\f"
	var result []string
	// The URL token ends at whitespace, not at the first comma. CDNs use
	// commas in transform paths and base64 images contain a comma too.
	for {
		value = strings.TrimLeft(value, spaces+",")
		if value == "" {
			break
		}
		end := strings.IndexAny(value, spaces)
		if end < 0 {
			end = len(value)
		}
		raw := value[:end]
		value = value[end:]
		var descriptor string
		if strings.HasSuffix(raw, ",") {
			raw = strings.TrimRight(raw, ",")
		} else {
			descriptor, value, _ = strings.Cut(value, ",")
			descriptor = strings.Trim(descriptor, spaces)
			if descriptor != "" && !srcDescriptor.MatchString(descriptor) {
				continue
			}
		}
		if key := r.image(raw); key != "" {
			if descriptor != "" {
				key += " " + descriptor
			}
			result = append(result, key)
		}
	}
	return strings.Join(result, ", ")
}

func words(s string) map[string]bool {
	out := map[string]bool{}
	for _, key := range strings.Fields(s) {
		out[key] = true
	}
	return out
}

var safeTags = words(`html head body style article section header footer main div span p br hr wbr center
    h1 h2 h3 h4 h5 h6 blockquote pre code samp tt kbd var sub sup ins del big small b i strong em u s strike
    a img picture source figure figcaption table caption thead tfoot tbody col colgroup tr td th
    address aside bdi bdo cite abbr dfn font mark q time ul ol li dl dt dd ruby rt rp`)
var discardTree = words(`script noscript meta title link base iframe frame frameset embed object applet
    textarea input select option button dialog template canvas audio video track svg math portal plaintext xmp`)
var safeAttrs = words(`id class width height align valign bgcolor color size face border bordercolor cellspacing cellpadding
    dir lang title role alt aria-label colspan rowspan span nowrap headers scope hspace vspace
    leftmargin topmargin marginwidth marginheight text link vlink alink clear media sizes`)

// A tiny remote beacon has no visible artwork. Respect inline CSS sizes
// over HTML attributes and keep responsive alternatives and embedded parts.
func invisiblePixel(n *html.Node) bool {
	var width, height, style, src string
	for _, attr := range n.Attr {
		switch attr.Key {
		case "width":
			width = attr.Val
		case "height":
			height = attr.Val
		case "style":
			style = attr.Val
		case "src":
			src = strings.ToLower(strings.TrimSpace(attr.Val))
		case "srcset":
			return false
		}
	}
	if !(strings.HasPrefix(src, "https://") || strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "//")) {
		return false
	}
	for property := range strings.SplitSeq(strings.ToLower(style), ";") {
		name, value, _ := strings.Cut(property, ":")
		switch strings.TrimSpace(name) {
		case "width":
			width = value
		case "height":
			height = value
		}
	}
	tiny := func(v string) bool {
		v = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(strings.ToLower(v)), "!important"))
		return v == "1" || v == "1px" || v == "0" || v == "0px"
	}
	return tiny(width) && tiny(height)
}

// Build a fresh allowlisted tree. No untrusted markup is inserted into the
// application document. The browser applies an independent scriptless sandbox.
func (r *renderer) copyNode(parent, n *html.Node) {
	if n.Type == html.TextNode {
		parent.AppendChild(&html.Node{Type: html.TextNode, Data: n.Data})
		return
	}
	if n.Type != html.ElementNode || n.Namespace != "" || discardTree[n.Data] {
		return
	}
	if n.Data == "img" && invisiblePixel(n) {
		return
	}
	dest := parent
	if safeTags[n.Data] {
		dest = &html.Node{Type: html.ElementNode, Data: n.Data, DataAtom: n.DataAtom}
		parent.AppendChild(dest)
		if n.Data == "style" {
			if n.FirstChild != nil {
				text := r.css(n.FirstChild.Data)
				if !strings.Contains(strings.ToLower(text), "</style") {
					dest.AppendChild(&html.Node{Type: html.TextNode, Data: text})
				}
			}
		}
		for _, attr := range n.Attr {
			if attr.Namespace != "" {
				continue
			}
			switch attr.Key {
			case "hidden", "nowrap", "reversed":
				// Boolean HTML attributes are commonly written without a
				// value. Keep their effect, but no sender-supplied payload.
				if attr.Key == "reversed" && n.Data != "ol" {
					continue
				}
				attr.Val = attr.Key
			case "rules", "frame":
				if n.Data != "table" {
					continue
				}
			case "type":
				if n.Data != "ol" && n.Data != "ul" && n.Data != "li" {
					continue
				}
			case "start":
				if n.Data != "ol" {
					continue
				}
			case "value":
				if n.Data != "li" {
					continue
				}
			case "style":
				attr.Val = r.css(attr.Val)
			case "background":
				attr.Val = r.image(attr.Val)
			case "src":
				if n.Data != "img" {
					continue
				}
				attr.Val = r.image(attr.Val)
			case "srcset":
				if n.Data != "img" && n.Data != "source" {
					continue
				}
				attr.Val = r.srcset(attr.Val)
			case "href":
				if n.Data != "a" {
					continue
				}
				attr.Val = webAddress(attr.Val, r.base)
			default:
				if !safeAttrs[attr.Key] {
					continue
				}
			}
			if attr.Val != "" {
				dest.Attr = append(dest.Attr, attr)
			}
		}
		if n.Data == "a" {
			dest.Attr = append(dest.Attr, html.Attribute{Key: "target", Val: "_blank"}, html.Attribute{Key: "rel", Val: "noopener noreferrer nofollow"})
		}
		if n.Data == "style" {
			return
		}
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		r.copyNode(dest, child)
	}
}

const framePolicy = `<meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; base-uri 'none'; form-action 'none'; object-src 'none'"><meta name="referrer" content="no-referrer"><style>html{color-scheme:light}body{margin:0;font-family:'Segoe UI','Microsoft YaHei UI',sans-serif;overflow-wrap:break-word}img{max-width:100%;object-fit:contain}:where(img[data-mail-scale]){height:auto;aspect-ratio:var(--mail-ratio)}img[src*="#mailasset-"]:not([data-mail-scale]):not([srcset]:not([srcset=""])):not(picture img){display:none!important}</style>`

func renderMail(body, location string, parts map[string]*picture) *view {
	if body == "" {
		return nil
	}
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return nil
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	v := &view{Ticket: hex.EncodeToString(nonce[:])}
	r := renderer{v: v, parts: parts, known: map[string]string{}}
	base := webAddress(location, nil)
	if base != "" {
		r.base, _ = url.Parse(base)
	}
	for n := range doc.Descendants() {
		if n.Type == html.ElementNode && n.Data == "base" {
			for _, a := range n.Attr {
				if href := webAddress(a.Val, r.base); a.Key == "href" && href != "" {
					r.base, _ = url.Parse(href)
				}
			}
			break
		}
	}
	r.indexLocations()
	out := &html.Node{Type: html.DocumentNode}
	for n := doc.FirstChild; n != nil; n = n.NextSibling {
		r.copyNode(out, n)
	}
	var b strings.Builder
	if err := html.Render(&b, out); err != nil {
		return nil
	}
	s := b.String()
	// The parser always inserts a head. Inject the policy before any
	// message-supplied style or content, including styled body attributes.
	i := strings.Index(s, "<head")
	if i < 0 {
		return nil
	}
	j := strings.IndexByte(s[i:], '>')
	if j < 0 {
		return nil
	}
	cut := i + j + 1
	v.HTML = "<!doctype html>" + s[:cut] + framePolicy + s[cut:]
	return v
}
