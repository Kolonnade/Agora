package config

import (
	"testing"
	"time"
)

func TestRunQueueTTLAndSharing(t *testing.T) {
	for v, want := range map[string]time.Duration{"": 15 * time.Minute, "0": 0, "30": 30 * time.Minute, "90s": 90 * time.Second, "1h": time.Hour} {
		t.Setenv("RUN_QUEUE_TTL", v)
		if got, err := envMinutes("RUN_QUEUE_TTL", 15*time.Minute); err != nil || got != want {
			t.Errorf("RUN_QUEUE_TTL=%q: %v %v", v, got, err)
		}
	}
	t.Setenv("RUN_QUEUE_TTL", "soon")
	if _, err := envMinutes("RUN_QUEUE_TTL", 0); err == nil {
		t.Error("accepted a bad duration")
	}
	for v, want := range map[string]bool{"": false, "0": false, "false": false, "1": true, "true": true, "yes": true} {
		t.Setenv("ALLOW_SHARED_AGENTS", v)
		if got, err := envBool("ALLOW_SHARED_AGENTS"); err != nil || got != want {
			t.Errorf("ALLOW_SHARED_AGENTS=%q: %v %v", v, got, err)
		}
	}
	t.Setenv("ALLOW_SHARED_AGENTS", "maybe")
	if _, err := envBool("ALLOW_SHARED_AGENTS"); err == nil {
		t.Error("accepted maybe")
	}
}
