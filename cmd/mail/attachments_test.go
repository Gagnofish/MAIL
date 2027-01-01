package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAttachmentUpload(t *testing.T) {
	ctx := context.Background()
	v := &testVault{c: credential{testAddress, dummy, 1}}
	a := &app{vault: v}
	defer a.disconnect()
	// 12 files, including an empty attachment and a large file. Boundaries
	// deliberately cross the transfer blocks. No SMTP traffic is generated.
	original := bytes.Repeat([]byte("unmodified1234"), 1000000)
	q := request{Op: "upload", Email: testAddress}
	for i := 0; i < len(original); i += transferBlock {
		q.Offset = uint32(i)
		q.Block = original[i:min(i+transferBlock, len(original))]
		ack := a.handle(ctx, q)
		if ack.Error != "" || ack.Next == "" || q.Ticket != "" && ack.Next != q.Ticket {
			t.Fatal("upload", i, ack.Error)
		}
		q.Ticket = ack.Next
	}
	if r := a.handle(ctx, q); r.Error != "attachment" {
		t.Fatal("out-of-order upload accepted")
	}
	d := &outgoing{To: "a@example.org", Body: "正文", Subject: "报告"}
	for i := 0; i < 11; i++ {
		d.Files = append(d.Files, file{Name: fmt.Sprintf("文件%d.txt", i), Size: int64(i)})
	}
	d.Files = append(d.Files, file{Name: "large.bin", Size: int64(len(original) - 55)})
	submit := request{Op: "send", Email: testAddress, Ticket: q.Ticket, Compose: d}
	if !a.bindUpload(submit) {
		t.Fatal("valid length table rejected")
	}
	msg, code := makeLetter(testAddress, d, false)
	if code != "" || len(msg.raw) > messageLimit || len(msg.raw) < 18<<20 {
		t.Fatalf("encoded %d, code=%s", len(msg.raw), code)
	}
	t.Logf("12 attachments, %d raw bytes, %d MIME bytes", len(original), len(msg.raw))
	r := parseMail(msg.raw, false, request{Op: "read"})
	if r.Mail == nil || len(r.Mail.Files) != 12 {
		t.Fatal("lost attachment")
	}
	current := 0
	for i, f := range d.Files {
		if !bytes.Equal(original[current:current+len(f.Data)], f.Data) {
			t.Fatal("wrong boundary", i)
		}
		current += len(f.Data)
	}
	got := parseMail(msg.raw, false, request{Op: "download", Part: r.Mail.Files[11].Part})
	if got.File == nil || !bytes.Equal(got.File.Data, original[55:]) {
		t.Fatal("MIME round trip failed")
	}
	// A borrowed ticket may not survive a credential change.
	v.c.version++
	if r := a.handle(ctx, submit); r.Error != "attachment" || a.upload != nil {
		t.Fatal("stale upload reused", r.Error)
	}
}

func TestAttachmentSizeAndIncomplete(t *testing.T) {
	d := outgoing{To: "to@example.org", Files: []file{{Name: "large", Data: make([]byte, 14_800_000)}}}
	// Base64 alone fits. MIME line wrapping and headers take it over 20 MB.
	for _, draft := range []bool{true, false} {
		if _, code := makeLetter(testAddress, &d, draft); code != "mailSize" {
			t.Fatal("MIME overhead ignored", code)
		}
	}
	a := &app{vault: &testVault{credential{testAddress, dummy, 1}}}
	defer a.disconnect()
	ctx := context.Background()
	r := a.handle(ctx, request{Op: "upload", Email: testAddress, Block: []byte{1}})
	if r.Next == "" {
		t.Fatal("no upload ticket")
	}
	q := request{Op: "send", Email: testAddress, Ticket: r.Next, Compose: &outgoing{Files: []file{{Size: 2}}}}
	if r = a.handle(ctx, q); r.Error != "attachment" || a.upload != nil {
		t.Fatal("incomplete upload not rejected", r.Error)
	}
	if r = a.handle(ctx, q); r.Error != "attachment" {
		t.Fatal("unexpected reuse")
	}
	if r = a.handle(ctx, request{Op: "upload", Email: testAddress, Block: make([]byte, transferBlock+1)}); r.Error != "attachment" {
		t.Fatal("oversized block accepted")
	}
}

