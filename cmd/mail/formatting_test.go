package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestFormattedAlternative(t *testing.T) {
	d := outgoing{To: "one@example.org", Cc: "two@example.org", Bcc: "secret@example.org", Subject: "会议纪要", ReplyID: "topic@example.org",
		Body:  "周五见 🌄\n别忘记 <img src=x> & \"路线图\"",
		Runs:  []textRun{{"周五见 🌄", 1}, {"\n", 0}, {"别忘记 ", 6}, {"<img src=x>", 7}, {" & \"路线图\"", 0}},
		Files: []file{{Name: "计划.txt", Data: []byte("demo")}}}
	msg, code := makeLetter(testAddress, &d, false)
	if code != "" || !slices.Contains(msg.rcpt, d.Bcc) || bytes.Contains(msg.raw, []byte(d.Bcc)) || !bytes.Contains(msg.raw, []byte("multipart/alternative")) || !bytes.Contains(msg.raw, []byte("References: <topic@example.org>")) {
		t.Fatalf("invalid formatted message %q", code)
	}
	r := parseMail(msg.raw, false, request{})
	if r.Mail == nil || len(r.Mail.Files) != 1 || r.Mail.Files[0].Name != d.Files[0].Name || strings.ReplaceAll(r.Body, "\r\n", "\n") != d.Body || r.View == nil {
		t.Fatalf("formatted round trip %q %v %v", r.Body, r.Error, r.Mail)
	}
	for _, expect := range []string{"<strong>周五见 🌄</strong>", "<br", "<em><u>别忘记 </u></em>", "&lt;img src=x&gt;", "&amp;"} {
		if !strings.Contains(r.View.HTML, expect) {
			t.Fatal("formatted message missing", expect, r.View.HTML)
		}
	}
	if len(r.View.Remote) != 0 || len(r.View.Images) != 0 {
		t.Fatal("pasted text turned into an active image")
	}
	got := parseMail(msg.raw, false, request{Op: "download", Part: r.Mail.Files[0].Part})
	if got.File == nil || !bytes.Equal(got.File.Data, d.Files[0].Data) {
		t.Fatal("attachment changed")
	}
	draft, code := makeLetter(testAddress, &d, true)
	if code != "" || !bytes.Contains(draft.raw, []byte(d.Bcc)) || !bytes.Contains(draft.raw, []byte("text/html")) {
		t.Fatal("draft lost recipient or formatting")
	}
	d.Files = []file{{Name: "计划.txt", Size: 4}}
	estimate, code := buildLetter(testAddress, &d, false, true)
	if code != "" || absEstimate(estimate.estimated-int64(len(msg.raw))) > 8 {
		t.Fatalf("missing formatting in size estimate: got %d, want approx %d", estimate.estimated, len(msg.raw))
	}
	d.Runs = nil
	plain, code := buildLetter(testAddress, &d, false, true)
	if code != "" || plain.estimated >= estimate.estimated {
		t.Fatal("formatted size estimate did not include both alternatives")
	}
}
func absEstimate(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

func TestFormattingRejectsMismatchedParts(t *testing.T) {
	for _, runs := range [][]textRun{
		{{"hidden", 0}}, {{"abc", 8}}, {{"ab", 1}}, {{"abc", 1}, {"", 0}}, {{"abc", 1}, {"x", 1}}, make([]textRun, 4097),
	} {
		d := &outgoing{To: "one@example.org", Body: "abc", Runs: runs}
		for _, estimate := range []bool{true, false} {
			if _, code := buildLetter(testAddress, d, false, estimate); code != "formatting" {
				t.Fatal("accepted malformed formatting", code)
			}
		}
	}
}
