package api_test

import (
	"net/http"
	"testing"

	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// voice_language is a pref (0120): auto by default, auto or a code from
// voice.Languages, refused otherwise, and kept when another setting changes.
func TestVoiceLanguagePref(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	b := e.As(e.Member("moon"))
	if p := prefsOf(t, b); p.VoiceLanguage != "auto" {
		t.Fatalf("default %q", p.VoiceLanguage)
	}
	b.Do("PATCH", "/api/v1/me/prefs", map[string]string{"voice_language": "ko"}).Expect(t, http.StatusOK)
	if p := prefsOf(t, b); p.VoiceLanguage != "ko" {
		t.Fatalf("set ko, read %q", p.VoiceLanguage)
	}
	b.Do("PATCH", "/api/v1/me/prefs", map[string]string{"theme": "amber"}).Expect(t, http.StatusOK)
	if p := prefsOf(t, b); p.VoiceLanguage != "ko" {
		t.Fatalf("changing theme reset it to %q", p.VoiceLanguage)
	}
	for _, bad := range []string{"xx1", "korean", ""} {
		if r := b.Do("PATCH", "/api/v1/me/prefs", map[string]string{"voice_language": bad}).Expect(t, http.StatusBadRequest); r.ErrCode() == "" {
			t.Fatalf("%q: no error code", bad)
		}
	}
	b.Do("PATCH", "/api/v1/me/prefs", map[string]string{"voice_language": "auto"}).Expect(t, http.StatusOK)
	if p := prefsOf(t, b); p.VoiceLanguage != "auto" {
		t.Fatalf("set auto, read %q", p.VoiceLanguage)
	}
}
