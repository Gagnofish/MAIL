package main

import (
	"strings"
	"testing"
)

func TestRelatedBackgroundLocations(t *testing.T) {
	const html = `<html><head><base href="../assets/"><style>
       .banner{background:linear-gradient(90deg, #103941, transparent),url("./banner.png") center/cover no-repeat}
       @media(max-width:640px){.banner{background-image:url('cid:small%40mail')}}
       </style></head><body bgcolor="#202020"><table width="100%" background="https://news.example.org/assets/banner.png">
       <tr><td class="banner" background="./icons/logo.png"><img src="https://news.example.org/assets/icons/logo.png"></td></tr>
       </table><img src="https://other.example.org/assets/icons/logo.png"></body></html>`
	const gif = "Content-Type: image/gif\r\nContent-Transfer-Encoding: base64\r\n"
	raw := "MIME-Version: 1.0\r\nContent-Type: multipart/related; boundary=sample\r\n\r\n" +
		"--sample\r\nContent-Type: text/html\r\nContent-Location: https://news.example.org/issue/123.html\r\n\r\n" + html + "\r\n" +
		"--sample\r\n" + gif + "Content-Location: https://news.example.org/assets/banner.png\r\n\r\n" + pixel64 + "\r\n" +
		"--sample\r\n" + gif + "Content-Location: icons/logo.png\r\n\r\n" + pixel64 + "\r\n" +
		"--sample\r\n" + gif + "Content-ID: <small@mail>\r\n\r\n" + pixel64 + "\r\n--sample--\r\n"
	v := parseMail([]byte(raw), false, request{Op: "read"}).View
	if v == nil || len(v.Images) != 3 || len(v.remote) != 1 || v.remote[0].address != "https://other.example.org/assets/icons/logo.png" {
		t.Fatalf("embedded locations should never need a public request: %+v", v)
	}
	for i, n := range []int{2, 1, 2} {
		if strings.Count(v.HTML, v.Images[i].Key) != n {
			t.Fatalf("inline image %d mismatched: %s", i, v.HTML)
		}
	}
	for _, want := range []string{`bgcolor="#202020"`, `linear-gradient(90deg, #103941, transparent)`, `center/cover no-repeat`, `@media(max-width:640px)`, `width="100%"`} {
		if !strings.Contains(v.HTML, want) {
			t.Errorf("lost %s: %s", want, v.HTML)
		}
	}
	if strings.Contains(v.HTML, "example.org") || strings.Contains(v.HTML, "cid:") {
		t.Error("original resource escaped into markup")
	}
}

func TestNewsletterOnlyQueuesArtwork(t *testing.T) {
	v := renderMail(`<style>
     @import url("https://fonts.example.org/a;v=1") screen;
     @IMPORT /* note */ "https://unused.example.org/b.css";
     @font-face/**/{font-family:"Curly } text"; src:url("https://fonts.example.org/opaque") format("woff2")}
     /* .old{background:url(https://unused.example.org/private)} */
     .label::before { content:"url(https://example.org/literal)"; }
     .ignored { cursor:url(https://unused.example.org/cursor), auto; filter:url(https://unused.example.org/filter) }
     @media (min-width:600px) { .card {background: url("https://cdn.example.org/hero(2).png") left top/cover,
         radial-gradient(#333,#444), URL(//cdn.example.org/panel.png) center repeat-y;}}
     .blocked{background:url('javascript:bad()'),url('data:image/svg+xml;base64,PHN2Zz4='),url(https://fonts.example.org/font.woff2?q=a)}
     </style><table><tr><td background="//cdn.example.org/panel.png"
       style="background: #fafafa url('https://cdn.example.org/hero(2).png') center / cover no-repeat;" onclick="bad()">Welcome</td></tr></table>`, "", nil)
	if v == nil || len(v.remote) != 2 || v.remote[0].address != "https://cdn.example.org/hero(2).png" ||
		v.remote[1].address != "https://cdn.example.org/panel.png" {
		t.Fatalf("wrong external artwork: %+v", v)
	}
	for _, key := range v.Remote {
		if strings.Count(v.HTML, key) != 2 {
			t.Fatalf("duplicate URL not mapped to the same slot: %s", v.HTML)
		}
	}
	for _, bad := range []string{"@import", "@font-face", "fonts.example.org", "unused.example.org", "cdn.example.org", "javascript:", "svg+xml", "onclick"} {
		if strings.Contains(strings.ToLower(v.HTML), bad) {
			t.Errorf("unexpected %q: %s", bad, v.HTML)
		}
	}
	for _, want := range []string{"radial-gradient(#333,#444)", "center / cover no-repeat", "repeat-y", "img-src data: blob:", "default-src 'none'"} {
		if !strings.Contains(v.HTML, want) {
			t.Errorf("missing %q: %s", want, v.HTML)
		}
	}
}

