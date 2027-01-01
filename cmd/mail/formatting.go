package main

import (
	"html"
	"io"
	"strings"

	"github.com/emersion/go-message/mail"
)

// The editor only supplies text and three style bits. Never accept sender
// HTML, pasted markup, browser URLs or CSS as outbound message content.
type textRun struct {
	Text  string `json:"text"`
	Style uint8  `json:"style,omitempty"`
}

func (d *outgoing) formatted() (string, bool) {
	if len(d.Runs) > 4096 {
		return "", false
	}
	var out strings.Builder
	remaining := d.Body
	tags := [...]string{"strong", "em", "u"}
	out.WriteString(`<div dir="auto" style="white-space:pre-wrap;overflow-wrap:anywhere">`)
	for _, run := range d.Runs {
		if run.Style > 7 || run.Text == "" || !strings.HasPrefix(remaining, run.Text) || strings.ContainsAny(run.Text, "\r\x00") {
			return "", false
		}
		remaining = remaining[len(run.Text):]
		for i, name := range tags {
			if run.Style&(1<<i) != 0 {
				out.WriteString("<" + name + ">")
			}
		}
		out.WriteString(strings.ReplaceAll(html.EscapeString(run.Text), "\n", "<br>"))
		for i := len(tags) - 1; i >= 0; i-- {
			if run.Style&(1<<i) != 0 {
				out.WriteString("</" + tags[i] + ">")
			}
		}
	}
	out.WriteString("</div>")
	return out.String(), remaining == ""
}

func writeTextPart(create func(mail.InlineHeader) (io.WriteCloser, error), kind, body string) bool {
	var h mail.InlineHeader
	h.SetContentType(kind, map[string]string{"charset": "utf-8"})
	p, err := create(h)
	if err != nil {
		return false
	}
	_, err = io.WriteString(p, body)
	return p.Close() == nil && err == nil
}

func (d *outgoing) writeText(w *mail.Writer) string {
	if len(d.Runs) == 0 {
		if !writeTextPart(w.CreateSingleInline, "text/plain", d.Body) {
			return "input"
		}
		return ""
	}
	rich, ok := d.formatted()
	if !ok {
		return "formatting"
	}
	group, err := w.CreateInline()
	if err != nil || !writeTextPart(group.CreatePart, "text/plain", d.Body) ||
		!writeTextPart(group.CreatePart, "text/html", rich) || group.Close() != nil {
		return "input"
	}
	return ""
}
