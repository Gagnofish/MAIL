package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

// A real IMAP session over an in-memory pipe. The structure contains
// nested text, an inline CID and a separate file with base64 encoding.
func TestSelectiveOpen(t *testing.T) {
	for _, disposition := range []string{"attachment", "inline", "no disposition", "generic CID", "generic inline"} {
		t.Run(disposition, func(t *testing.T) { checkSelectiveOpen(t, disposition) })
	}
}

func checkSelectiveOpen(t *testing.T, disposition string) {
	client, server := net.Pipe()
	server.SetDeadline(time.Now().Add(6 * time.Second))
	picture64 := pixel64
	text := `<html><body>First<img src="cid:pic"><img src="https://example.org/r"></body></html>`
	payload := bytes.Repeat([]byte("PDF bytes"), 66000)
	encoded := base64.StdEncoding.EncodeToString(payload)
	name := "report.pdf"
	fields := map[string]string{
		"HEADER":   "From: Test <from@example.org>\r\nTo: User <to@example.org>\r\nMessage-ID: <id@example.org>\r\n\r\n",
		"1.1.MIME": "Content-Type: text/html; charset=utf-8\r\n\r\n",
		"1.1":      text,
		"1.2.MIME": "Content-Type: image/gif\r\nContent-ID: <pic>\r\nContent-Disposition: inline\r\nContent-Transfer-Encoding: base64\r\n\r\n",
		"1.2":      picture64,
		"2.MIME":   "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=" + name + "\r\nContent-Transfer-Encoding: base64\r\n\r\n",
		"2":        encoded,
	}
	structure := fmt.Sprintf(`((("TEXT" "HTML" ("CHARSET" "UTF-8") NIL NIL "7BIT" %d 1 NIL NIL NIL NIL)("IMAGE" "GIF" NIL "<pic>" NIL "BASE64" %d NIL ("INLINE" NIL) NIL NIL) "RELATED" NIL NIL NIL NIL)("APPLICATION" "PDF" NIL NIL NIL "BASE64" %d NIL ("ATTACHMENT" ("FILENAME" "report.pdf")) NIL NIL) "MIXED" NIL NIL NIL NIL)`, len(text), len(picture64), len(encoded))
	switch disposition {
	case "no disposition":
		fields["2.MIME"] = "Content-Type: application/pdf; name=report.pdf\r\nContent-Transfer-Encoding: base64\r\n\r\n"
		structure = strings.Replace(structure, `"PDF" NIL NIL NIL`, `"PDF" ("NAME" "report.pdf") NIL NIL`, 1)
		structure = strings.Replace(structure, `("ATTACHMENT" ("FILENAME" "report.pdf"))`, "NIL", 1)
	case "generic CID", "generic inline":
		fields["2.MIME"] = "Content-ID: <report>\r\n" + strings.Replace(fields["2.MIME"], "application/pdf", "application/octet-stream", 1)
		structure = strings.Replace(structure, `"PDF" NIL NIL NIL`, `"OCTET-STREAM" NIL "<report>" NIL`, 1)
		if disposition == "generic inline" {
			fields["2.MIME"] = strings.Replace(fields["2.MIME"], "attachment", "inline", 1)
			structure = strings.Replace(structure, "ATTACHMENT", "INLINE", 1)
		}
	default:
		fields["2.MIME"] = strings.Replace(fields["2.MIME"], "attachment", disposition, 1)
		structure = strings.Replace(structure, "ATTACHMENT", strings.ToUpper(disposition), 1)
	}
	var transfers, structures atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer server.Close()
		fmt.Fprint(server, "* OK [CAPABILITY IMAP4rev1] hi\r\n")
		rd := bufio.NewReader(server)
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			switch {
			case strings.HasPrefix(cmd, "LOGIN "):
				fmt.Fprintf(server, "%s OK [CAPABILITY IMAP4rev1] logged in\r\n", tag)
				continue
			case strings.HasPrefix(cmd, "SELECT "):
				fmt.Fprint(server, "* 1 EXISTS\r\n* FLAGS (\\Seen)\r\n* OK [UIDVALIDITY 123] valid\r\n")
			case strings.HasPrefix(cmd, "UID FETCH 55 ") && strings.Contains(cmd, "BODYSTRUCTURE"):
				structures.Add(1)
				fmt.Fprintf(server, "* 1 FETCH (UID 55 BODYSTRUCTURE %s)\r\n", structure)
			case strings.HasPrefix(cmd, "UID FETCH 55 ") && strings.Contains(cmd, "BODY.PEEK[2.MIME]") && !strings.Contains(cmd, "BODY.PEEK[]"):
				fmt.Fprint(server, "* 1 FETCH (UID 55 FLAGS (\\Seen)")
				for _, key := range []string{"HEADER", "1.1.MIME", "1.1", "1.2.MIME", "1.2", "2.MIME", "2"} {
					if !strings.Contains(cmd, "BODY.PEEK["+key+"]") {
						continue
					}
					if key == "2" {
						transfers.Add(1)
					}
					fmt.Fprintf(server, " BODY[%s]<0> {%d}\r\n%s", key, len(fields[key]), fields[key])
				}
				fmt.Fprint(server, ")\r\n")
			default:
				t.Errorf("unexpected fetch %s", cmd)
				return
			}
			fmt.Fprintf(server, "%s OK done\r\n", tag)
		}
	}()
	defer func() { client.Close(); <-done }()
	m, err := login(client, "test", dummy)
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	if _, err := m.selectFolder("INBOX", true); err != nil {
		t.Fatal(err)
	}
	m.cache.sizes = map[uint32]int64{55: int64(len(encoded))}
	var oldTicket string
	q := request{Op: "read", UID: 55, Validity: 123}
	for range 2 {
		r, err := m.query(q)
		if err != nil || r.View == nil || r.Body != "First" || len(r.Mail.Files) != 1 || r.Mail.Files[0].Name != name || r.Mail.Files[0].Part != sectionOffset+3 || r.Mail.Reply != "from@example.org" || r.Mail.ID != "id@example.org" || r.Clipped || len(r.View.Images) != 1 || len(r.View.Remote) != 1 {
			t.Fatalf("open failed %v: %+v, %+v", err, r, r.Mail)
		}
		if f := r.Mail.Files[0]; f.Size != 0 || f.Approx < int64(len(payload))*95/100 || f.Approx > int64(len(payload)) {
			t.Fatalf("unexpected deferred file estimate %d / %d", f.Size, f.Approx)
		}
		if r.View.Ticket == oldTicket || !strings.Contains(r.View.HTML, r.View.Images[0].Key) || !strings.Contains(r.View.HTML, r.View.Remote[0]) || r.View.remote[0].key != r.View.Remote[0] {
			t.Fatal("stale view keys")
		}
		oldTicket = r.View.Ticket
	}
	if transfers.Load() != 0 || structures.Load() != 1 {
		t.Fatal("opening transferred attachment or fetched structure twice")
	}
	q.Op = "download"
	q.Part = sectionOffset + 3
	for range 2 {
		r, err := m.query(q)
		if err != nil || r.File == nil || r.File.Name != name || !bytes.Equal(r.File.Data, payload) {
			t.Fatal("bad attachment after selective open", r.Error, err)
		}
		m.cache.entries = nil // next download must rediscover paths after eviction
	}
	if transfers.Load() != 2 || structures.Load() != 2 {
		t.Fatal("wrong transfer count")
	}
	q.Part = sectionOffset + 50
	if _, err := m.query(q); err != errMissing {
		t.Fatal("invalid part accepted")
	}
}

