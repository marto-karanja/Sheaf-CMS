// Package mailer sends plain transactional email over SMTP. It builds a
// text + HTML message and refuses anything that could inject headers.
package mailer

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Message is one email.
type Message struct {
	From    string // "Name <addr>" or "addr"
	To      string
	ReplyTo string
	Subject string
	Text    string
	HTML    string // optional
}

// Sender delivers messages. Errors say whether to try again.
type Sender interface {
	Send(ctx context.Context, m Message) error
}

// PermanentError means retrying cannot help (a bad address, a refused
// recipient). Anything else is treated as temporary.
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

// IsPermanent reports whether an error should not be retried.
func IsPermanent(err error) bool {
	var p *PermanentError
	return errors.As(err, &p)
}

// Security is how the connection is protected.
type Security string

const (
	StartTLS Security = "starttls" // plain connect, then upgrade (port 587)
	TLS      Security = "tls"      // encrypted from the start (port 465)
	None     Security = "none"     // no encryption: only for a relay on this machine
)

// SMTP sends through an SMTP server.
type SMTP struct {
	Host     string
	Port     int
	User     string
	Password string
	From     string // default From when a message has none
	Security Security
	Timeout  time.Duration
	// Domain names this server in the Message-ID.
	Domain string
}

// FromEnv reads SHEAF_SMTP_HOST, _PORT, _USER, _PASS, _FROM and _SECURITY.
// It returns nil when no host is set: the shop then queues mail but sends none.
func FromEnv() (*SMTP, error) {
	host := strings.TrimSpace(os.Getenv("SHEAF_SMTP_HOST"))
	if host == "" {
		return nil, nil
	}
	s := &SMTP{Host: host, User: os.Getenv("SHEAF_SMTP_USER"), Password: os.Getenv("SHEAF_SMTP_PASS"),
		From: strings.TrimSpace(os.Getenv("SHEAF_SMTP_FROM")), Security: Security(strings.ToLower(os.Getenv("SHEAF_SMTP_SECURITY")))}
	if s.Security == "" {
		s.Security = StartTLS
	}
	switch s.Security {
	case StartTLS, TLS, None:
	default:
		return nil, fmt.Errorf("SHEAF_SMTP_SECURITY must be starttls, tls or none, not %q", s.Security)
	}
	s.Port = 587
	if s.Security == TLS {
		s.Port = 465
	}
	if p := os.Getenv("SHEAF_SMTP_PORT"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("SHEAF_SMTP_PORT %q is not a port", p)
		}
		s.Port = n
	}
	if s.From == "" {
		return nil, errors.New("SHEAF_SMTP_FROM is required when SHEAF_SMTP_HOST is set")
	}
	if _, err := mail.ParseAddress(s.From); err != nil {
		return nil, fmt.Errorf("SHEAF_SMTP_FROM: %w", err)
	}
	return s, nil
}

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == 0 {
			return ' '
		}
		return r
	}, s)
}

func address(s string) (*mail.Address, error) {
	if strings.ContainsAny(s, "\r\n\x00") {
		return nil, &PermanentError{fmt.Errorf("mailer: bad address %q", s)}
	}
	a, err := mail.ParseAddress(strings.TrimSpace(s))
	if err != nil {
		return nil, &PermanentError{fmt.Errorf("mailer: bad address %q", s)}
	}
	return a, nil
}

// Build renders the message as bytes ready for DATA, plus the envelope sender
// and recipient. now and id are injectable for tests.
func (s *SMTP) build(m Message, now time.Time, id string) (raw []byte, from, to string, err error) {
	if m.From == "" {
		m.From = s.From
	}
	fa, err := address(m.From)
	if err != nil {
		return nil, "", "", err
	}
	ta, err := address(m.To)
	if err != nil {
		return nil, "", "", err
	}
	var h bytes.Buffer
	put := func(k, v string) { fmt.Fprintf(&h, "%s: %s\r\n", k, v) }
	put("From", fa.String())
	put("To", ta.String())
	if m.ReplyTo != "" {
		ra, err := address(m.ReplyTo)
		if err != nil {
			return nil, "", "", err
		}
		put("Reply-To", ra.String())
	}
	put("Subject", mime.QEncoding.Encode("utf-8", clean(m.Subject)))
	put("Date", now.Format(time.RFC1123Z))
	domain := s.Domain
	if i := strings.LastIndex(fa.Address, "@"); domain == "" && i >= 0 {
		domain = fa.Address[i+1:]
	}
	put("Message-ID", "<"+id+"@"+domain+">")
	put("MIME-Version", "1.0")
	put("Auto-Submitted", "auto-generated")

	qp := func(w interface{ Write([]byte) (int, error) }, body string) {
		q := quotedprintable.NewWriter(w)
		_, _ = q.Write([]byte(body))
		_ = q.Close()
	}
	var body bytes.Buffer
	if m.HTML == "" {
		put("Content-Type", `text/plain; charset="utf-8"`)
		put("Content-Transfer-Encoding", "quoted-printable")
		qp(&body, m.Text)
	} else {
		mw := multipart.NewWriter(&body)
		put("Content-Type", `multipart/alternative; boundary="`+mw.Boundary()+`"`)
		for _, part := range []struct{ typ, text string }{{"text/plain", m.Text}, {"text/html", m.HTML}} {
			pw, _ := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {part.typ + `; charset="utf-8"`}, "Content-Transfer-Encoding": {"quoted-printable"}})
			qp(pw, part.text)
		}
		_ = mw.Close()
	}
	h.WriteString("\r\n")
	h.Write(body.Bytes())
	return h.Bytes(), fa.Address, ta.Address, nil
}

// Send delivers one message.
func (s *SMTP) Send(ctx context.Context, m Message) error {
	var rnd [12]byte
	_, _ = rand.Read(rnd[:])
	raw, from, to, err := s.build(m, time.Now(), hex.EncodeToString(rnd[:]))
	if err != nil {
		return err
	}
	if s.User != "" && s.Security == None && s.Host != "localhost" && s.Host != "127.0.0.1" && s.Host != "::1" {
		return &PermanentError{errors.New("mailer: refusing to send a password without encryption")}
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	d := net.Dialer{Timeout: timeout}
	addr := net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(2 * timeout)
	_ = conn.SetDeadline(deadline)
	if s.Security == TLS {
		conn = tls.Client(conn, &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12})
	}
	c, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if s.Security == StartTLS {
		if err := c.StartTLS(&tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
	}
	if s.User != "" {
		if err := c.Auth(smtp.PlainAuth("", s.User, s.Password, s.Host)); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		var te *textproto.Error
		if errors.As(err, &te) && te.Code >= 500 {
			return &PermanentError{err}
		}
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(raw); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// Memory collects messages for tests and for a dry run.
type Memory struct {
	mu   sync.Mutex
	sent []Message
	Fail error // returned instead of sending, when set; set it before use
}

// Sent returns a copy of what was sent.
func (m *Memory) Sent() []Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Message(nil), m.sent...)
}

// Send records the message.
func (m *Memory) Send(_ context.Context, msg Message) error {
	if m.Fail != nil {
		return m.Fail
	}
	if _, err := address(msg.To); err != nil {
		return err
	}
	m.mu.Lock()
	m.sent = append(m.sent, msg)
	m.mu.Unlock()
	return nil
}
