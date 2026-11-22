package mail_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"
	"time"

	agmail "github.com/Kolonnade/Agora/internal/mail"
	"github.com/Kolonnade/Agora/internal/mail/mailtest"
)

// parts reads a multipart/alternative message: headers, then each part's
// decoded body by content type.
func parts(t *testing.T, raw []byte) (*mail.Message, map[string]string) {
	t.Helper()
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("not a message: %v\n%s", err, raw)
	}
	mt, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/alternative" {
		t.Fatalf("content type %q: %v", msg.Header.Get("Content-Type"), err)
	}
	out := map[string]string{}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	for {
		p, err := mr.NextPart() // decodes quoted-printable
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p)
		ct, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type"))
		out[ct] = string(b)
	}
	return msg, out
}

func TestSMTPSendsMultipartWithHeaders(t *testing.T) {
	sink := mailtest.NewSink(t)
	s := &agmail.SMTP{Host: sink.Host(), Port: sink.Port(), From: "Agora <agora@example.test>"}
	long := strings.Repeat("a long line with ünïcode and = signs ", 10)
	err := s.SendEmail(context.Background(), agmail.Message{
		To: "blake@example.net", Subject: "3 unread messages in #général",
		Text: "Hello\n.leading dot\n" + long, HTML: "<p>Hello</p>\n<p>" + long + "</p>",
		Header: map[string]string{"List-Unsubscribe": "<https://agora.example/unsubscribe/e1.x.y>", "List-Unsubscribe-Post": "List-Unsubscribe=One-Click"},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := sink.Messages()
	if len(got) != 1 || got[0].From != "agora@example.test" || len(got[0].To) != 1 || got[0].To[0] != "blake@example.net" {
		t.Fatalf("envelope: %+v", got)
	}
	msg, body := parts(t, got[0].Data)
	dec := new(mime.WordDecoder)
	subj, _ := dec.DecodeHeader(msg.Header.Get("Subject"))
	if subj != "3 unread messages in #général" || msg.Header.Get("From") != "Agora <agora@example.test>" || msg.Header.Get("To") != "blake@example.net" {
		t.Fatalf("headers: %v (subject %q)", msg.Header, subj)
	}
	if msg.Header.Get("List-Unsubscribe-Post") != "List-Unsubscribe=One-Click" || msg.Header.Get("List-Unsubscribe") != "<https://agora.example/unsubscribe/e1.x.y>" ||
		msg.Header.Get("Message-Id") == "" || msg.Header.Get("Date") == "" {
		t.Fatalf("headers: %v", msg.Header)
	}
	if want := "Hello\r\n.leading dot\r\n" + long; body["text/plain"] != want {
		t.Fatalf("text part:\n%q\nwant\n%q", body["text/plain"], want)
	}
	if !strings.Contains(body["text/html"], "<p>"+long+"</p>") {
		t.Fatalf("html part: %q", body["text/html"])
	}
}

func TestBuildRefusesInjection(t *testing.T) {
	now := time.Now()
	ok := agmail.Message{To: "a@example.net", Subject: "s", Text: "t", HTML: "h"}
	if _, err := agmail.Build(ok, "x@example.test", now); err != nil {
		t.Fatal(err)
	}
	for name, m := range map[string]agmail.Message{
		"to with CRLF":        {To: "a@example.net\r\nBcc: b@example.net"},
		"to with name":        {To: "Alex <a@example.net>"},
		"two recipients":      {To: "a@example.net, b@example.net"},
		"header value CRLF":   {To: "a@example.net", Header: map[string]string{"List-Unsubscribe": "<x>\r\nBcc: b@example.net"}},
		"header name colon":   {To: "a@example.net", Header: map[string]string{"X-A: b": "c"}},
		"header name newline": {To: "a@example.net", Header: map[string]string{"X\nA": "c"}},
	} {
		if _, err := agmail.Build(m, "x@example.test", now); !errors.Is(err, agmail.ErrBadMessage) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A subject with line breaks (room names are user input) stays one line.
	raw, err := agmail.Build(agmail.Message{To: "a@example.net", Subject: "hi\r\nBcc: b@example.net"}, "x@example.test", now)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil || msg.Header.Get("Bcc") != "" {
		t.Fatalf("subject injected a header: %v %v", msg.Header, err)
	}
}

func TestSMTPSkipsTestDomains(t *testing.T) {
	sink := mailtest.NewSink(t)
	s := &agmail.SMTP{Host: sink.Host(), Port: sink.Port(), From: "agora@example.test", SkipDomains: []string{"example.test"}}
	if err := s.SendEmail(context.Background(), agmail.Message{To: "blake@example.test", Subject: "s", Text: "t", HTML: "h"}); err != nil {
		t.Fatal(err)
	}
	if n := len(sink.Messages()); n != 0 {
		t.Fatalf("sent %d to a test domain", n)
	}
}

func TestValidAddress(t *testing.T) {
	for s, want := range map[string]bool{
		"a@example.net": true, "": false, "a": false, "Alex <a@example.net>": false,
		"a@example.net\n": false, "a@b@example.net": false, "a@example.net,b@example.net": false,
	} {
		if agmail.ValidAddress(s) != want {
			t.Errorf("ValidAddress(%q) = %v", s, !want)
		}
	}
}
