package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

func TestNextPageSharesOnlySparePeekCapacity(t *testing.T) {
	for _, mode := range []string{"eligible", "filtered", "over budget", "expired", "changed", "large", "slow", "tried", "no next page"} {
		t.Run(mode, func(t *testing.T) {
			m := transcript(t, "MOVE", func(cmd string) string {
				if !strings.HasPrefix(cmd, "UID FETCH ") || !strings.Contains(cmd, "BODY.PEEK[]") {
					return ""
				}
				var out strings.Builder
				if strings.Contains(cmd, "35,") {
					const raw = "Content-Type: text/plain\r\n\r\nnext"
					fmt.Fprintf(&out, "* 35 FETCH (UID 35 FLAGS () RFC822.SIZE %d BODY[]<0> {%d}\r\n%s)\r\n", len(raw), len(raw), raw)
				}
				return out.String() + "# OK done\r\n"
			})
			if _, err := m.selectFolder("INBOX", true); err != nil {
				t.Fatal(err)
			}
			rows := make([]summary, 60)
			for i := range rows {
				rows[i] = summary{UID: uint32(65 - i), size: 64 << 10, Unread: true}
			}
			rows[30].size = int64(len("Content-Type: text/plain\r\n\r\nnext"))
			if mode == "large" {
				rows[30].size = warmLimit + 1
			}
			p := newPage(66, 65, 0, rows[:30])
			next := newPage(66, 65, 30, rows[30:])
			q := request{Op: "ahead", Folder: "INBOX", Validity: 42, Background: true}
			m.cache.page = p
			m.cache.keepPage(p)
			switch mode {
			case "filtered":
				q.Search = "query"
			case "over budget":
				m.cache.aheadCount = aheadBudget - 4*(64<<10)
			case "expired":
				next.until = time.Now().Add(-time.Minute)
			case "changed":
				next.next++
			case "slow":
				m.warmDelay = time.Second
			case "tried":
				m.cache.tried = map[uint32]bool{35: true}
			}
			if mode != "no next page" {
				m.cache.keepPage(next)
			}
			r := m.ahead(q)
			want := mode == "eligible"
			if r.Warning != "more" || slices.Contains(m.warming, imap.UID(35)) != want || len(m.warming) > 5 || m.cache.aheadCount > aheadBudget {
				t.Fatal("wrong warmup", m.warming, m.cache.aheadCount)
			}
			m.finish()
			if (m.cache.find(35) != nil) != want {
				t.Fatal("unexpected neighbor body")
			}
			if want {
				r = m.withPreviews(q, response{})
				if r.Previews[35] != "" || !m.cache.tried[35] || m.cache.aheadCount != 4*(64<<10)+rows[30].size {
					t.Fatal("cross-page preview or incorrect accounting")
				}
			}
		})
	}
}
