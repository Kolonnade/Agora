package config

import (
	"crypto/ecdh"
	"encoding/base64"
	"net/url"
	"os"
	"strings"
	"time"
)

// Push is the Web Push setup (issue 0028). Push is off unless all three
// VAPID settings are given.
type Push struct {
	PublicKey  string        // VAPID_PUBLIC_KEY, base64url P-256 public key (65 bytes)
	PrivateKey string        // VAPID_PRIVATE_KEY, base64url P-256 private key (32 bytes)
	Subject    string        // VAPID_SUBJECT, mailto:you@example.com or an https URL
	BatchDelay time.Duration // PUSH_BATCH_DELAY (default 30s)
	Cooldown   time.Duration // PUSH_COOLDOWN (default 1h)
	PollEvery  time.Duration // PUSH_POLL_EVERY (default 5s)
}

// On reports whether Web Push is configured.
func (p Push) On() bool { return p.PublicKey != "" }

// VAPIDKeyHelp says how to make the keys.
const VAPIDKeyHelp = "generate them with: agora vapid-keys"

func loadPush(c *Config) []string {
	var errs []string
	p := Push{
		PublicKey:  strings.TrimSpace(os.Getenv("VAPID_PUBLIC_KEY")),
		PrivateKey: strings.TrimSpace(os.Getenv("VAPID_PRIVATE_KEY")),
		Subject:    strings.TrimSpace(os.Getenv("VAPID_SUBJECT")),
	}
	var err error
	if p.BatchDelay, err = envMinutes("PUSH_BATCH_DELAY", 30*time.Second); err != nil || p.BatchDelay <= 0 {
		errs = append(errs, "PUSH_BATCH_DELAY must be a positive duration such as 30s")
	}
	if p.Cooldown, err = envMinutes("PUSH_COOLDOWN", time.Hour); err != nil || p.Cooldown <= 0 {
		errs = append(errs, "PUSH_COOLDOWN must be a positive duration such as 1h")
	}
	if p.PollEvery, err = envMinutes("PUSH_POLL_EVERY", 5*time.Second); err != nil || p.PollEvery < time.Second {
		errs = append(errs, "PUSH_POLL_EVERY must be a duration of at least 1s, such as 5s")
	}
	set := 0
	for _, v := range []string{p.PublicKey, p.PrivateKey, p.Subject} {
		if v != "" {
			set++
		}
	}
	switch set {
	case 0:
	case 3:
		if err := CheckVAPID(p.PublicKey, p.PrivateKey); err != "" {
			errs = append(errs, err)
		}
		if u, perr := url.Parse(p.Subject); perr != nil || !(u.Scheme == "mailto" && u.Opaque != "" || u.Scheme == "https" && u.Host != "") {
			errs = append(errs, "VAPID_SUBJECT must be mailto:you@example.com or an https:// URL, so push services can reach you")
		}
	default:
		errs = append(errs, "VAPID_PUBLIC_KEY, VAPID_PRIVATE_KEY and VAPID_SUBJECT go together: set all three, or none to turn push off ("+VAPIDKeyHelp+")")
	}
	c.Push = p
	return errs
}

// CheckVAPID checks that the keys are a matching P-256 pair in base64url,
// and returns a message saying what's wrong, or "".
func CheckVAPID(public, private string) string {
	dec := func(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "=")) }
	pub, err := dec(public)
	if err != nil || len(pub) != 65 {
		return "VAPID_PUBLIC_KEY must be a base64url P-256 public key (" + VAPIDKeyHelp + ")"
	}
	priv, err := dec(private)
	if err != nil || len(priv) != 32 {
		return "VAPID_PRIVATE_KEY must be a base64url P-256 private key (" + VAPIDKeyHelp + ")"
	}
	k, err := ecdh.P256().NewPrivateKey(priv)
	if err != nil || string(k.PublicKey().Bytes()) != string(pub) {
		return "VAPID_PUBLIC_KEY and VAPID_PRIVATE_KEY are not a pair (" + VAPIDKeyHelp + ")"
	}
	return ""
}
