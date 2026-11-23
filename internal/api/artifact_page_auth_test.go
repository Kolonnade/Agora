package api_test

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// acGet loads artifact content the way the viewer's browser loads the
// page: signed in as the viewer the link was made for (0091).
func acGet(c *tu.Client, path string) *tu.Resp {
	h := http.Header{"Sec-Fetch-Dest": {"iframe"}}
	if v := contentViewer(path); v != "" {
		h.Set(tu.SessionHeader, v)
	}
	return c.DoHeader("GET", path, nil, h)
}

// contentViewer reads the viewer id out of a content link's token.
func contentViewer(path string) string {
	rest, ok := strings.CutPrefix(path, "/ac/")
	if !ok {
		// /a/{id}/c/{token}/… (0092)
		_, after, found := strings.Cut(path, "/c/")
		if !strings.HasPrefix(path, "/a/") || !found {
			return ""
		}
		rest = after
	}
	tok, _, _ := strings.Cut(rest, "/")
	p64, _, _ := strings.Cut(tok, ".")
	b, err := base64.RawURLEncoding.DecodeString(p64)
	if err != nil {
		return ""
	}
	parts := strings.Split(string(b), ".")
	if len(parts) != 4 {
		return ""
	}
	return parts[2]
}

// A content link copied out of the browser opens nothing for anyone but
// its viewer, signed in (0091). The page's own files (scripts, styles,
// images, data) are fetched by its sandboxed frame, which sends no cookies,
// so they go by the token, which lasts minutes.
func TestArtifactPageNeedsItsViewer(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	a := e.As(alex)
	art := createArtifact(t, a, "Private", textFile("index.html", "secret page"), textFile("app.js", "x()")).Artifact
	anon := e.Anon()
	link := e.API.ArtifactContentURL(art.ID, 1, alex.ID)

	// The viewer, signed in, in a frame or a tab.
	for _, dest := range []string{"iframe", "document"} {
		r := anon.DoHeader("GET", link, nil, http.Header{"Sec-Fetch-Dest": {dest}, tu.SessionHeader: {alex.ID}}).Expect(t, http.StatusOK)
		if string(r.Body) != "secret page" {
			t.Fatalf("%s: %q", dest, r.Body)
		}
	}
	// Signed out, signed in as someone else, or no browser headers at all.
	for name, h := range map[string]http.Header{
		"signed out, tab":       {"Sec-Fetch-Dest": {"document"}},
		"signed out, frame":     {"Sec-Fetch-Dest": {"iframe"}},
		"another member":        {"Sec-Fetch-Dest": {"document"}, tu.SessionHeader: {blake.ID}},
		"no headers (curl)":     {},
		"another member, embed": {"Sec-Fetch-Dest": {"embed"}, tu.SessionHeader: {blake.ID}},
	} {
		if r := anon.DoHeader("GET", link, nil, h); r.Status != http.StatusNotFound || strings.Contains(string(r.Body), "secret") {
			t.Errorf("%s: %d %q", name, r.Status, r.Body)
		}
	}
	// The page's files, fetched by its frame without cookies, go by token.
	files := strings.TrimSuffix(link, "index.html")
	anon.DoHeader("GET", files+"app.js", nil, http.Header{"Sec-Fetch-Dest": {"script"}}).Expect(t, http.StatusOK)
}
