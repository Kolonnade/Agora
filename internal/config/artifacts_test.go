package config

import (
	"strings"
	"testing"
	"time"
)

// loadArtifactEnv loads the config with a working base and extra set.
func loadArtifactEnv(t *testing.T, extra map[string]string) (*Config, error) {
	env := map[string]string{
		"PORTIKO_EMBEDDED": "1", "PORTIKO_CRYPTO_KEY": testKey, "PORTIKO_REGISTRATION": "open",
		"PORTIKO_SMTP_HOST": "email-smtp.us-east-1.amazonaws.com", "PORTIKO_EMAIL_FROM": "Agora <agora@example.com>",
		"ROOM_DELETE_AFTER_DAYS": "", "ARTIFACT_DELETE_AFTER_DAYS": "", "ARTIFACT_CONTENT_ORIGIN": "",
	}
	for k, v := range extra {
		env[k] = v
	}
	baseEnv(t, env)
	return Load()
}

// TestArtifactDeleteAfter: ARTIFACT_DELETE_AFTER_DAYS defaults to the
// rooms' grace period (0077).
func TestArtifactDeleteAfter(t *testing.T) {
	load := func(extra map[string]string) (*Config, error) { return loadArtifactEnv(t, extra) }
	day := 24 * time.Hour

	c, err := load(nil)
	if err != nil || c.ArtifactDeleteAfter != 14*day {
		t.Fatalf("defaults: %v %v", err, c.ArtifactDeleteAfter)
	}
	if c, err = load(map[string]string{"ROOM_DELETE_AFTER_DAYS": "30"}); err != nil || c.ArtifactDeleteAfter != 30*day {
		t.Fatalf("follows rooms: %v %v", err, c.ArtifactDeleteAfter)
	}
	if c, err = load(map[string]string{"ROOM_DELETE_AFTER_DAYS": "30", "ARTIFACT_DELETE_AFTER_DAYS": "3"}); err != nil || c.ArtifactDeleteAfter != 3*day || c.RoomDeleteAfter != 30*day {
		t.Fatalf("own setting: %v %v", err, c.ArtifactDeleteAfter)
	}
	for v, want := range map[string]string{
		"ARTIFACT_DELETE_AFTER_DAYS=0":   "ARTIFACT_DELETE_AFTER_DAYS",
		"ARTIFACT_DELETE_AFTER_DAYS=400": "ARTIFACT_DELETE_AFTER_DAYS",
	} {
		k, val, _ := strings.Cut(v, "=")
		if _, err := load(map[string]string{k: val}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", v, err, want)
		}
	}
}