func TestSectionPlanning(t *testing.T) {
	part := func(typ string, size uint32, attachment bool) *imap.BodyStructureSinglePart {
		a, b, _ := strings.Cut(typ, "/")
		p := &imap.BodyStructureSinglePart{Type: a, Subtype: b, Size: size}
		if attachment {
			p.Extended = &imap.BodyStructureSinglePartExt{Disposition: &imap.BodyStructureDisposition{Value: "attachment"}}
		}
		return p
	}
	msg := part("text/plain", 120, false)
	photo := part("image/png", 202030, true)
	photo.ID = "<banner>"
	pdf := part("application/pdf", 8<<20, true)
	tree := &imap.BodyStructureMultiPart{Subtype: "mixed", Children: []imap.BodyStructure{msg, photo, pdf}}
	plan := planSections(tree)
	if len(plan) != 3 || plan[1].deferFile || !plan[2].deferFile || !slices.Equal(plan[2].path, []int{3}) {
		t.Fatal(plan)
	}
	tree.Subtype = "encrypted"
	if planSections(tree) != nil {
		t.Fatal("encrypted layout must use original path")
	}
	tree.Subtype = "mixed"
	tree.Children = []imap.BodyStructure{pdf}
	if planSections(tree) != nil {
		t.Fatal("attachment-only content must use original path")
	}
}

func TestAttachmentIndicator(t *testing.T) {
	part := &imap.BodyStructureSinglePart{Type: "IMAGE", Subtype: "PNG", ID: "<CID>", Params: map[string]string{"name": "logo.png"}}
	if hasAttachment(nil) || hasAttachment(part) {
		t.Fatal("inline image treated as a file")
	}
	part.Extended = &imap.BodyStructureSinglePartExt{Disposition: &imap.BodyStructureDisposition{Value: "INLINE"}}
	if hasAttachment(part) {
		t.Fatal("inline resource indicator")
	}
	part.ID = ""
	if !hasAttachment(part) {
		t.Fatal("named inline photo has no download indicator")
	}
	part.ID = "<CID>"
	part.Extended.Disposition.Value = "ATTACHMENT"
	if !hasAttachment(part) {
		t.Fatal("explicit attachment with CID missing")
	}
	text := &imap.BodyStructureSinglePart{Type: "TEXT", Subtype: "HTML"}
	pdf := &imap.BodyStructureSinglePart{Type: "APPLICATION", Subtype: "PDF"}
	tree := &imap.BodyStructureMultiPart{Subtype: "MIXED", Children: []imap.BodyStructure{text, pdf}}
	if hasAttachment(text) || !hasAttachment(tree) {
		t.Fatal("multipart indicator")
	}
}

func TestAttachmentOrInlineResource(t *testing.T) {
	for _, name := range []string{"", "image", "cover.png", "sensor.bin", "unknown.ext"} {
		for _, disposition := range []string{"inline", "attachment", ""} {
			if fileOnly("application/octet-stream", name, disposition, true) ||
				fileOnly("image/webp", name, disposition, true) {
				t.Errorf("discarded a possible inline image %q, %q", name, disposition)
			}
			if !fileOnly("application/octet-stream", "report.PDF", disposition, true) {
				t.Errorf("downloaded an unrelated document %q", disposition)
			}
		}
	}
	if !fileOnly("application/octet-stream", "backup.bin", "", false) ||
		!fileOnly("application/octet-stream", "backup.bin", "inline", false) {
		t.Fatal("an unrelated binary download was included in the display")
	}
	if fileOnly("text/plain", "letter.txt", "", false) || fileOnly("text/html", "index.html", "inline", true) ||
		fileOnly("image/jpeg", "photo.jpg", "", false) {
		t.Fatal("visible mail content was omitted")
	}
}
