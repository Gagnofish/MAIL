package main

import (
	"regexp"
	"strings"
)

var fontFile = regexp.MustCompile(`(?i)[.](?:woff2?|ttf|otf|eot)(?:[?#]|$)`)

// The renderer only has an image loader. Don't spend image slots on
// cursors, stylesheet imports, filters, font sources or CSS feature tests.
var artworkProperties = words(`background background-image border-image border-image-source
    list-style list-style-image content mask mask-image mask-border mask-border-source
    -webkit-border-image -webkit-mask -webkit-mask-image -webkit-mask-box-image`)

// Scan quoted CSS strings and comments as units. An apparent url() inside
// generated text, a font rule or a comment must never enqueue a download.
func cssLiteral(s string, i int) int {
	switch s[i] {
	case '/':
		if strings.HasPrefix(s[i:], "/*") {
			if n := strings.Index(s[i+2:], "*/"); n >= 0 {
				return i + 4 + n
			}
			return len(s)
		}
	case '"', '\'':
		for j := i + 1; j < len(s); j++ {
			if s[j] == s[i] {
				return j + 1
			}
			if s[j] == '\\' {
				j++
			}
		}
		return len(s)
	}
	return i
}

// Consume an @import or @font-face, including quoted braces, semicolons
// in data URIs and comments. Keep following responsive rules intact.
func cssRuleEnd(s string, i int) int {
	depth := 0
	for i < len(s) {
		if end := cssLiteral(s, i); end != i {
			i = end
			continue
		}
		switch s[i] {
		case '{', '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case '}':
			if depth == 0 {
				return i
			}
			depth--
			if depth == 0 {
				return i + 1
			}
		case ';':
			if depth == 0 {
				return i + 1
			}
		}
		i++
	}
	return i
}

func (r *renderer) css(s string) string {
	if !strings.ContainsAny(s, "@(") {
		return s
	}
	// Retain sender CSS inside the scriptless frame. CSS syntax that is
	// not an explicit url() is never converted to a network capability.
	var out strings.Builder
	start, property := 0, 0
	artwork := false
	for i := 0; i < len(s); {
		if property == i && strings.IndexByte(" \t\r\n\f", s[i]) >= 0 {
			i++
			property = i
			continue
		}
		if end := cssLiteral(s, i); end != i {
			if s[i] == '/' {
				if property == i {
					property = end
				}
				out.WriteString(s[start:i])
				out.WriteByte(' ')
				start = end
			}
			i = end
			continue
		}
		if s[i] == '@' && (len(s)-i >= 7 && strings.EqualFold(s[i:i+7], "@import") ||
			len(s)-i >= 10 && strings.EqualFold(s[i:i+10], "@font-face")) {
			out.WriteString(s[start:i])
			out.WriteByte(' ')
			i = cssRuleEnd(s, i+1)
			start = i
			property, artwork = i, false
			continue
		}
		switch s[i] {
		case ';', '{', '}':
			property, artwork = i+1, false
		case ':':
			if property >= 0 {
				name := strings.TrimSpace(s[property:i])
				// Templates often define a theme image in a CSS variable.
				artwork = artworkProperties[strings.ToLower(name)] || strings.HasPrefix(name, "--")
				property = -1
			}
		}
		if (s[i] != 'u' && s[i] != 'U') || len(s)-i < 4 || !strings.EqualFold(s[i:i+4], "url(") {
			i++
			continue
		}
		j := i + 4
		for j < len(s) && s[j] != ')' {
			if s[j] == '\'' || s[j] == '"' {
				j = cssLiteral(s, j)
			} else {
				j++
			}
		}
		if j == len(s) {
			out.WriteString(s[start:i])
			out.WriteString("none")
			return out.String()
		}
		raw := strings.TrimSpace(s[i+4 : j])
		if len(raw) >= 2 && (raw[0] == '"' || raw[0] == '\'') && raw[len(raw)-1] == raw[0] && cssLiteral(raw, 0) == len(raw) {
			raw = raw[1 : len(raw)-1]
		} else if strings.ContainsAny(raw, " \t\r\n\f\"'(") {
			raw = ""
		}
		end := j + 1
		if !strings.HasPrefix(raw, "#") {
			out.WriteString(s[start:i])
			pic := ""
			if artwork && !fontFile.MatchString(raw) {
				pic = r.image(raw)
			}
			if pic != "" {
				out.WriteString(`url("`)
				out.WriteString(pic)
				out.WriteString(`")`)
			} else {
				out.WriteString("none")
			}
			start = end
		}
		i = end
	}
	if start == 0 {
		return s
	}
	out.WriteString(s[start:])
	return out.String()
}
