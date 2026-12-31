package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http/httptest"
	"net/textproto"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOutgoingMIME(t *testing.T) {
	d := outgoing{To: "王晓 <one@example.org>", Cc: "two@example.org", Bcc: "hidden@example.org", Subject: "你好", Body: "测试附件", ReplyID: "thread@example.org", Files: []file{{Name: "报告.txt", Data: []byte("附件")}}}
	msg, code := makeLetter(testAddress, &d, false)
	if code != "" || len(msg.rcpt) != 3 || !slices.Contains(msg.rcpt, d.Bcc) {
		t.Fatal(code, msg.rcpt)
	}
	if bytes.Contains(msg.raw, []byte(d.Bcc)) || bytes.Contains(msg.raw, []byte("Bcc:")) || !bytes.Contains(msg.raw, []byte("In-Reply-To: <thread@example.org>")) {
		t.Fatal("wrong message headers")
	}
	r := parseMail(msg.raw, false, request{})
	if r.Mail == nil || r.Body != d.Body || len(r.Mail.Files) != 1 || r.Mail.Files[0].Name != "报告.txt" || r.Mail.ID != msg.id {
		t.Fatalf("%+v", r)
	}
	file := parseMail(msg.raw, false, request{Op: "download", Part: r.Mail.Files[0].Part})
	if file.File == nil || string(file.File.Data) != "附件" {
		t.Fatal(file)
	}
	draft, code := makeLetter(testAddress, &d, true)
	if code != "" || !bytes.Contains(draft.raw, []byte(d.Bcc)) {
		t.Fatal("draft lost hidden recipient")
	}
	for _, bad := range []outgoing{{To: "one@example.org\r\nBcc: test@example.org"}, {To: d.To, Subject: "test\nBcc: x"}, {To: "bad"}, {}} {
		if _, code := makeLetter(testAddress, &bad, false); code == "" {
			t.Fatal("invalid headers accepted")
		}
	}
}

func TestSMTP(t *testing.T) {
	// Use a test-only certificate, no external server, mailbox or credential.
	fixture := httptest.NewTLSServer(nil)
	defer fixture.Close()
	roots := x509.NewCertPool()
	roots.AddCert(fixture.Certificate())
	for _, tc := range []struct{ mode, code string }{{"noTLS", "tls"}, {"wrongHost", "tls"}, {"ok", ""}, {"smallSize", "serverSize"}, {"lostAck", "uncertain"}} {
		t.Run(tc.mode, func(t *testing.T) {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			done := make(chan struct{})
			go func() {
				defer close(done)
				server, err := listener.Accept()
				if err != nil {
					t.Error(err)
					return
				}
				defer server.Close()
				server.SetDeadline(time.Now().Add(5 * time.Second))
				r := bufio.NewReader(server)
				receive := func(want string) bool {
					got, err := r.ReadString('\n')
					if err != nil || !strings.HasPrefix(got, want) {
						t.Errorf("expected %s", want)
						return false
					}
					return true
				}
				fmt.Fprint(server, "220 mock\r\n")
				if !receive("EHLO ") {
					return
				}
				if tc.mode == "noTLS" {
					fmt.Fprint(server, "250 AUTH PLAIN\r\n")
					if s, _ := r.ReadString('\n'); s != "" {
						t.Error("credentials sent before TLS")
					}
					return
				}
				fmt.Fprint(server, "250-mock\r\n250 STARTTLS\r\n")
				if !receive("STARTTLS") {
					return
				}
				fmt.Fprint(server, "220 ready\r\n")
				conn := tls.Server(server, &tls.Config{Certificates: fixture.TLS.Certificates, MinVersion: tls.VersionTLS12})
				err = conn.Handshake()
				if tc.mode == "wrongHost" {
					if err == nil {
						t.Error("wrong hostname accepted")
					}
					return
				}
				if err != nil {
					t.Error(err)
					return
				}
				r = bufio.NewReader(conn)
				if !receive("EHLO ") {
					return
				}
				if tc.mode == "smallSize" {
					fmt.Fprint(conn, "250-local\r\n250-SIZE 110\r\n250 AUTH PLAIN\r\n")
					if s, _ := r.ReadString('\n'); s != "" {
						t.Error("sent despite small SIZE")
					}
					return
				}
				fmt.Fprint(conn, "250-local\r\n250 AUTH PLAIN\r\n")
				if !receive("AUTH PLAIN ") {
					return
				}
				fmt.Fprint(conn, "235 ok\r\n")
				for _, cmd := range []string{"MAIL FROM:<" + testAddress + ">", "RCPT TO:<one@example.org>", "RCPT TO:<hidden@example.org>"} {
					if !receive(cmd) {
						return
					}
					fmt.Fprint(conn, "250 ok\r\n")
				}
				if !receive("DATA") {
					return
				}
				fmt.Fprint(conn, "354 data\r\n")
				msg, err := textproto.NewReader(r).ReadDotBytes()
				if err != nil || bytes.Contains(msg, []byte("hidden@example.org")) || !bytes.Contains(msg, []byte("hello")) {
					t.Error("unexpected SMTP DATA")
				}
				if tc.mode == "lostAck" {
					return
				}
				fmt.Fprint(conn, "250 accepted\r\n")
				if receive("QUIT") {
					fmt.Fprint(conn, "221 bye\r\n")
				}
			}()
			c, err := net.DialTimeout("tcp4", listener.Addr().String(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(6 * time.Second))
			msg, code := makeLetter(testAddress, &outgoing{To: "one@example.org", Bcc: "hidden@example.org", Body: "hello"}, false)
			if code != "" {
				t.Fatal(code)
			}
			config := &tls.Config{ServerName: "127.0.0.1", RootCAs: roots, MinVersion: tls.VersionTLS12}
			if tc.mode == "wrongHost" {
				config.ServerName = "invalid.test"
			}
			result := smtpTransaction(c, config, credential{testAddress, dummy, 1}, msg)
			<-done
			if result != tc.code {
				t.Fatalf("got %q, want %q", result, tc.code)
			}
		})
	}
}
