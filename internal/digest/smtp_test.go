package digest_test

// The evening email end to end through the real SMTP sender, into an
// in-process SMTP sink (or a local catcher such as Mailpit when
// AGORA_TEST_SMTP=host:port is set). With AGORA_DIGEST_SAMPLE_DIR set it
// writes the message and its HTML and text parts there (issues/0029).

import (
	"bytes"
	"context"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/digest"
	agmail "github.com/Kolonnade/Agora/internal/mail"
	"github.com/Kolonnade/Agora/internal/mail/mailtest"
)

func TestDigestThroughSMTP(t *testing.T) {
	e, clk, _, svc := setup(t, time.Date(2026, 11, 20, 14, 2, 0, 0, time.UTC))
	ctx := context.Background()
	sink := mailtest.NewSink(t)
	smtp := &agmail.SMTP{Host: sink.Host(), Port: sink.Port(), From: "Agora <agora@agora.example>"}
	external := os.Getenv("AGORA_TEST_SMTP")
	if external != "" {
		h, p, err := net.SplitHostPort(external)
		if err != nil {
			t.Fatal(err)
		}
		smtp.Host, smtp.Port = h, atoi(t, p)
	}
	svc.Mailer = smtp

	// Mock accounts: Blake is away in Berlin; Alex and Sam write, one of
	// Sam's through an agent's key.
	alex, sam, blake := e.Member("alex"), e.Member("sam"), e.Member("blake")
	if _, err := e.Pool.Exec(ctx, `UPDATE members SET name = 'Alex Rivera' WHERE id = $1`, alex.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Pool.Exec(ctx, `UPDATE members SET name = 'Sam Okafor' WHERE id = $1`, sam.ID); err != nil {
		t.Fatal(err)
	}
	settings(t, e, blake, "Europe/Berlin", 18, false)
	general := e.Room(alex, "General", blake, sam)
	hw := e.Room(sam, "Hardware bench", blake)
	e.As(alex).Post(general.Slug, "@blake can you look at the **launch checklist** before Monday? I left two questions in the thread.")
	clk.add(47 * time.Minute)
	e.As(sam).Post(general.Slug, "@blake the venue confirmed: doors at 18:30, we have the room until 22:00.")
	clk.add(2 * time.Hour)
	_, key := e.AgentKey(sam, "bench-bot")
	e.Bearer(key).Post(hw.Slug, "@blake Flashed rev C firmware to all 12 boards. 11 passed the smoke test; board 7 fails I2C at 400 kHz, fine at 100 kHz. Logs are pinned.")
	clk.add(9 * time.Minute)
	e.As(sam).Post(hw.Slug, "@blake <script>alert(1)</script> is what the old test page printed, for the record.")

	clk.set(time.Date(2026, 11, 20, 17, 0, 0, 0, time.UTC)) // 18:00 in Berlin
	if n := svc.RunOnce(ctx); n != 1 {
		t.Fatalf("sent %d", n)
	}
	if external != "" {
		t.Logf("sent to %s; check the catcher", external)
		return
	}
	got := sink.Messages()
	if len(got) != 1 || got[0].To[0] != blake.Email {
		t.Fatalf("sink got %+v", got)
	}
	raw := got[0].Data
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Header.Get("Subject") != "You have 4 unread messages" || msg.Header.Get("List-Unsubscribe-Post") != "List-Unsubscribe=One-Click" ||
		!strings.HasPrefix(msg.Header.Get("List-Unsubscribe"), "<https://agora.example/unsubscribe/e1.") {
		t.Fatalf("headers: %v", msg.Header)
	}
	_, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	mr := multipart.NewReader(msg.Body, params["boundary"])
	body := map[string]string{}
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p)
		ct, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type"))
		body[ct] = string(b)
	}
	html, text := body["text/html"], body["text/plain"]
	if strings.Contains(html, "<script>") || !strings.Contains(html, "&lt;script&gt;") {
		t.Fatal("message text not escaped in the HTML")
	}
	for _, want := range []string{"Sam Okafor · via bench-bot", "15:02", "#" + hw.Slug, "Europe/Berlin", "Turn off this email"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	// The unsubscribe link in the email verifies.
	tok := strings.TrimSuffix(strings.TrimPrefix(msg.Header.Get("List-Unsubscribe"), "<https://agora.example/unsubscribe/"), ">")
	if id, ok := digest.Verify(svc.Key, tok); !ok || id != blake.ID {
		t.Fatalf("unsubscribe token in the email: %q %v", id, ok)
	}

	if dir := os.Getenv("AGORA_DIGEST_SAMPLE_DIR"); dir != "" {
		for name, data := range map[string]string{"sample-digest.eml": string(raw), "sample-digest.html": html, "sample-digest.txt": text} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.ReplaceAll(data, "\r\n", "\n")), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("wrote the sample to %s", dir)
	}
}

func atoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
