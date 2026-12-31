package mailer

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"strings"
	"testing"
	"time"
)

func TestBuildHeadersAndBodies(t *testing.T) {
	s := &SMTP{From: "Shop <shop@example.com>"}
	raw, from, to, err := s.build(Message{To: "Ann <ann@example.org>", ReplyTo: "help@example.com",
		Subject: "Order #1001 – thanks\r\nBcc: evil@example.net", Text: "Total: 5 €\nline", HTML: "<p>Total: 5 €</p>"},
		time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), "abc")
	if err != nil {
		t.Fatal(err)
	}
	if from != "shop@example.com" || to != "ann@example.org" {
		t.Fatalf("envelope %q -> %q", from, to)
	}
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Header.Get("Bcc") != "" {
		t.Fatal("header injection through the subject")
	}
	subj, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if !strings.Contains(subj, "Order #1001 – thanks") {
		t.Fatalf("subject %q", subj)
	}
	if msg.Header.Get("Message-ID") != "<abc@example.com>" || msg.Header.Get("Reply-To") == "" {
		t.Fatalf("headers: %v", msg.Header)
	}
	mt, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if mt != "multipart/alternative" {
		t.Fatalf("content type %s", mt)
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	var got []string
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(quotedprintable.NewReader(p))
		got = append(got, string(b))
	}
	if len(got) != 2 || !strings.Contains(got[0], "Total: 5 €") || !strings.Contains(got[1], "<p>") {
		t.Fatalf("parts: %q", got)
	}
}

func TestBadAddressesArePermanent(t *testing.T) {
	s := &SMTP{From: "shop@example.com"}
	for _, to := range []string{"", "not an address", "a@b.com\r\nBcc: x@y.com"} {
		_, _, _, err := s.build(Message{To: to, Subject: "x", Text: "y"}, time.Now(), "id")
		if err == nil || !IsPermanent(err) {
			t.Errorf("%q: err = %v", to, err)
		}
	}
}

// fakeServer speaks just enough SMTP for one message, no encryption.
func fakeServer(t *testing.T, rcptReply string) (addr string, got chan string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	got = make(chan string, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		say := func(s string) { fmt.Fprintf(c, "%s\r\n", s) }
		say("220 fake ESMTP")
		var data strings.Builder
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			cmd := strings.ToUpper(strings.TrimSpace(line))
			switch {
			case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
				say("250 fake")
			case strings.HasPrefix(cmd, "MAIL"):
				say("250 ok")
			case strings.HasPrefix(cmd, "RCPT"):
				say(rcptReply)
			case cmd == "DATA":
				say("354 go")
				for {
					l, _ := r.ReadString('\n')
					if l == ".\r\n" {
						break
					}
					data.WriteString(l)
				}
				say("250 queued")
			case cmd == "QUIT":
				say("221 bye")
				got <- data.String()
				return
			}
		}
	}()
	return l.Addr().String(), got
}

func TestSendOverSMTP(t *testing.T) {
	addr, got := fakeServer(t, "250 ok")
	host, port, _ := net.SplitHostPort(addr)
	p := 0
	fmt.Sscan(port, &p)
	s := &SMTP{Host: host, Port: p, From: "shop@example.com", Security: None, Timeout: 5 * time.Second}
	if err := s.Send(context.Background(), Message{To: "ann@example.org", Subject: "Hi", Text: "body"}); err != nil {
		t.Fatal(err)
	}
	select {
	case d := <-got:
		if !strings.Contains(d, "Subject: Hi") || !strings.Contains(d, "body") {
			t.Fatalf("server saw %q", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server saw nothing")
	}
}

func TestRefusedRecipientIsPermanent(t *testing.T) {
	addr, _ := fakeServer(t, "550 no such user")
	host, port, _ := net.SplitHostPort(addr)
	p := 0
	fmt.Sscan(port, &p)
	s := &SMTP{Host: host, Port: p, From: "shop@example.com", Security: None, Timeout: 5 * time.Second}
	err := s.Send(context.Background(), Message{To: "gone@example.org", Subject: "Hi", Text: "x"})
	if err == nil || !IsPermanent(err) {
		t.Fatalf("err = %v, want permanent", err)
	}
}

func TestPasswordNeverSentInTheClear(t *testing.T) {
	s := &SMTP{Host: "mail.example.com", Port: 25, User: "u", Password: "p", From: "a@b.com", Security: None}
	err := s.Send(context.Background(), Message{To: "x@y.com", Subject: "s", Text: "t"})
	if err == nil || !IsPermanent(err) {
		t.Fatalf("err = %v, want a permanent refusal", err)
	}
}

func TestFromEnv(t *testing.T) {
	t.Setenv("SHEAF_SMTP_HOST", "")
	if s, err := FromEnv(); s != nil || err != nil {
		t.Fatalf("unset: %v %v", s, err)
	}
	t.Setenv("SHEAF_SMTP_HOST", "smtp.example.com")
	if _, err := FromEnv(); err == nil {
		t.Fatal("missing From accepted")
	}
	t.Setenv("SHEAF_SMTP_FROM", "Shop <shop@example.com>")
	t.Setenv("SHEAF_SMTP_SECURITY", "tls")
	s, err := FromEnv()
	if err != nil || s.Port != 465 || s.Security != TLS {
		t.Fatalf("%+v %v", s, err)
	}
	t.Setenv("SHEAF_SMTP_SECURITY", "weird")
	if _, err := FromEnv(); err == nil {
		t.Fatal("bad security accepted")
	}
}
