package config

import (
	"strings"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

func TestPushConfig(t *testing.T) {
	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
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
	otherPriv, _, _ := webpush.GenerateVAPIDKeys()
	for name, env := range map[string]map[string]string{
		"partial":  {"VAPID_PUBLIC_KEY": pub},
		"mismatch": {"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": otherPriv, "VAPID_SUBJECT": "mailto:ops@example.com"},
		"garbage":  {"VAPID_PUBLIC_KEY": "nope", "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "mailto:ops@example.com"},
		"subject":  {"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "ops@example.com"},
		"http":     {"VAPID_PUBLIC_KEY": pub, "VAPID_PRIVATE_KEY": priv, "VAPID_SUBJECT": "http://example.com"},
		"delay":    {"PUSH_BATCH_DELAY": "0"},
		"poll":     {"PUSH_POLL_EVERY": "10ms"},
	} {
		if _, errs := load(env); len(errs) == 0 {
			t.Errorf("%s: accepted", name)
		} else if name == "partial" && !strings.Contains(errs[0], "agora vapid-keys") {
			t.Errorf("partial: %v", errs)
		}
	}
}