func TestResponsiveImageCandidates(t *testing.T) {
	const inline = "data:image/gif;base64," + pixel64
	v := renderMail(`<picture><source media="(min-width:640px)" srcset="https://cdn.example.org/w_640,h_320/banner.jpg 640w,//cdn.example.org/w_1280,h_640/banner.jpg 1280w">
        <img sizes="100vw" srcset="`+inline+` 1x, //cdn.example.org/high.png 2x, javascript:bad 3x, data:image/svg+xml;base64,AAA 4x,
        //bad.example.org/invalid 2abc" src="`+inline+`"></picture>`, "", nil)
	if v == nil || len(v.remote) != 3 || v.remote[0].address != "https://cdn.example.org/w_640,h_320/banner.jpg" ||
		v.remote[1].address != "https://cdn.example.org/w_1280,h_640/banner.jpg" ||
		v.remote[2].address != "https://cdn.example.org/high.png" {
		t.Fatal(v)
	}
	if !strings.Contains(v.HTML, v.Remote[0]+" 640w, "+v.Remote[1]+" 1280w") ||
		!strings.Contains(v.HTML, inline+" 1x, "+v.Remote[2]+" 2x") ||
		strings.Contains(v.HTML, "example.org") || strings.Contains(v.HTML, "javascript:") || strings.Contains(v.HTML, "svg+xml") {
		t.Fatal(v.HTML)
	}
}

func TestNewsletterPresentationAttributes(t *testing.T) {
	v := renderMail(`<div hidden>Preheader</div><table rules="rows" frame="box" bordercolor="#0088aa" cellspacing="0" cellpadding="4">
      <tr><th rowspan="2">Item</th><td colspan="3" nowrap>Amount</td></tr></table>
      <ol reversed start="3" type="i"><li value="2">Two</li></ol><input type="password" value="secret">`, "", nil)
	for _, want := range []string{`hidden="hidden"`, `nowrap="nowrap"`, `bordercolor="#0088aa"`, `frame="box"`, `rules="rows"`, `rowspan="2"`, `colspan="3"`, `cellspacing="0"`, `cellpadding="4"`, `reversed="reversed"`, `start="3"`, `type="i"`, `value="2"`} {
		if !strings.Contains(v.HTML, want) {
			t.Errorf("lost %q: %s", want, v.HTML)
		}
	}
	if strings.Contains(v.HTML, "secret") {
		t.Fatal("form data retained")
	}
}

func TestBackgroundCSSVariablesAndMalformedDeclarations(t *testing.T) {
	v := renderMail(`<style>
       :root { /* Header */ --cover:URL("https://art.example.org/a(2).png"); }
       .hero { background: linear-gradient(#11335566,#33445533),var(--cover); }
       .tile { /* Fallback */ BACKGROUND-IMAGE: image-set(url(//art.example.org/1.png) 1x, url(//art.example.org/2.png) 2x); }
       .feature { color: red; background:url("https://art.example.org/broken.png" "unexpected"); }
       .memo { background-image:url("https://art.example.org/truncated.png"
       </style><p>Text after malformed artwork</p>`, "", nil)
	if v == nil || len(v.remote) != 3 {
		t.Fatal(v)
	}
	for i, want := range []string{"https://art.example.org/a(2).png", "https://art.example.org/1.png", "https://art.example.org/2.png"} {
		if v.remote[i].address != want || !strings.Contains(v.HTML, v.remote[i].key) {
			t.Errorf("unexpected image %d: %+v", i, v)
		}
	}
	if !strings.Contains(v.HTML, "var(--cover)") || !strings.Contains(v.HTML, "Text after malformed artwork") || strings.Contains(v.HTML, "art.example.org") {
		t.Fatal(v.HTML)
	}
}

func TestLazyArtwork(t *testing.T) {
	v := renderMail(`<div>
	    <img data-src="https://img.example.org/hero" onload="bad()">
	    <img src="data:image/gif;base64,`+pixel64+`" data-original="https://img.example.org/logo">
	    <img src="https://img.example.org/main" data-src="https://unused.example.org/hidden">
	    <img width="1" height="1" data-src="https://unused.example.org/tiny">
	    <picture><source media="(max-width: 450px)" data-srcset="//img.example.org/mobile 2x">
	    <img data-src="cid:abc" data-srcset="javascript:evil 1x, //img.example.org/high 2x"></picture>
	    <img data-src="javascript:alert(1)" data-srcset="data:image/svg+xml;base64,AAAA 2x">
	    <button data-src="https://unused.example.org/button">Ignore</button></div>`, "", map[string]*picture{"abc": {Type: "image/png", Data: []byte("sample")}})
	if v == nil || len(v.Images) != 1 || len(v.remote) != 5 {
		t.Fatalf("unexpected image set: %+v", v)
	}
	for i, name := range []string{"hero", "logo", "main", "mobile", "high"} {
		if v.remote[i].address != "https://img.example.org/"+name || !strings.Contains(v.HTML, v.remote[i].key) {
			t.Fatalf("incorrect artwork %d: %v", i, v.remote)
		}
	}
	for _, bad := range []string{"data-src", "data-original", "onload=", "javascript:", ".example.org", "image/svg+xml"} {
		if strings.Contains(v.HTML, bad) {
			t.Errorf("unexpected raw attribute or URL %q", bad)
		}
	}
}
