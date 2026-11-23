package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Artifact content (0075) sets its own framing and sandbox policy; every
// other path keeps Agora's strict defaults, including the pages that frame
// artifacts.
func TestSecurityHeadersArtifactContent(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/ac/") {
			w.Header().Set("Content-Security-Policy", "sandbox allow-scripts; frame-ancestors https://agora.example")
		}
	})
	h := securityHeaders(false, "https://agora.example/id", "wss://agora.example", false, "", inner)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/ac/tok/index.html", nil))
	if got := w.Header(); got.Get("X-Frame-Options") != "" || got.Get("Content-Security-Policy") != "sandbox allow-scripts; frame-ancestors https://agora.example" ||
		got.Get("X-Content-Type-Options") != "nosniff" || got.Get("Referrer-Policy") != "" || got.Get("Strict-Transport-Security") == "" {
		t.Fatalf("/ac/ headers %v", got)
	}

	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/a/some-id", nil))
	csp := w.Header().Get("Content-Security-Policy")
	if w.Header().Get("X-Frame-Options") != "DENY" || !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("/a/ headers %v", w.Header())
	}
}

// TestSecurityHeadersContentOrigin (0079): with a content origin, Agora's
// pages may frame it and nothing else new; without one, the policy is as
// before (no frame-src).
func TestSecurityHeadersContentOrigin(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	for content, want := range map[string]string{"https://content.example": "; frame-src 'self' https://content.example", "": ""} {
		h := securityHeaders(false, "https://agora.example/id", "wss://agora.example", false, content, inner)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/a/some-id", nil))
		csp := w.Header().Get("Content-Security-Policy")
		if want != "" && !strings.HasSuffix(csp, want) {
			t.Errorf("content %q: CSP %q lacks %q", content, csp, want)
		}
		if want == "" && strings.Contains(csp, "frame-src") {
			t.Errorf("no content origin: CSP %q has frame-src", csp)
		}
		if !strings.Contains(csp, "frame-ancestors 'none'") || w.Header().Get("X-Frame-Options") != "DENY" {
			t.Errorf("content %q: %v", content, w.Header())
		}
	}
}
