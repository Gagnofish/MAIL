package main

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFirstSelectivePeek(t *testing.T) {
	for _, mode := range []string{"display", "denied", "oversized", "missing tree", "wrong uid", "partial reply"} {
		t.Run(mode, func(t *testing.T) {
			const size = 8 << 20
			var fetches, seen atomic.Int32
			var listed bool
			m := transcriptList(t, "MOVE", func(string) string {
				listed = true
				return "* LIST () \"/\" INBOX\r\n"
			}, func(cmd string) string {
				switch {
				case strings.HasPrefix(cmd, "FETCH 56:65 "):
					// Both neighbors are ordinary prefetch candidates. They
					// must not get in front of the first selective read.
					return inboxRows(56, 62) + strings.ReplaceAll(inboxRows(63, 64), "300000", "57420") +
						strings.Replace(inboxRows(65, 65), "300000", fmt.Sprint(size+600), 1)
				case strings.HasPrefix(cmd, "FETCH 36:55 "):
					return inboxRows(36, 55)
				case strings.HasPrefix(cmd, "UID FETCH 36:64 ") && strings.Contains(cmd, "BODYSTRUCTURE"):
					return "# OK done\r\n"
				case strings.HasPrefix(cmd, "UID FETCH 65 ") && strings.Contains(cmd, "BODYSTRUCTURE"):
					if mode == "missing tree" {
						return "# NO unavailable\r\n"
					}
					display := len(selectiveText)
					if mode == "oversized" {
						display = hintLimit
					}
					uid := 65
					if mode == "wrong uid" {
						uid = 63
					}
					return fmt.Sprintf("* %d FETCH (UID %d BODYSTRUCTURE ((\"TEXT\" \"HTML\" NIL NIL NIL \"7BIT\" %d 1 NIL NIL NIL NIL)(\"APPLICATION\" \"PDF\" NIL NIL NIL \"BINARY\" %d NIL (\"ATTACHMENT\" NIL) NIL NIL) \"MIXED\" NIL NIL NIL NIL))\r\n", uid, uid, display, size)
				case strings.HasPrefix(cmd, "UID FETCH 65 ") && strings.Contains(cmd, "BODY.PEEK[HEADER]"):
					if listed || strings.Contains(cmd, "BODY.PEEK[]") || strings.Contains(cmd, "BODY.PEEK[2]") {
						t.Error("startup PEEK delayed or requested a whole file", cmd)
					}
					fetches.Add(1)
					if mode == "denied" {
						return "# NO unavailable\r\n"
					}
					if mode == "partial reply" {
						return "* 65 FETCH (UID 65 FLAGS () BODY[HEADER]<0> {2}\r\n\r\n)\r\n"
					}
					return limitedReply(cmd)
				case cmd == "UID STORE 65 +FLAGS.SILENT (\\Seen)":
					seen.Add(1)
					return "# OK done\r\n"
				}
				return ""
			})
			a := &app{vault: &testVault{c: credential{testAddress, dummy, 1}}, account: testAddress, version: 1, box: m}
			t.Cleanup(a.stopPictures)
			q := request{Op: "list", Quick: true, Folder: "INBOX", Email: testAddress}
			r := a.handle(t.Context(), q)
			if r.Error != "" || len(r.Messages) < 10 || !r.Messages[0].Unread || !r.Partial {
				t.Fatal("first screen", r.Error)
			}
			m.finish()
			wanted := mode == "display" || mode == "denied" || mode == "partial reply"
			if (fetches.Load() == 1) != wanted || fetches.Load() > 1 || (m.cache.find(65) != nil) != (mode == "display") || m.cache.tried[65] != wanted || seen.Load() != 0 || a.images != nil {
				t.Fatal("unexpected message, request count, read receipt or image access", fetches.Load(), seen.Load())
			}
			if !wanted {
				return
			}
			if m.cache.aheadCount != headerLimit+2*mimeLimit+int64(len(selectiveText)) || m.warmSections(m, 65) {
				t.Fatal("missing charge or duplicate request")
			}
			if mode != "display" {
				return
			}
			q = request{Op: "read", Folder: "INBOX", Validity: 42, Email: testAddress, UID: 65, Pick: 1}
			opened := a.handle(t.Context(), q)
			if opened.Error != "" || opened.Body != "quick note" || opened.View == nil || len(opened.View.Remote) != 1 || opened.Mail == nil || len(opened.Mail.Files) != 1 || opened.Mail.Files[0].Size != size || opened.Receipt == 0 {
				t.Fatal("missing body, image or deferred attachment", opened.Error)
			}
			m.finish()
			if fetches.Load() != 1 || seen.Load() != 1 {
				t.Fatal("one PEEK and one explicit receipt required")
			}
		})
	}
}
