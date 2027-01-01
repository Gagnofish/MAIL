package main

import (
	"strings"
	"testing"
)

func TestRelatedWithoutBase(t *testing.T) {
	const html = `<style>.hero{background:url("./assets/hero.gif")}</style><div class="hero">
 <table background="assets/hero.gif"><tr><td><img src="https://cdn.example.org/images/tile.gif"></td></tr></table>
 <img srcset="./assets/hero.gif 1x, https://cdn.example.org/images/tile.gif#icon 2x">
 <img src="https://other.example.org/images/tile.gif">
 <img src="https://cdn.example.org/images/tile.gif?v=2"></div>`
	const part = "--sample\r\nContent-Type: image/gif\r\nContent-Transfer-Encoding: base64\r\nContent-Location: "
	raw := "MIME-Version: 1.0\r\nContent-Type: multipart/related; boundary=sample\r\n\r\n" +
		"--sample\r\nContent-Type: text/html\r\n\r\n" + html + "\r\n" +
		part + "assets/hero.gif\r\n\r\n" + pixel64 + "\r\n" +
		part + "//cdn.example.org/images/tile.gif\r\n\r\n" + pixel64 + "\r\n--sample--\r\n"
	v := parseMail([]byte(raw), false, request{Op: "read"}).View
	if v == nil || len(v.Images) != 2 || len(v.remote) != 2 || v.remote[0].address != "https://other.example.org/images/tile.gif" || v.remote[1].address != "https://cdn.example.org/images/tile.gif?v=2" {
		t.Fatalf("embedded image incorrectly dropped or queued: %+v", v)
	}
	if strings.Count(v.HTML, v.Images[0].Key) != 3 || strings.Count(v.HTML, v.Images[1].Key) != 2 || strings.Contains(v.HTML, "example.org") {
		t.Fatal(v.HTML)
	}
}

func TestRelatedAliasesStayLocalAndUnambiguous(t *testing.T) {
	parts := map[string]*picture{
		"img/a.gif":   {location: "img/a.gif"},
		"./img/a.gif": {location: "./img/a.gif"},
		"img/b.gif":   {location: "img/b.gif"},
		"logo@mail":   {},
	}
	v := renderMail(`<img src="./img/../img/a.gif"><img src="./logo@mail"><img src="./else/b.gif">
   <img src="./img/b.gif?v=1"><img src="/img/b.gif"><img src="cid:unknown">
   <img src="img/a.gif"><img src="./img/b.gif#image"><img src="cid:logo%40mail">`, "", parts)
	if v == nil || len(v.remote) != 0 || len(v.Images) != 3 || strings.Count(v.HTML, "src=\"mailasset-") != 3 ||
		parts["img/a.gif"].Key == "" || parts["./img/a.gif"].Key != "" || parts["img/b.gif"].Key == "" || parts["logo@mail"].Key == "" {
		t.Fatalf("incorrect local match: %+v", v)
	}
}

func TestRelatedLocationPreservesURIComponents(t *testing.T) {
	const base = "Content-Location: https://cdn.example.org/index.html\r\n"
	for _, tc := range []struct{ name, base, location, match, other string }{
		{"query case", "", "//cdn.example.org/i.gif?sig=Ab", "i.gif?sig=Ab#preview", "i.gif?sig=ab#preview"},
		{"path case", "", "//cdn.example.org/A.gif", "A.gif#icon", "a.gif#icon"},
		{"exact case", "", "https://cdn.example.org/a.gif", "a.gif", "A.gif"},
		{"escaped fragment", base, "i%23detail.gif", "i%23detail.gif#icon", "i"},
		{"escaped query", "", "//cdn.example.org/i%3Fone", "i%3Fone", "i?one#icon"},
		{"escaped separator", "", "//cdn.example.org/a%2Fb.gif", "a%2Fb.gif", "a/b.gif#icon"},
		{"hash in query", base, "i.gif?sig=A%23B", "i.gif?sig=A%23B", "i.gif?sig=A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := "https://cdn.example.org/" + tc.other
			raw := "MIME-Version: 1.0\r\nContent-Type: multipart/related; boundary=s\r\n\r\n" +
				"--s\r\nContent-Type: text/html\r\n" + tc.base + "\r\n" +
				`<img src="https://CDN.example.org/` + tc.match + `"><img src="` + other + `">` +
				"\r\n--s\r\nContent-Type: image/gif\r\nContent-Disposition: attachment; filename=inline.gif\r\n" +
				"Content-Transfer-Encoding: base64\r\nContent-Location: " + tc.location + "\r\n\r\n" + pixel64 + "\r\n--s--\r\n"
			v := parseMail([]byte(raw), false, request{Op: "read"}).View
			if v == nil || len(v.Images) != 1 || len(v.remote) != 1 || v.remote[0].address != other {
				t.Fatalf("wrong inline match: %+v", v)
			}
		})
	}
}
