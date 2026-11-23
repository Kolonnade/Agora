package api_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// contentGet sends GET path to the test server with host as its Host.
func contentGet(t *testing.T, e *tu.Env, host, path string, h http.Header) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest("GET", e.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range h {
		req.Header[k] = v
	}
	if host != "" {
		req.Host = host
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(body)
}

// TestArtifactContentOrigin (0079): with ARTIFACT_CONTENT_ORIGIN, content
// links point there, its policy names it, only its host serves /ac/, and
// it serves nothing else. Without it, links stay on Agora's origin and the
// Host routes nothing.
func TestArtifactContentOrigin(t *testing.T) {
	const origin = "https://content.example.test"
	e := tu.NewEnv(t, tu.Options{ArtifactContentOrigin: origin})
	alex := e.Member("alex")
	a := e.As(alex)
	art := createArtifact(t, a, "Page", textFile("index.html", "<p>hi"), textFile("app.js", "1")).Artifact

	link := e.API.ArtifactContentURL(art.ID, 1, alex.ID)
	if !strings.HasPrefix(link, origin+"/ac/") || !strings.HasSuffix(link, "/index.html") {
		t.Fatalf("content link %q", link)
	}
	if e.API.ContentOrigin() != origin {
		t.Fatalf("ContentOrigin %q", e.API.ContentOrigin())
	}
	path := strings.TrimPrefix(link, origin)
	tok := strings.Split(strings.TrimPrefix(path, "/ac/"), "/")[0]

	// The content host serves it, with its own origin in the policy and
	// only Agora allowed to frame it.
	status, h, body := contentGet(t, e, "content.example.test", path, nil)
	if status != http.StatusOK || body != "<p>hi" {
		t.Fatalf("content host: %d %q", status, body)
	}
	csp := h.Get("Content-Security-Policy")
	own := origin + "/ac/" + tok + "/"
	for _, want := range []string{"sandbox allow-scripts allow-forms allow-popups allow-modals;", "script-src " + own + " ", "connect-src " + own + ";",
		"form-action " + own + ";", "base-uri " + own + ";", "frame-ancestors " + e.URL} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "allow-same-origin") || strings.Contains(csp, e.URL+"/ac/") {
		t.Errorf("CSP %q names Agora's origin for content", csp)
	}
	if status, _, _ := contentGet(t, e, "content.example.test:443", "/ac/"+tok+"/app.js", nil); status != http.StatusOK {
		t.Errorf("content host with :443: %d", status)
	}

	// Agora's own host refuses /ac/, even with a valid token.
	if status, h, _ := contentGet(t, e, "", path, nil); status != http.StatusNotFound || h.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("Agora's host serves content: %d %v", status, h)
	}
	// The content host serves nothing but /ac/: not the API, even with a
	// session, nor any other path.
	for _, p := range []string{"/api/v1/me", "/api/v1/artifacts", "/mcp", "/", "/a/" + art.ID} {
		status, h, _ := contentGet(t, e, "content.example.test", p, a.Header())
		if status != http.StatusNotFound || !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Errorf("content host %s: %d %v", p, status, h)
		}
	}
	// Agora's API is unchanged on its own host.
	a.Do("GET", "/api/v1/artifacts", nil).Expect(t, http.StatusOK)

	// Unset: links are relative, Agora serves /ac/, and a Host routes
	// nothing.
	e2 := tu.NewEnv(t, tu.Options{})
	bo := e2.Member("bo")
	art2 := createArtifact(t, e2.As(bo), "Page", textFile("index.html", "plain")).Artifact
	link2 := e2.API.ArtifactContentURL(art2.ID, 1, bo.ID)
	if !strings.HasPrefix(link2, "/ac/") || e2.API.ContentOrigin() != "" {
		t.Fatalf("unset link %q", link2)
	}
	if status, h, body := contentGet(t, e2, "", link2, nil); status != http.StatusOK || body != "plain" ||
		!strings.Contains(h.Get("Content-Security-Policy"), "connect-src "+e2.URL+"/ac/") {
		t.Fatalf("unset content: %d %q %v", status, body, h)
	}
	if status, _, _ := contentGet(t, e2, "content.example.test", "/api/v1/artifacts", e2.As(bo).Header()); status != http.StatusOK {
		t.Fatalf("unset: another Host is routed: %d", status)
	}
}
