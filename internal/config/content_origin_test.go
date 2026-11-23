package config

import (
	"strings"
	"testing"
)

// TestArtifactContentOrigin: ARTIFACT_CONTENT_ORIGIN (0079) is empty by
// default, and must be another https origin with no path.
func TestArtifactContentOrigin(t *testing.T) {
	c, err := loadArtifactEnv(t, nil)
	if err != nil || c.ArtifactContentOrigin != "" {
		t.Fatalf("default: %v %q", err, c.ArtifactContentOrigin)
	}
	if c, err = loadArtifactEnv(t, map[string]string{"ARTIFACT_CONTENT_ORIGIN": "https://Agora-Content.example.com/"}); err != nil || c.ArtifactContentOrigin != "https://agora-content.example.com" {
		t.Fatalf("content origin: %v %q", err, c.ArtifactContentOrigin)
	}
	for v, want := range map[string]string{
		"http://agora-content.example.com":     "ARTIFACT_CONTENT_ORIGIN must be https",
		"https://agora-content.example.com/ac": "ARTIFACT_CONTENT_ORIGIN must be https",
		"agora-content.example.com":            "ARTIFACT_CONTENT_ORIGIN must be https",
		"https://agora.example.com":            "different host",
	} {
		if _, err := loadArtifactEnv(t, map[string]string{"ARTIFACT_CONTENT_ORIGIN": v}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", v, err, want)
		}
	}
}