func TestAttachmentDownload(t *testing.T) {
	// A folded MIME part large enough to exercise the old raw and IPC limits.
	payload := bytes.Repeat([]byte("abcd0123456789"), 1000000)
	encoded := base64.StdEncoding.EncodeToString(payload)
	var body strings.Builder
	for len(encoded) > 76 {
		body.WriteString(encoded[:76])
		body.WriteString("\r\n")
		encoded = encoded[76:]
	}
	body.WriteString(encoded)
	wire := body.String()
	if len(wire) <= 18<<20 {
		t.Fatal("fixture too small")
	}
	hdr := "Content-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=report.bin\r\nContent-Transfer-Encoding: base64\r\n\r\n"
	client, server := net.Pipe()
	server.SetDeadline(time.Now().Add(45 * time.Second))
	done := make(chan struct{})
	defer func() { client.Close(); <-done }()
	go func() {
		defer close(done)
		defer server.Close()
		rd := bufio.NewReader(server)
		re := regexp.MustCompile(`BODY\.PEEK\[2\]<(\d+)\.(\d+)>`)
		expected := 0
		fmt.Fprint(server, "* OK [CAPABILITY IMAP4rev1] ready\r\n")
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
			case strings.HasPrefix(cmd, "UID FETCH 55 "):
				fields := re.FindStringSubmatch(cmd)
				if len(fields) != 3 {
					t.Error("expected partial PEEK")
					return
				}
				pos, _ := strconv.Atoi(fields[1])
				n, _ := strconv.Atoi(fields[2])
				if pos != expected || n > wireBlock || n <= 0 || pos+n > len(wire) {
					t.Error("bad range", pos, n, expected)
					return
				}
				fmt.Fprint(server, "* 1 FETCH (UID 55 FLAGS ()")
				if pos == 0 {
					fmt.Fprintf(server, " BODY[2.MIME]<0> {%d}\r\n%s", len(hdr), hdr)
				}
				fmt.Fprintf(server, " BODY[2]<%d> {%d}\r\n%s)\r\n", pos, n, wire[pos:pos+n])
				expected += n
			default:
				t.Errorf("unexpected IMAP command %s", cmd)
				return
			}
			fmt.Fprintf(server, "%s OK done\r\n", tag)
		}
	}()
	m, err := login(client, "test", dummy)
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	if _, err := m.selectFolder("INBOX", true); err != nil {
		t.Fatal(err)
	}
	m.cache.remember(cachedLetter{uid: 55, raw: []byte("cached"), parts: []sectionPart{{path: []int{2}, size: int64(len(wire)), deferFile: true}}})
	q := request{Op: "download", Chunked: true, Folder: "INBOX", UID: 55, Validity: 123, Part: sectionOffset + 1}
	last := 0
	for {
		r, err := m.query(q)
		if err != nil || r.Error != "" || r.File == nil {
			t.Fatalf("at %d: %v / %v", q.Offset, err, r.Error)
		}
		data := r.File.Data
		if len(data) > transferBlock || r.File.Name != "report.bin" || r.Progress < last || r.Progress > 100 {
			t.Fatal("invalid chunk", r.Progress)
		}
		last = r.Progress
		end := int(q.Offset) + len(data)
		if end > len(payload) || !bytes.Equal(data, payload[q.Offset:end]) {
			t.Fatal("changed attachment", q.Offset)
		}
		if raw, err := json.Marshal(r); err != nil || len(raw) > 900000 {
			t.Fatal("chunk exceeds native frame")
		}
		if r.Next == "" {
			if end != len(payload) || last != 100 {
				t.Fatal("incomplete download")
			}
			break
		}
		if q.Offset == 0 {
			bad := q
			bad.Ticket = r.Next
			if r, _ := m.query(bad); r.Error != "attachment" {
				t.Fatal("duplicate offset accepted")
			}
			bad.Offset = uint32(end)
			bad.Part++
			if r, _ := m.query(bad); r.Error != "attachment" {
				t.Fatal("wrong part accepted")
			}
		}
		q.Offset = uint32(end)
		q.Ticket = r.Next
	}
	if m.download != nil {
		t.Fatal("retained finished download")
	}
}

