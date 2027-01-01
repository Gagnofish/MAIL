//go:build measure

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// Synthetic input for tools/appearance_test.py. Exercise the real renderer
// with both related artwork and a mock remote response. No mailbox needed.
func TestAppearanceFixtures(t *testing.T) {
	if os.Getenv("MAIL_APPEARANCE") != "1" {
		t.Skip("use tools/appearance_test.py")
	}
	icon, err := assets.ReadFile("edge/icon128.png")
	if err != nil {
		t.Fatal(err)
	}
	messages := []string{
		`<html style="background:#bdd1d8"><body style="margin:24px;padding:8px;background:#fff">
        <table cellpadding="5" cellspacing="0"><colgroup><col span="2" width="120"></colgroup>
        <tr><td nowrap>One</td><td bgcolor="#aabbcc">Two</td></tr></table>
        <ol start="7" reversed><li value="4">Item</li></ol><p hidden>invisible</p></body></html>`,
		`<html><head><style>
        @import "https://unused.example.org/tracker.css";
        body {background:#edfaee; margin:16px 8px;color:#112266}
        table {border-collapse:collapse}
        td {padding:30px;background-image:linear-gradient(120deg,rgba(0,0,0,.4),transparent),url("cid:logo");
            background-size:auto,cover;background-repeat:no-repeat;background-position:center, 3px 25%;
            border-radius:12px;box-shadow:0 3px 9px #0001}
        @media(max-width:620px){td{padding:4px} table{width:100%}}
        @media(prefers-color-scheme:dark){body{color:white;background-color:#223344}td{padding-left:8px}}
        </style></head><body><table width="620" align="center"><tr><td id="sender-id" class="sender">
        <img width="600" height="300" src="cid:logo" onerror="alert(1)">
        <p>Summer promotion</p></td></tr></table>` + strings.Repeat("<div>offer</div>", 48) + `</body></html>`,
		`<style>body{background:#ffeedd url("https://images.example.org/banner.png") no-repeat center/cover}</style>
        <div style="background-image:linear-gradient(90deg,#fff,transparent),url(https://images.example.org/banner.png)">
        <img width="300" height="150" alt="Banner" src="https://images.example.org/banner.png"></div>
        <img height="24" width="24" style="height:16px;width:16px" src="cid:logo">
        <img src="https://images.example.org/pixel.gif" width="1" height="1">`,
		`<body style="background-image:linear-gradient(transparent,#0001)"><p>Fade</p></body>`,
		`<p style="color:#202124">Sender ink</p>`,
		`<body><div>Heading</div><style>p { color:#24292f }</style><p>Body rule</p></body>`,
	}
	for _, body := range append(messages, paperSamples()...) {
		v := renderMail(body, "", map[string]*picture{"logo": {Type: "image/png", Data: icon}})
		if v == nil {
			t.Fatal("missing fixture")
		}
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println("MAIL_SAMPLE", string(b))
	}
}
