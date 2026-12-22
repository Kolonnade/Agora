package config

import (
	"os"
	"strings"
	"time"

	"github.com/Kolonnade/Kampanile/vapid"
)

// Push is the Web Push setup (issue 0028). Push is off unless all three
// VAPID settings are given.
type Push struct {
	vapid.Keys               // VAPID_PUBLIC_KEY, VAPID_PRIVATE_KEY, VAPID_SUBJECT
	BatchDelay time.Duration // PUSH_BATCH_DELAY (default 30s)
	Cooldown   time.Duration // PUSH_COOLDOWN (default 1h)
	PollEvery  time.Duration // PUSH_POLL_EVERY (default 5s)
}

// VAPIDKeyHelp says how to make the keys.
const VAPIDKeyHelp = "generate them with: agora vapid-keys"

func loadPush(c *Config) []string {
	var errs []string
	var p Push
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
	if p.Keys, err = vapid.Load(os.Getenv); err != nil {
		errs = append(errs, vapidErrors(err)...)
	}
	c.Push = p
	return errs
}

// vapidErrors words vapid.Load's error like the rest of the startup errors:
// one line per problem, and how to make the keys where that's the fix.
func vapidErrors(err error) []string {
	var out []string
	for _, line := range strings.Split(err.Error(), "\n") {
		line = strings.TrimPrefix(strings.TrimPrefix(line, vapid.ErrInvalid.Error()+": "), "vapid: ")
		if !strings.HasPrefix(line, vapid.EnvSubject) {
			line += " (" + VAPIDKeyHelp + ")"
		}
		out = append(out, line)
	}
	return out
}
