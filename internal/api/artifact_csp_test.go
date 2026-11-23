package api_test

import (
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
)

// TestArtifactContentCSP checks every directive of an artifact's content
// policy (0075, 0085): scripts, styles, fonts and images from its own files
// and the fixed CDNs; connections, forms, <base>, frames and workers only
// to its own files; no plugins; nothing else; and the sandbox without
// allow-same-origin.
func TestArtifactContentCSP(t *testing.T) {
	const origin = "https://agora.example"
	a := api.New(api.Config{BaseURL: origin + "/"})
	own := origin + "/ac/TOKEN/"
	csp := a.ArtifactContentCSP("TOKEN")

	got := map[string]string{}
	for _, d := range strings.Split(csp, ";") {
		d = strings.TrimSpace(d)
		name, value, _ := strings.Cut(d, " ")
		if _, dup := got[name]; dup {
			t.Errorf("directive %s twice", name)
		}
		got[name] = value
	}
	cdns := "https://cdnjs.cloudflare.com https://cdn.jsdelivr.net https://unpkg.com"
	fonts := "https://fonts.googleapis.com https://fonts.gstatic.com"
	want := map[string]string{
		"sandbox":         "allow-scripts allow-forms allow-popups allow-modals",
		"default-src":     "'none'",
		"script-src":      own + " 'unsafe-inline' data: blob: " + cdns,
		"style-src":       own + " 'unsafe-inline' data: blob: " + cdns + " " + fonts,
		"font-src":        own + " data: blob: " + cdns + " " + fonts,
		"img-src":         own + " data: blob: " + cdns,
		"media-src":       own + " data: blob:",
		"connect-src":     own,
		"frame-src":       own,
		"child-src":       own,
		"worker-src":      own + " blob:",
		"object-src":      "'none'",
		"manifest-src":    "'none'",
		"form-action":     own,
		"base-uri":        own,
		"frame-ancestors": origin,
	}
	for name, v := range want {
		if got[name] != v {
			t.Errorf("%s = %q, want %q", name, got[name], v)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("unexpected directive %s %q", name, got[name])
		}
	}
	for _, bad := range []string{"allow-same-origin", "allow-top-navigation", "'unsafe-eval'", "*", "https:", "http:"} {
		for _, f := range strings.Fields(csp) {
			if strings.TrimSuffix(f, ";") == bad {
				t.Errorf("CSP has %s: %q", bad, csp)
			}
		}
	}
	// Nothing that sends data and reads an answer reaches a CDN.
	for _, name := range []string{"connect-src", "form-action", "frame-src", "worker-src", "base-uri"} {
		if strings.Contains(got[name], "cdn") || strings.Contains(got[name], "unpkg") || strings.Contains(got[name], "fonts.") {
			t.Errorf("%s reaches out: %q", name, got[name])
		}
	}
}
