// Package mail sends Agora's own email (issue 0029, the evening digest)
// through the SMTP server the built-in sign-in already uses
// (PORTIKO_SMTP_*). Sender is the small interface the digest needs; Fake
// records messages for tests.
package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Message is one email with an HTML and a plain-text version.
type Message struct {
	To      string
	Subject string
	HTML    string
	Text    string
	// Header holds extra headers, such as List-Unsubscribe. Names and values
	// must not contain line breaks.
	Header map[string]string
}

// Sender sends email: sendEmail(to, subject, html, text), plus headers.
type Sender interface {
	SendEmail(ctx context.Context, m Message) error
}

// ErrBadMessage: an address or header can't be put in an email safely.
var ErrBadMessage = errors.New("mail: bad message")

// ValidAddress reports whether s is one bare email address (no display
// name, no line breaks), as Agora stores them.
func ValidAddress(s string) bool {
	if s == "" || len(s) > 254 || strings.ContainsAny(s, "\r\n<>\",;") {
		return false
	}
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && strings.Contains(s, "@")
}

// SMTP sends through an SMTP server, with STARTTLS when the server offers
// it (and PLAIN auth only then, or to localhost).
type SMTP struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string // "Agora <agora@example.com>" or a bare address
	// SkipDomains are reserved test domains (PORTIKO_TEST_MAIL_DOMAINS):
	// mail to them is logged, never sent.
	SkipDomains []string
	Log         *slog.Logger
	// Timeout bounds one send; 0 is 30 s.
	Timeout time.Duration
	// TLSConfig, when set, is used for STARTTLS (tests).
	TLSConfig *tls.Config
}

// SendEmail sends m.
func (s *SMTP) SendEmail(ctx context.Context, m Message) error {
	if !ValidAddress(m.To) {
		return fmt.Errorf("%w: recipient", ErrBadMessage)
	}
	if s.skip(m.To) {
		s.log().Warn("mail: test mail domain; not sending", "to", redact(m.To), "subject", m.Subject)
		return nil
	}
	raw, err := Build(m, s.From, time.Now())
	if err != nil {
		return err
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	addr := net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("mail: dial %s: %w", addr, err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	c, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("mail: %w", err)
	}
	defer c.Close()
	if ok, _ := c.Extension("STARTTLS"); ok {
		cfg := s.TLSConfig
		if cfg == nil {
			cfg = &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}
		}
		if err := c.StartTLS(cfg); err != nil {
			return fmt.Errorf("mail: starttls: %w", err)
		}
	}
	if s.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", s.Username, s.Password, s.Host)); err != nil {
			return fmt.Errorf("mail: auth: %w", err)
		}
	}
	if err := c.Mail(envelope(s.From)); err != nil {
		return fmt.Errorf("mail: MAIL FROM: %w", err)
	}
	if err := c.Rcpt(m.To); err != nil {
		return fmt.Errorf("mail: RCPT TO %s: %w", redact(m.To), err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("mail: DATA: %w", err)
	}
	if _, err := w.Write(raw); err != nil {
		return fmt.Errorf("mail: DATA: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("mail: sending to %s: %w", redact(m.To), err)
	}
	_ = c.Quit()
	return nil
}

func (s *SMTP) skip(to string) bool {
	at := strings.LastIndex(to, "@")
	if at < 0 {
		return false
	}
	d := strings.ToLower(to[at+1:])
	for _, x := range s.SkipDomains {
		if d == x {
			return true
		}
	}
	return false
}

func (s *SMTP) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Build writes m as a multipart/alternative message (text first, then
// HTML, both quoted-printable UTF-8).
func Build(m Message, from string, now time.Time) ([]byte, error) {
	if !ValidAddress(m.To) || strings.ContainsAny(from, "\r\n") || from == "" {
		return nil, fmt.Errorf("%w: address", ErrBadMessage)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for _, part := range []struct{ typ, content string }{{"text/plain", m.Text}, {"text/html", m.HTML}} {
		pw, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {part.typ + "; charset=utf-8"},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return nil, err
		}
		qp := quotedprintable.NewWriter(pw)
		if _, err := qp.Write([]byte(crlf(part.content))); err != nil {
			return nil, err
		}
		if err := qp.Close(); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}

	var b bytes.Buffer
	head := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	head("From", from)
	head("To", m.To)
	head("Subject", mime.QEncoding.Encode("utf-8", oneLine(m.Subject)))
	head("Date", now.Format(time.RFC1123Z))
	head("Message-ID", "<"+messageID()+"@"+domainOf(envelope(from))+">")
	head("MIME-Version", "1.0")
	keys := make([]string, 0, len(m.Header))
	for k := range m.Header {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := m.Header[k]
		if k == "" || strings.ContainsAny(k, "\r\n: ") || strings.ContainsAny(v, "\r\n") {
			return nil, fmt.Errorf("%w: header %q", ErrBadMessage, k)
		}
		head(textproto.CanonicalMIMEHeaderKey(k), v)
	}
	head("Content-Type", "multipart/alternative; boundary="+mw.Boundary())
	b.WriteString("\r\n")
	b.Write(body.Bytes())
	return b.Bytes(), nil
}

// oneLine drops line breaks and other control characters from a header
// value (subjects can carry room names).
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

func crlf(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\n", "\r\n")
}

func messageID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// envelope is the bare address for MAIL FROM: a display name belongs only
// in the From header (SES refuses it in the envelope).
func envelope(from string) string {
	if a, err := mail.ParseAddress(from); err == nil {
		return a.Address
	}
	return strings.TrimSpace(from)
}

func domainOf(addr string) string {
	if i := strings.LastIndex(addr, "@"); i >= 0 && i < len(addr)-1 {
		return addr[i+1:]
	}
	return "agora.invalid"
}

// redact keeps an address out of logs while leaving enough to debug with.
func redact(email string) string {
	at := strings.LastIndex(email, "@")
	if at <= 1 {
		return "***"
	}
	return email[:1] + "***" + email[at:]
}

// Fake records every message instead of sending it. Err, when set, is
// returned (and the message not recorded).
type Fake struct {
	mu   sync.Mutex
	sent []Message
	Err  error
}

// SendEmail records m.
func (f *Fake) SendEmail(_ context.Context, m Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return f.Err
	}
	f.sent = append(f.sent, m)
	return nil
}

// Sent returns the messages recorded so far.
func (f *Fake) Sent() []Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Message(nil), f.sent...)
}

// SetErr makes the next sends fail with err (nil to succeed again).
func (f *Fake) SetErr(err error) {
	f.mu.Lock()
	f.Err = err
	f.mu.Unlock()
}
