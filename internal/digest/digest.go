// Package digest sends the evening email (issue 0029,
// docs/notifications.md#evening-email): once a local day, at the hour each
// person chose, a summary of the notification items still uncleared and not
// yet emailed, with a link back to Agora and a one-click unsubscribe.
package digest

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/mail"
	"github.com/Kolonnade/Agora/internal/store"
)

// DefaultEvery is how often the job looks for due digests.
const DefaultEvery = 15 * time.Minute

// Service is the digest job.
type Service struct {
	Store   *store.Store
	Mailer  mail.Sender
	Log     *slog.Logger
	BaseURL string // public origin, for the links
	Key     []byte // signs unsubscribe links (UnsubscribeKey)
}

// Run looks for due digests every `every` until ctx ends. Every server
// process may run it: ClaimDigest locks each person with SKIP LOCKED.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = DefaultEvery
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		s.RunOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// RunOnce sends every digest that is due now. It returns how many were sent.
func (s *Service) RunOnce(ctx context.Context) int {
	ids, err := s.Store.DigestCandidates(ctx)
	if err != nil {
		s.log().Error("digest: candidates", "err", err)
		return 0
	}
	sent := 0
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		err := s.Store.ClaimDigest(ctx, id, func(b store.DigestBatch) error {
			return s.Mailer.SendEmail(ctx, s.Message(b, s.now()))
		})
		switch {
		case err == nil:
			sent++
		case errors.Is(err, store.ErrDigestSkipped):
		default:
			// Nothing was marked: the next run tries again (same local day).
			s.log().Warn("digest: not sent", "member", id, "err", err)
		}
	}
	return sent
}

// now is the store's clock, so tests that move it see the same "today".
func (s *Service) now() time.Time {
	if s.Store != nil && s.Store.Clock != nil {
		return s.Store.Clock()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Message renders a batch as an email, with the unsubscribe headers
// (RFC 2369 List-Unsubscribe, RFC 8058 one-click).
func (s *Service) Message(b store.DigestBatch, now time.Time) mail.Message {
	base := strings.TrimSuffix(s.BaseURL, "/")
	unsub := base + UnsubscribePath(Token(s.Key, b.MemberID))
	c := Build(b, base, unsub, now)
	return mail.Message{To: b.Email, Subject: c.Subject, HTML: c.HTML, Text: c.Text, Header: map[string]string{
		"List-Unsubscribe":      "<" + unsub + ">",
		"List-Unsubscribe-Post": "List-Unsubscribe=One-Click",
		"Auto-Submitted":        "auto-generated",
	}}
}

// UnsubscribeKey derives the key that signs unsubscribe links from the
// server's cookie key, so it survives restarts and differs per deployment.
func UnsubscribeKey(cookieKey []byte) []byte {
	m := hmac.New(sha256.New, cookieKey)
	m.Write([]byte("agora/digest-unsubscribe"))
	return m.Sum(nil)
}

// UnsubscribePath is the link's path on Agora.
func UnsubscribePath(token string) string { return "/unsubscribe/" + token }

const tokenPrefix = "e1."

// Token is a person's unsubscribe token: their id and a MAC over it. It
// carries no sign-in power; it can only turn the evening email off.
func Token(key []byte, memberID string) string {
	return tokenPrefix + base64.RawURLEncoding.EncodeToString([]byte(memberID)) + "." +
		base64.RawURLEncoding.EncodeToString(tokenMAC(key, memberID))
}

func tokenMAC(key []byte, memberID string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("unsubscribe:email_digest:" + memberID))
	return m.Sum(nil)[:20]
}

// Verify returns the member a token names, if its MAC is right.
func Verify(key []byte, token string) (string, bool) {
	if len(key) == 0 || len(token) > 200 || !strings.HasPrefix(token, tokenPrefix) {
		return "", false
	}
	id64, mac64, ok := strings.Cut(strings.TrimPrefix(token, tokenPrefix), ".")
	if !ok {
		return "", false
	}
	id, err1 := base64.RawURLEncoding.DecodeString(id64)
	mac, err2 := base64.RawURLEncoding.DecodeString(mac64)
	if err1 != nil || err2 != nil || len(id) == 0 {
		return "", false
	}
	if !hmac.Equal(mac, tokenMAC(key, string(id))) {
		return "", false
	}
	return string(id), true
}
