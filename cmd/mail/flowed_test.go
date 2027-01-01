package main

import (
	"strings"
	"testing"
)

func TestFlowedAndFixedMail(t *testing.T) {
	for _, tc := range []struct{ label, options, raw, want string }{
		{"paragraph", "; format=flowed", "Two \r\nwords\r\nNew line", "Two words\nNew line"},
		{"utf8", "; FoRMat=Flowed; DELSP=Yes", "跨设备 \r\n收信  \r\nMAIL", "跨设备收信 MAIL"},
		{"quote", "; format=flowed", ">> one \n>> two\n>three \n> four", ">> one two\n> three four"},
		{"quote changes", "; format=flowed; delsp=yes", "line \r\n> quote \r\n>> nested \r\n> quote \r\nend", "line\n> quote\n>> nested\n> quote\nend"},
		{"stuffing", "; format=flowed", "    X\n From sender\n >literal\n> >content", "   X\nFrom sender\n>literal\n> >content"},
		{"signature", "; format=flowed; delsp=yes", "Hi \n-- \nWriter\n> old \n> -- \n> Sender", "Hi\n-- \nWriter\n> old\n> -- \n> Sender"},
		{"fixed", "; format=fixed; delsp=yes", "   indent \r\nline two\r\n-- \r\n", "   indent \r\nline two\r\n-- "},
		{"quoted printable", "; format=flowed\r\nContent-Transfer-Encoding: quoted-printable", "From=20\r\nmail\r\n\r\nNext", "From mail\n\nNext"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			raw := "Content-Type: text/plain; charset=UTF-8" + tc.options + "\r\n\r\n" + tc.raw
			r := parseMail([]byte(raw), false, request{Op: "read"})
			if r.Error != "" || r.Body != tc.want || r.View != nil {
				t.Fatalf("got %q, want %q", r.Body, tc.want)
			}
		})
	}
}

func TestFlowedMultipart(t *testing.T) {
	const raw = "Content-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/plain; format=flowed\r\n\r\nFirst \r\npart\r\n" +
		"--b\r\nContent-Type: text/html; format=flowed; delsp=yes\r\n\r\n<pre>X \r\nY</pre>\r\n" +
		"--b\r\nContent-Type: text/plain; name=doc.txt; format=flowed\r\nContent-Disposition: attachment; filename=doc.txt\r\n\r\nAttachment \r\nraw\r\n--b--\r\n"
	r := parseMail([]byte(raw), false, request{Op: "read"})
	if r.View == nil || !strings.Contains(r.View.HTML, "First part") || !strings.Contains(r.View.HTML, "<pre>X \nY</pre>") || len(r.Mail.Files) != 1 {
		t.Fatal("flowed parameter changed another MIME part", r.View)
	}
	file := parseMail([]byte(raw), false, request{Op: "download", Part: r.Mail.Files[0].Part})
	if file.File == nil || string(file.File.Data) != "Attachment \r\nraw" {
		t.Fatal("attachment byte contents changed")
	}
}