func TestAttachmentBrokenStream(t *testing.T) {
	m := &mailbox{}
	defer m.stopDownload()
	s := "Content-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=x\r\nContent-Transfer-Encoding: base64\r\n\r\n"
	q := request{Op: "download", Part: 1, Chunked: true}
	for _, broken := range []string{"YWJ", "%%%"} {
		r, _ := m.openDownload(q, strings.NewReader(s+broken), 1, func() int { return 0 })
		if r.File != nil || r.Error == "" || m.download != nil {
			t.Fatal("corrupt data returned")
		}
	}
	r, _ := m.openDownload(q, strings.NewReader(s), 1, func() int { return 0 })
	if r.Error != "" || r.File == nil || len(r.File.Data) > 0 || r.Next != "" {
		t.Fatal("empty attachment")
	}
}

func TestAttachmentListAndBlockBoundaries(t *testing.T) {
	compose := &outgoing{To: "test@example.org"}
	for i := 0; i < 180; i++ {
		compose.Files = append(compose.Files, file{Name: fmt.Sprintf("small-%d.txt", i), Data: []byte("file")})
	}
	msg, code := makeLetter(testAddress, compose, false)
	if code != "" {
		t.Fatal(code)
	}
	list := parseMail(msg.raw, false, request{Op: "read"})
	if list.Mail == nil || list.Clipped || len(list.Mail.Files) != len(compose.Files) {
		t.Fatal("truncated attachment list")
	}
	box := &mailbox{}
	defer box.stopDownload()
	q := request{Op: "download", Chunked: true, Part: list.Mail.Files[179].Part}
	last, err := box.openDownload(q, bytes.NewReader(msg.raw), q.Part, func() int { return 0 })
	if err != nil || last.File == nil || string(last.File.Data) != "file" || last.File.Name != "small-179.txt" {
		t.Fatal("cannot open last attachment")
	}
	// A full final block must still receive a successful EOF confirmation.
	const header = "Content-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=example\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n"
	body := strings.Repeat("=41=42=43\r\n", transferBlock/5)
	body += strings.Repeat("=41", transferBlock%5)
	q.Part = 1
	start, err := box.openDownload(q, strings.NewReader(header+body), q.Part, func() int { return 100 })
	if err != nil || start.File == nil || len(start.File.Data) != transferBlock || start.Next == "" || start.Progress != 99 {
		t.Fatal("incorrect boundary", err, start.Error)
	}
	q.Ticket = start.Next
	q.Offset = transferBlock
	done, err := box.continueDownload(q)
	if err != nil || done.Next != "" || done.Progress != 100 || done.File == nil || len(done.File.Data) != 0 || box.download != nil {
		t.Fatal("missing final confirmation")
	}
}

