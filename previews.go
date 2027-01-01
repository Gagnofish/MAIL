package main

import (
	"strings"
	"time"
	"unicode"

	"github.com/emersion/go-imap/v2"
)

func replyFlags(flags []imap.Flag) (answered, forwarded bool) {
	for _, flag := range flags {
		answered = answered || strings.EqualFold(string(flag), string(imap.FlagAnswered))
		forwarded = forwarded || strings.EqualFold(string(flag), string(imap.FlagForwarded))
	}
	return
}

// Only piggyback on an existing per-page hint. Never wait for MIME parsing,
// fetch a preview from IMAP, allocate a new image ticket or change a flag.
func (m *mailbox) withPreviews(q request, r response) response {
	c := &m.cache
	if !q.Background || r.Error != "" || q.filtered() || q.Validity == 0 || c.validity != q.Validity ||
		c.folder != q.Folder || !m.cacheableFolder(q.Folder) || c.page.offset != q.Offset {
		return r
	}
	if selected := m.c.Mailbox(); selected == nil || selected.Name != q.Folder || selected.NumMessages != c.page.total {
		return r
	}
	now := time.Now()
	if !now.Before(c.page.until) || (q.Op != "hint" && q.Op != "ahead") {
		return r
	}
	if _, here := c.page.rows[q.UID]; q.Op == "hint" && !here {
		return r
	}
	for _, b := range c.entries {
		if _, visible := c.page.rows[b.uid]; !visible || b.ready == nil || !now.Before(b.until) {
			continue
		}
		prepared := b.ready.data.Load()
		if prepared == nil || prepared.Error != "" {
			continue
		}
		if text := shortPreview(prepared.Body); text != "" {
			if r.Previews == nil {
				r.Previews = make(map[uint32]string)
			}
			r.Previews[b.uid] = text
		}
	}
	return r
}

func shortPreview(s string) string {
	var out strings.Builder
	space := false
	n := 0
	for i, r := range s {
		if i >= 1024 || n >= 96 {
			break
		}
		if unicode.IsSpace(r) {
			space = out.Len() > 0
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if space {
			if n >= 95 {
				break
			}
			n++
			out.WriteByte(' ')
			space = false
		}
		out.WriteRune(r)
		n++
	}
	return out.String()
}
