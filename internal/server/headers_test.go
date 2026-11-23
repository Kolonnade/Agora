package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
)

// Artifact content (0075) sets its own framing and sandbox policy, at
// /a/{id}/c/{token}/… (0092) and at /ac/{token}/… where it was; every other
// path keeps Agora's strict defaults, including the pages that frame
// artifacts and everything else under /a/{id}.
func TestSecurityHeadersArtifactContent(t *testing.T) {
	const own = "sandbox allow-scripts; frame-ancestors https://agora.example"
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if api.IsArtifactContentPath(r.URL.Path) {
			w.Header().Set("Content-Security-Policy", own)
		}
	})
	h := securityHeaders(false, "https://agora.example/id", "wss://agora.example", false, inner)

	for _, p := range []string{"/ac/tok/index.html", "/a/4cJh3bXfGzQe8Rk2pW1sTn/c/tok/index.html", "/a/4cJh3bXfGzQe8Rk2pW1sTn/c/tok/css/site.css"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if got := w.Header(); got.Get("X-Frame-Options") != "" || got.Get("Content-Security-Policy") != own ||
			got.Get("X-Content-Type-Options") != "nosniff" || got.Get("Referrer-Policy") != "" || got.Get("Strict-Transport-Security") == "" {
			t.Fatalf("%s headers %v", p, got)
		}
	}

	for _, p := range []string{"/a/some-id", "/a/4cJh3bXfGzQe8Rk2pW1sTn", "/a/4cJh3bXfGzQe8Rk2pW1sTn/full", "/a/4cJh3bXfGzQe8Rk2pW1sTn/access", "/a/4cJh3bXfGzQe8Rk2pW1sTn/cx/tok", "/a"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		csp := w.Header().Get("Content-Security-Policy")
		if w.Header().Get("X-Frame-Options") != "DENY" || !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Fatalf("%s headers %v", p, w.Header())
		}
	}
}