func TestSizeEstimateWithoutFileContents(t *testing.T) {
	ctx := context.Background()
	a := &app{vault: &testVault{credential{testAddress, dummy, 1}}}
	defer a.disconnect()
	d := &outgoing{Body: "测试\n正文", Subject: "附件", To: "one@example.org", Bcc: "hidden@example.org"}
	for _, n := range []int64{0, 1, 56, 57, 58, 114, 115, 1048577} {
		d.Files = append(d.Files, file{Name: fmt.Sprintf("截图-%d.png", n), Size: n})
	}
	q := request{Op: "estimate", Email: testAddress, Compose: d}
	r := a.handle(ctx, q)
	if r.Error != "" || r.Estimated == 0 || a.box != nil || a.upload != nil {
		t.Fatal("unexpected estimate", r.Error, r.Estimated)
	}
	for i := range d.Files {
		d.Files[i].Data = make([]byte, d.Files[i].Size)
	}
	msg, code := makeLetter(testAddress, d, false)
	// Date/Message-ID generation can change a few header bytes.
	if diff := int64(len(msg.raw)) - r.Estimated; code != "" || diff < -6 || diff > 6 {
		t.Fatalf("estimate %d actual %d code %s", r.Estimated, len(msg.raw), code)
	}
	d.To = ""
	d.Files = []file{{Name: "big.bin", Size: 14_800_000}}
	if r := a.handle(ctx, q); r.Error != "mailSize" {
		t.Fatal("overhead not detected", r.Error)
	}
	d.Files[0].Size = 14_000_000
	if r := a.handle(ctx, q); r.Error != "" || r.Estimated < 19_000_000 || r.Estimated > messageLimit {
		t.Fatal("preview before recipient", r.Error)
	}
	d.Files[0].Size = -1
	if r := a.handle(ctx, q); r.Error != "attachment" {
		t.Fatal("bad size accepted")
	}
}

type forwardInbox struct {
	m    mailbox
	data []byte
}

func (b *forwardInbox) close() { b.m.stopDownload() }
func (b *forwardInbox) query(q request) (response, error) {
	if q.Op != "download" || !q.Chunked || q.UID != 7 || q.Validity != 42 {
		return fail("input"), nil
	}
	if q.Ticket != "" {
		return b.m.continueDownload(q)
	}
	return b.m.openDownload(q, bytes.NewReader(b.data), 1, func() int { return 50 })
}

func TestInlineDocuments(t *testing.T) {
	raw := mixedParts(
		"Content-Type: text/plain; name=body.txt\r\n\r\nRead this",
		"Content-Type: image/gif; name=trip.gif\r\nContent-Disposition: inline\r\nContent-Transfer-Encoding: base64\r\n\r\n"+pixel64,
		"Content-Type: application/pdf\r\nContent-Disposition: inline; filename*=UTF-8''r%C3%A9sum%C3%A9.pdf\r\n\r\nfile",
		"Content-Type: text/calendar\r\n\r\nBEGIN:VCALENDAR",
		"Content-Type: image/heic\r\nContent-Disposition: inline\r\nContent-ID: <image>\r\n\r\nimage",
	)
	r := parseMail(raw, false, request{Op: "read"})
	if r.Body != "Read this" || r.View == nil || len(r.View.Images) != 1 || len(r.Mail.Files) != 4 {
		t.Fatalf("missing inline files or duplicate body: %q %+v", r.Body, r.Mail)
	}
	pic, _ := base64.StdEncoding.DecodeString(pixel64)
	for i, name := range []string{"trip.gif", "résumé.pdf", "invite.ics", "image.heic"} {
		f := r.Mail.Files[i]
		data := []string{string(pic), "file", "BEGIN:VCALENDAR", "image"}[i]
		if f.Name != name || f.Part != i+2 || f.Size != int64(len(data)) {
			t.Fatal("file metadata", f)
		}
		q := request{Op: "download", Part: f.Part, Chunked: true}
		m := mailbox{}
		out, err := m.openDownload(q, bytes.NewReader(raw), q.Part, func() int { return 100 })
		if err != nil || out.File == nil || out.File.Name != name || string(out.File.Data) != data {
			t.Fatal(name, out.Error, err)
		}
		if legacy := parseMail(raw, false, q); legacy.File == nil || string(legacy.File.Data) != data {
			t.Fatal("legacy download", name)
		}
	}
	b := &forwardInbox{data: []byte("Content-Type: application/pdf\r\nContent-Disposition: inline\r\n\r\nfile")}
	a := &app{vault: &testVault{c: credential{testAddress, dummy, 1}}, account: testAddress, version: 1, box: b}
	defer a.disconnect()
	out := a.handle(t.Context(), request{Op: "stageAttachment", Email: testAddress, UID: 7, Validity: 42, Part: 1})
	if out.File == nil || out.File.Name != "attachment.pdf" || out.File.Size != 4 || out.File.Data != nil {
		t.Fatal("inline forward", out.Error)
	}
}

