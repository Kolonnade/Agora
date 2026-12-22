package config

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Kampanile/vapid"
)

func TestPushConfig(t *testing.T) {
	keys, err := vapid.Generate()
	if err != nil {
		t.Fatal(err)
	}
	pub, priv := keys.PublicKey, keys.PrivateKey.Reveal()
	load := func(env map[string]string) (*Config, []string) {
		for _, k := range []string{"VAPID_PUBLIC_KEY", "VAPID_PRIVATE_KEY", "VAPID_SUBJECT", "PUSH_BATCH_DELAY", "PUSH_COOLDOWN", "PUSH_POLL_EVERY"} {
			t.Setenv(k, env[k])
		}
		c := &Config{}
		return c, loadPush(c)
	}

	// None set: push off, defaults for the timing.
	c, errs := load(nil)
	if len(errs) != 0 || c.Push.On() || c.Push.BatchDelay != 30*time.Second || c.Push.Cooldown != time.Hour || c.Push.PollEvery != 5*time.Second {
		t.Fatalf("defaults: %+v %v", c.Push, errs)
	}
	// All three: on.
	c, errs = load(map[string]string{"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "mailto:ops@example.com",
		"PUSH_BATCH_DELAY": "30s", "PUSH_COOLDOWN": "15m", "PUSH_POLL_EVERY": "5s"})
	if len(errs) != 0 || !c.Push.On() || c.Push.BatchDelay != 30*time.Second || c.Push.Cooldown != 15*time.Minute || c.Push.PollEvery != 5*time.Second {
		t.Fatalf("on: %+v %v", c.Push, errs)
	}
	// Some but not all, a mismatched pair, a bad subject, bad timing.
	other, err := vapid.Generate()
	if err != nil {
		t.Fatal(err)
	}
	otherPriv := other.PrivateKey.Reveal()
	const (
		help    = " (generate them with: agora vapid-keys)"
		partial = "VAPID_PUBLIC_KEY, VAPID_PRIVATE_KEY and VAPID_SUBJECT go together: set all three, or none to turn push off" + help
		badPub  = "VAPID_PUBLIC_KEY must be a base64url P-256 public key" + help
		subject = "VAPID_SUBJECT must be mailto:you@example.com or an https:// URL, so push services can reach you"
	)
	for name, c := range map[string]struct {
		env  map[string]string
		want []string
	}{
		"partial":  {map[string]string{"VAPID_PUBLIC_KEY": pub}, []string{partial}},
		"private":  {map[string]string{"VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "mailto:ops@example.com"}, []string{partial}},
		"mismatch": {map[string]string{"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": otherPriv, "VAPID_SUBJECT": "mailto:ops@example.com"}, []string{"VAPID_PUBLIC_KEY and VAPID_PRIVATE_KEY are not a pair" + help}},
		"garbage":  {map[string]string{"VAPID_PUBLIC_KEY": "nope", "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "mailto:ops@example.com"}, []string{badPub}},
		"secret":   {map[string]string{"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv + "x", "VAPID_SUBJECT": "mailto:ops@example.com"}, []string{"VAPID_PRIVATE_KEY must be a base64url P-256 private key" + help}},
		"subject":  {map[string]string{"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "ops@example.com"}, []string{subject}},
		"http":     {map[string]string{"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "http://example.com"}, []string{subject}},
		"both":     {map[string]string{"VAPID_PUBLIC_KEY": "nope", "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "ops@example.com"}, []string{badPub, subject}},
		"delay":    {map[string]string{"PUSH_BATCH_DELAY": "0"}, []string{"PUSH_BATCH_DELAY must be a positive duration such as 30s"}},
		"poll":     {map[string]string{"PUSH_POLL_EVERY": "10ms"}, []string{"PUSH_POLL_EVERY must be a duration of at least 1s, such as 5s"}},
	} {
		cfg, errs := load(c.env)
		if !slices.Equal(errs, c.want) {
			t.Errorf("%s: %q, want %q", name, errs, c.want)
		}
		if cfg.Push.On() {
			t.Errorf("%s: push on", name)
		}
		if out := fmt.Sprintf("%v %+v", errs, cfg.Push); strings.Contains(out, priv) || strings.Contains(out, otherPriv) {
			t.Errorf("%s: a private key is printed", name)
		}
	}
	c, _ = load(map[string]string{"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "mailto:ops@example.com"})
	if out := fmt.Sprintf("%v %+v %#v", c.Push, c.Push, c.Push); strings.Contains(out, priv) {
		t.Error("the loaded config prints the private key")
	}
}
