//go:build measure

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCompare(t *testing.T) {
	const delay = 120 * time.Millisecond
	const rate = 4 << 20
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := net.Dial("tcp4", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	srv, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	srv.SetDeadline(time.Now().Add(15 * time.Second))
	done := make(chan struct{})
	plain := "<html><body><p>测试邮件</p>" + strings.Repeat("<p>新闻稿</p>", 3900) + "</body></html>"
	hdr := "Content-Type: text/html; charset=utf-8\r\n\r\n"
	raw := hdr + plain
	top := "From: Test <test@example.org>\r\nContent-Type: multipart/mixed; boundary=sample\r\n\r\n"
	att := "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=report.pdf\r\nContent-Transfer-Encoding: base64\r\n\r\n"
	payload := strings.Repeat("AAAB", 1048576)
	long := top + "--sample\r\n" + raw + "\r\n--sample\r\n" + att + payload + "\r\n--sample--\r\n"
	structure := fmt.Sprintf(`(("TEXT" "HTML" ("CHARSET" "UTF-8") NIL NIL "7BIT" %d 1 NIL NIL NIL NIL)("APPLICATION" "PDF" NIL NIL NIL "BASE64" %d NIL ("ATTACHMENT" ("FILENAME" "report.pdf")) NIL NIL) "MIXED" NIL NIL NIL NIL)`, len(plain), len(payload))
	type reply struct {
		when time.Time
		s    string
	}
	replies := make(chan reply, 64)
	go func() {
		defer close(done)
		defer srv.Close()
		fmt.Fprint(srv, "* OK [CAPABILITY IMAP4rev1] ready\r\n")
		for r := range replies {
			time.Sleep(time.Until(r.when))
			time.Sleep(time.Duration(len(r.s)) * time.Second / rate)
			if _, err := io.WriteString(srv, r.s); err != nil {
				return
			}
		}
	}()
	go func() {
		defer close(replies)
		r := bufio.NewReader(srv)
		seen := map[int]bool{}
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			deadline := time.Now().Add(delay)
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			var out strings.Builder
			switch {
			case strings.HasPrefix(cmd, "LOGIN "):
				replies <- reply{deadline, tag + " OK [CAPABILITY IMAP4rev1] login\r\n"}
				continue
			case strings.HasPrefix(cmd, "LIST "):
				fmt.Fprint(&out, "* LIST () \"/\" \"INBOX\"\r\n")
			case strings.HasPrefix(cmd, "SELECT "), strings.HasPrefix(cmd, "EXAMINE "):
				fmt.Fprint(&out, "* 9 EXISTS\r\n* FLAGS (\\Seen \\Flagged)\r\n* OK [UIDVALIDITY 123] valid\r\n* OK [UIDNEXT 10] next\r\n")
			case strings.HasPrefix(cmd, "FETCH 1:9 "):
				for i := 1; i <= 9; i++ {
					size := len(raw)
					if i == 1 {
						size = len(long)
					}
					tree := ""
					if strings.Contains(cmd, "BODYSTRUCTURE") {
						tree = fmt.Sprintf(` BODYSTRUCTURE ("TEXT" "HTML" NIL NIL NIL "7BIT" %d 1 NIL NIL NIL NIL)`, len(plain))
						if i == 1 {
							tree = " BODYSTRUCTURE " + structure
						}
					}
					fmt.Fprintf(&out, "* %d FETCH (UID %d RFC822.SIZE %d FLAGS () ENVELOPE (NIL \"hello\" NIL NIL NIL NIL NIL NIL NIL NIL)%s)\r\n", i, i, size, tree)
				}
			case strings.HasPrefix(cmd, "UID FETCH 1 ") && strings.Contains(cmd, "BODYSTRUCTURE"):
				fmt.Fprintf(&out, "* 1 FETCH (UID 1 BODYSTRUCTURE %s)\r\n", structure)
			case strings.HasPrefix(cmd, "UID FETCH 1 ") && strings.Contains(cmd, "[1.MIME]"):
				if strings.Contains(cmd, "BODY.PEEK[2]") {
					t.Error("attachment should wait")
				}
				fmt.Fprint(&out, "* 1 FETCH (UID 1 FLAGS ()")
				for k, v := range map[string]string{"HEADER": top, "1.MIME": hdr, "1": plain, "2.MIME": att} {
					fmt.Fprintf(&out, " BODY[%s]<0> {%d}\r\n%s", k, len(v), v)
				}
				fmt.Fprint(&out, ")\r\n")
			case strings.HasPrefix(cmd, "UID FETCH "):
				ids := strings.Fields(cmd)[2]
				first, _, _ := strings.Cut(ids, ":")
				start, _ := strconv.Atoi(first)
				end := start
				if strings.Contains(ids, ":") {
					end, _ = strconv.Atoi(strings.Split(ids, ":")[1])
				}
				for i := start; i <= end; i++ {
					flag := ""
					if seen[i] {
						flag = "\\Seen"
					}
					data := raw
					if i == 1 {
						data = long
					}
					fmt.Fprintf(&out, "* %d FETCH (UID %d FLAGS (%s) RFC822.SIZE %d BODY[]<0> {%d}\r\n%s)\r\n", i, i, flag, len(data), len(data), data)
				}
			case strings.HasPrefix(cmd, "UID STORE "):
				i, _ := strconv.Atoi(strings.Fields(cmd)[2])
				seen[i] = true
			default:
				t.Errorf("unexpected %s", cmd)
				return
			}
			fmt.Fprintf(&out, "%s OK done\r\n", tag)
			replies <- reply{deadline, out.String()}
		}
	}()
	defer func() { client.Close(); <-done }()
	m, err := login(client, "local", dummy)
	if err != nil {
		t.Fatal(err)
	}
	c := credential{testAddress, dummy, 1}
	a := app{vault: &testVault{c: c}, box: m, account: c.email, version: 1}
	defer a.disconnect()
	call := func(q request) (float64, response) {
		q.Email = c.email
		q.Validity = 123
		data, _ := json.Marshal(q)
		start := time.Now()
		out := a.dispatch(context.Background(), data)
		elapsed := time.Since(start)
		var r response
		if e := json.Unmarshal(out, &r); e != nil || r.Error != "" {
			t.Fatal(e, r.Error)
		}
		return float64(elapsed) / float64(time.Millisecond), r
	}
	ms, _ := call(request{Op: "list"})
	t.Logf("METRIC list %.2f", ms)
	time.Sleep(450 * time.Millisecond)
	open := func(label string, id uint32) {
		ms, r := call(request{Op: "read", UID: id})
		if r.View == nil || !strings.Contains(r.Body, "测试邮件") || id == 1 && (len(r.Mail.Files) != 1 || r.Mail.Files[0].Name != "report.pdf") {
			t.Fatalf("%s content missing", label)
		}
		t.Logf("METRIC %s %.2f", label, ms)
	}
	open("ready", 9)
	open("rapid", 8)
	time.Sleep(180 * time.Millisecond)
	open("again", 9)
	if os.Getenv("MAIL13_BASELINE") == "" {
		call(request{Op: "hint", UID: 2})
	}
	time.Sleep(320 * time.Millisecond)
	open("hover", 2)
	time.Sleep(180 * time.Millisecond)
	open("cold", 3)
	time.Sleep(180 * time.Millisecond)
	open("large", 1)
	time.Sleep(180 * time.Millisecond)
}