func TestForwardMixedFiles(t *testing.T) {
	ctx := context.Background()
	v := &testVault{c: credential{testAddress, dummy, 1}}
	b := &forwardInbox{}
	a := &app{vault: v, account: testAddress, version: 1, box: b}
	defer a.disconnect()
	head := []byte("Content-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=file.bin\r\n\r\n")
	q := request{Op: "stageAttachment", Email: testAddress, UID: 7, Validity: 42, Part: 1}
	local := []byte("local")
	r := a.handle(ctx, request{Op: "upload", Email: testAddress, Block: local})
	q.At, q.Staged = uint32(len(local)), r.Next
	data := bytes.Repeat([]byte("abc"), transferBlock/3)
	b.data = append(head, data...)
	r = a.handle(ctx, q)
	if r.File == nil || r.File.Size != transferBlock || r.File.Data != nil || r.Staged != q.Staged || r.Next == "" {
		t.Fatalf("missing metadata or leaked data: %s", r.Error)
	}
	if raw := r.encode(ctx); len(raw) > 300 || bytes.Contains(raw, []byte("\"data\"")) {
		t.Fatal("forwarded content escaped to UI")
	}
	q.Ticket, q.Offset = r.Next, transferBlock
	if r = a.handle(ctx, q); r.Error != "attachment" {
		t.Fatal("accepted stale combined offset")
	}
	q.At += transferBlock
	r = a.handle(ctx, q)
	if r.Error != "" || r.Next != "" || r.File == nil || r.File.Size != 0 || r.Staged != q.Staged {
		t.Fatal("lost final empty block")
	}
	q.Ticket, q.Offset = "", 0
	b.data = head
	r = a.handle(ctx, q)
	if r.Error != "" || r.Staged != q.Staged || r.File == nil || r.File.Size != 0 {
		t.Fatal("empty file failed")
	}
	last := []byte("last")
	r = a.handle(ctx, request{Op: "upload", Email: testAddress, Block: last, Ticket: q.Staged, Offset: q.At})
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	d := &outgoing{Files: []file{{Size: 5}, {Size: transferBlock}, {}, {Size: 4}}}
	if !a.bindUpload(request{Ticket: q.Staged, Compose: d}) || !bytes.Equal(d.Files[0].Data, local) ||
		!bytes.Equal(d.Files[1].Data, data) || len(d.Files[2].Data) != 0 || !bytes.Equal(d.Files[3].Data, last) {
		t.Fatal("mixed file boundaries changed")
	}
	v.c.version++
	if r = a.handle(ctx, q); r.Error != "attachment" || a.upload != nil {
		t.Fatal("stale forward survived account change")
	}
}

func TestForwardSizes(t *testing.T) {
	raw := []byte("Content-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=a\r\nContent-Transfer-Encoding: base64\r\n\r\nYWJjZA==")
	r := parseMail(raw, false, request{Op: "read"})
	if r.Mail == nil || len(r.Mail.Files) != 1 || r.Mail.Files[0].Size != 4 {
		t.Fatal("expected decoded file size")
	}
	for _, enc := range []string{"7bit", "binary", "quoted-printable", "base64"} {
		p := sectionPart{deferFile: true, encoding: enc, size: 7800}
		var f file
		p.describeSize(&f)
		if enc == "base64" && (f.Approx != 5700 || f.Size != 0) ||
			enc == "quoted-printable" && (f.Size != 0 || f.Approx != 0) ||
			(enc == "7bit" || enc == "binary") && f.Size != 7800 {
			t.Fatalf("misclassified %s size", enc)
		}
	}
}
