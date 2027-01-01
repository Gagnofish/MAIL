package main

import "strings"

// RFC 3676 sections 4.1-4.5. Decode only MIME text/plain; format=flowed.
// Quoting is tested before unstuffing, otherwise a literal " >" becomes a
// quote. Preserve line boundaries around signatures and quote-depth changes.
func flowedText(s string, delSp bool) string {
	var out strings.Builder
	out.Grow(len(s))
	depth := -1
	soft := false
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimSuffix(line, "\r")
		n := 0
		for n < len(line) && line[n] == '>' {
			n++
		}
		text := strings.TrimPrefix(line[n:], " ")
		sig := text == "-- "
		if !soft || n != depth || sig {
			if depth >= 0 {
				out.WriteByte('\n')
			}
			if n > 0 {
				out.WriteString(line[:n])
				if text != "" {
					out.WriteByte(' ')
				}
			}
		}
		depth = n
		soft = !sig && strings.HasSuffix(text, " ")
		if soft && delSp {
			text = text[:len(text)-1]
		}
		out.WriteString(text)
	}
	return out.String()
}
