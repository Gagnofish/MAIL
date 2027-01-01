package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
)

func TestSearchPageReusesOnlyVerifiedRows(t *testing.T) {
	for _, mode := range []string{"matches", "none", "other", "new delivery", "missing flags", "missing uid", "replaced", "permuted", "duplicate", "expunged", "refused", "expired", "old generation"} {
		t.Run(mode, func(t *testing.T) {
			commands := make(chan string, 20)
			m := transcript(t, "MOVE", func(cmd string) string {
				commands <- cmd
				switch {
				case strings.HasPrefix(cmd, "FETCH 36:65 "):
					return inboxRows(36, 65)
				case strings.HasPrefix(cmd, "UID SEARCH "):
					if mode == "none" {
						return "* SEARCH\r\n"
					}
					if mode == "new delivery" {
						return "* SEARCH 63 65 66\r\n"
					}
					if mode == "other" {
						return "* SEARCH 25 63 65\r\n"
					}
					return "* SEARCH 63 65\r\n"
				case strings.HasPrefix(cmd, "UID FETCH 36:65 ") && !strings.Contains(cmd, "ENVELOPE"):
					if mode == "refused" {
						return "# NO unavailable\r\n"
					}
					var flags strings.Builder
					if mode == "expunged" {
						flags.WriteString("* 2 EXPUNGE\r\n")
					}
					for i := 36; i <= 65; i++ {
						seq, uid, attr := i, i, " FLAGS ()"
						if i == 65 {
							attr = " FLAGS (\\Seen \\Flagged \\Answered)"
						}
						if i == 40 {
							switch mode {
							case "missing flags":
								attr = ""
							case "missing uid":
								continue
							case "replaced":
								uid = 66
							case "duplicate":
								seq, uid = 39, 39
							case "permuted":
								seq = 41
							}
						}
						if mode == "permuted" && i == 41 {
							seq = 40
						}
						fmt.Fprintf(&flags, "* %d FETCH (UID %d%s)\r\n", seq, uid, attr)
					}
					return flags.String()
				case strings.HasPrefix(cmd, "UID FETCH ") && strings.Contains(cmd, "ENVELOPE"):
					rows := inboxRows(63, 63) + inboxRows(65, 65)
					if mode == "other" {
						rows += inboxRows(25, 25)
					}
					return strings.ReplaceAll(rows, "subject", "fresh")
				}
				return ""
			})
			r, err := m.query(request{Op: "list", Folder: "INBOX"})
			if err != nil || len(r.Messages) != 30 {
				t.Fatal("seed", err)
			}
			before := m.cache.page.until
			m.cache.remember(cachedLetter{uid: 65, raw: []byte("message")})
			search := request{Op: "list", Folder: "INBOX", Reset: true, Validity: 42, Search: "query"}
			if mode == "expired" {
				m.cache.pages[0].until = time.Now().Add(-time.Second)
			}
			if mode == "old generation" {
				search.Validity = 43
			}
			found, err := m.query(search)
			if err != nil || found.Error != "" || found.Cached {
				t.Fatal("search", err, found.Error)
			}
			if r.Messages[0].Starred || !r.Messages[0].Unread {
				t.Fatal("changed previous response")
			}
			ok := mode == "matches" || mode == "none" || mode == "other"
			if (len(m.cache.pages) == 1) != ok || m.cache.page.rows != nil {
				t.Fatal("stale page or search cached")
			}
			if mode == "none" {
				if found.Total != 0 || len(found.Messages) != 0 {
					t.Fatal("expected no matches")
				}
			} else if mode == "matches" {
				if found.Total != 2 || len(found.Messages) != 2 || found.Messages[0].UID != 65 || found.Messages[1].UID != 63 ||
					found.Messages[0].Subject != "subject 65" || !found.Messages[0].Starred || !found.Messages[0].Answered || found.Messages[0].Unread || !m.cache.find(65).seen {
					t.Fatal("flags or search metadata", found.Messages)
				}
				if len(commands) != 3 {
					t.Fatal("unexpected extra query", len(commands))
				}
			} else if len(found.Messages) < 2 || found.Messages[0].Subject != "fresh 65" {
				t.Fatal("unverified envelope returned", found.Messages)
			}
			if !ok {
				return
			}
			if mode == "matches" {
				again, err := m.query(search)
				if err != nil || len(commands) != 5 || len(again.Messages) != 2 {
					t.Fatal("search results cached", err)
				}
				m.cache.updateFlag(65, "star", false)
				if !found.Messages[0].Starred {
					t.Fatal("mutated published results")
				}
			}
			count := len(commands)
			q := request{Op: "list", Reset: true, Page: true, Folder: "INBOX", Validity: 42}
			back, err := m.query(q)
			if err != nil || !back.Cached || len(back.Messages) != 30 || back.Total != 65 || len(commands) != count || m.cache.page.until != before {
				t.Fatal("return or unexpected TTL extension", back.Cached, err)
			}
			if mode == "matches" && (back.Messages[0].Unread || back.Messages[0].Starred) {
				t.Fatal("lost flag edit")
			}
			if mode == "other" && (!back.Messages[0].Unread || back.Messages[0].Starred || back.Messages[0].Answered) {
				t.Fatal("older flag check superseded later FETCH")
			}
			m.invalidateMoved(imap.UIDSetNum(65))
			if _, hit := m.pageFor(q); hit {
				t.Fatal("retained moved message")
			}
		})
	}
}
