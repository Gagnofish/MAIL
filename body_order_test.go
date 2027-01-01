package main

import (
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

func mixedParts(parts ...string) []byte {
	return []byte("MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=outer\r\n\r\n--outer\r\n" +
		strings.Join(parts, "\r\n--outer\r\n") + "\r\n--outer--\r\n")
}

func TestSelectiveAlternativeKeepsFooter(t *testing.T) {
	texts := []string{"fallback", "<b>Formatted</b>", "Footer"}
	text := func(i int, typ string) imap.BodyStructure {
		return &imap.BodyStructureSinglePart{Type: "TEXT", Subtype: typ, Size: uint32(len(texts[i]))}
	}
	tree := &imap.BodyStructureMultiPart{Subtype: "mixed", Children: []imap.BodyStructure{
		&imap.BodyStructureMultiPart{Subtype: "alternative", Children: []imap.BodyStructure{text(0, "plain"), text(1, "html")}},
		text(2, "plain"),
		&imap.BodyStructureSinglePart{Type: "APPLICATION", Subtype: "PDF", Size: 1 << 20,
			Extended: &imap.BodyStructureSinglePartExt{Disposition: &imap.BodyStructureDisposition{Value: "attachment"}}},
	}}
	plan := planSections(tree)
	if len(plan) != 4 || !plan[3].deferFile {
		t.Fatal("unexpected selective read plan", plan)
	}
	buf := &imapclient.FetchMessageBuffer{}
	add := func(req *imap.FetchItemBodySection, data string) {
		buf.BodySection = append(buf.BodySection, imapclient.FetchBodySectionBuffer{Section: req, Bytes: []byte(data)})
	}
	add(section(nil, imap.PartSpecifierHeader, headerLimit), "From: other@example.org\r\n\r\n")
	for i, p := range plan {
		typ := []string{"text/plain", "text/html", "text/plain", "application/pdf\r\nContent-Disposition: attachment; filename=report.pdf"}[i]
		add(section(p.path, imap.PartSpecifierMIME, mimeLimit), "Content-Type: "+typ+"\r\n\r\n")
		if !p.deferFile {
			add(section(p.path, imap.PartSpecifierNone, p.size), texts[i])
		}
	}
	r := parseMail(assembleSections(plan, buf), false, request{Op: "read"})
	if r.Body != "fallback\nFooter" || r.View == nil || strings.Contains(r.View.HTML, "fallback") ||
		!strings.Contains(r.View.HTML, "<b>Formatted</b>") || !strings.Contains(r.View.HTML, "Footer") ||
		len(r.Mail.Files) != 1 || r.Mail.Files[0].Part != 4 {
		t.Fatalf("selective read lost the alternative group or attachment number: %q", r.Body)
	}
}

func TestPhonePhotoAndCaption(t *testing.T) {
	const text = "Content-Type: text/plain; charset=utf-8\r\n\r\n"
	const photo = "Content-Type: image/gif\r\nContent-Disposition: inline\r\nContent-Transfer-Encoding: base64\r\n\r\n" + pixel64
	raw := mixedParts(text+"前面 <script>bad()</script>", photo, text+"中间", photo, text+"后面")
	r := parseMail(raw, false, request{Op: "read"})
	if r.Clipped || r.Body != "前面 <script>bad()</script>\n中间\n后面" || r.View == nil || len(r.View.Images) != 2 {
		t.Fatalf("missing caption or photo: %q", r.Body)
	}
	s := r.View.HTML
	if strings.Contains(s, "<script>") {
		t.Fatal("interpreted plain text as markup")
	}
	for _, val := range []string{"前面", r.View.Images[0].Key, "中间", r.View.Images[1].Key, "后面"} {
		var ok bool
		if _, s, ok = strings.Cut(s, val); !ok {
			t.Fatalf("missing or out of order: %q", val)
		}
	}
}

func TestMixedPhotoWithOptionalCIDReference(t *testing.T) {
	const rich = "Content-Type: text/html; charset=utf-8\r\n\r\n"
	const photo = "Content-Type: image/gif\r\nContent-ID: <photo@mail>\r\nContent-Disposition: inline\r\nContent-Transfer-Encoding: base64\r\n\r\n" + pixel64
	for _, reference := range []string{"", `<img src="cid:photo%40mail">`} {
		raw := mixedParts(rich+"<p>First</p>", photo, rich+"<p>Second"+reference+"</p>")
		r := parseMail(raw, false, request{Op: "read"})
		if r.View == nil || len(r.View.Images) != 1 || r.Body != "First\nSecond" {
			t.Fatalf("lost a mixed body part: %q", r.Body)
		}
		h, key := r.View.HTML, r.View.Images[0].Key
		if strings.Count(h, key) != 1 || strings.Index(h, key) < strings.Index(h, "First") ||
			(strings.Index(h, key) < strings.Index(h, "Second")) != (reference == "") {
			t.Fatal("lost MIME order or duplicated a referenced image", h)
		}
	}
}

func TestBodyTextLimitsAcrossParts(t *testing.T) {
	const text = "Content-Type: text/plain; charset=utf-8\r\n\r\n"
	raw := mixedParts(text+strings.Repeat("a", textLimit-4), text+"尾", text+"结尾")
	r := parseMail(raw, false, request{Op: "read"})
	if !r.Clipped || !strings.HasSuffix(r.Body, "\n尾…") || r.View != nil {
		t.Fatal("mixed plain text did not honor the UTF-8 display limit")
	}
	const rich = "Content-Type: text/html\r\n\r\n"
	for _, extra := range []string{"", "!"} {
		// A long comment is excluded from the plain representation.
		r := parseMail([]byte(rich+"<!--"+strings.Repeat("a", (1<<20)-7)+"-->"+extra), false, request{Op: "read"})
		if r.Clipped != (extra != "") {
			t.Fatal("incorrect HTML byte boundary", extra)
		}
	}
}

func TestMixedAlternativeAndForward(t *testing.T) {
	const text = "Content-Type: text/plain\r\n\r\n"
	const alt = "Content-Type: multipart/alternative; boundary=inner\r\n\r\n" +
		"--inner\r\n" + text + "fallback\r\n--inner\r\nContent-Type: text/html\r\n\r\n" +
		"<html><body><b>Formatted</b></body></html>\r\n--inner--\r\n"
	const forwarded = "From: Person <other@example.org>\r\nSubject: Forwarded\r\n\r\nprivate attachment"
	raw := mixedParts(text+"Intro", alt,
		"Content-Type: message/rfc822\r\nContent-Disposition: attachment; filename=original.eml\r\n\r\n"+forwarded,
		text+"Ending <img src=https://example.org/not-an-image>")
	r := parseMail(raw, false, request{Op: "read"})
	if r.Clipped || r.Body != "Intro\nfallback\nEnding <img src=https://example.org/not-an-image>" || r.View == nil {
		t.Fatalf("lost part of the plain reply: %q", r.Body)
	}
	h := r.View.HTML
	if !strings.Contains(h, "<b>Formatted</b>") || strings.Count(h, "Intro") != 1 || strings.Count(h, "Ending") != 1 ||
		strings.Contains(h, "fallback") || strings.Contains(h, "private attachment") || len(r.View.remote) != 0 {
		t.Fatal(h)
	}
	if len(r.Mail.Files) != 1 || r.Mail.Files[0].Part != 4 {
		t.Fatal("changed MIME attachment number")
	}
	d := parseMail(raw, false, request{Op: "download", Part: 4})
	if d.File == nil || string(d.File.Data) != forwarded {
		t.Fatal("lost original attached message")
	}
}
