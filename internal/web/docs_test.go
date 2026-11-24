package web

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/docsite"
	"github.com/Kolonnade/Agora/internal/store"
)

// TestDocs covers the documentation pages (issue 0054): every listed page
// renders for anyone, in the site frame with its table of contents; an
// unlisted document is a 404 however it is asked for.
func TestDocs(t *testing.T) {
	e := newEnv(t)
	out := store.Member{}
	body := expect(t, e.get("/docs", out), 200, "Agora documentation", `href="/docs/getting-started"`, `href="/docs/pipeline-setup"`,
		`href="/docs/agents.md"`, `href="/llms.txt"`, `data-docs-filter`, `<main class="site-main" id="main">`, `class="skip-link"`)
	for _, p := range docsite.Pages {
		if !strings.Contains(body, template.HTMLEscapeString(p.Summary)) {
			t.Errorf("index lacks %s", p.Slug)
		}
		w := e.get("/docs/"+p.Slug, out)
		b := expect(t, w, 200, `aria-current="page">`+p.Title+`</a>`, "On this page", `class="docs-onpage-list"`, "docs/"+p.File)
		if !strings.Contains(w.Header().Get("Cache-Control"), "public") {
			t.Errorf("%s: Cache-Control %q", p.Slug, w.Header().Get("Cache-Control"))
		}
		if strings.Contains(b, "https://agora.example") {
			t.Errorf("%s: placeholder host left in", p.Slug)
		}
		// Signed in, the same page.
		expect(t, e.get("/docs/"+p.Slug, e.alex), 200, `class="doc"`)
	}
	expect(t, e.get("/docs/getting-started", out), 200, "<h1 id=\"getting-started\">Getting started</h1>",
		`<a class="doc-anchor" href="#4-connect-your-computer"`, testBase+"/install | sh")
	expect(t, e.get("/docs/pipeline-setup", out), 200, `href="/docs/examples/verify.sh"`, `href="/docs/examples/config.json"`,
		`href="/docs/teams#the-pipeline"`, "kolo broker allow", "kolo broker list", "--runner-pipeline")
	expect(t, e.get("/docs/teams", out), 200, `href="/docs/pipeline-setup"`)

	// Unlisted documents, and the repository, are not served.
	for _, p := range []string{"/docs/handoff", "/docs/handoff.md", "/docs/deploy", "/docs/design.md", "/docs/proposal", "/docs/system1-routing",
		"/docs/system1-routing.md", "/docs/chat-notifications-spec", "/docs/0018-first-run", "/docs/experiments", "/docs/screenshots",
		"/docs/screenshots/README.md", "/docs/screenshots/..%2Fdeploy.md", "/docs/examples/deploy.sh", "/docs/examples/..%2F..%2Fgo.mod", "/docs/..%2Fgo.mod",
		"/docs/kolo/x", "/docs/Kolo"} {
		if w := e.get(p, out); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", p, w.Code)
		}
	}

	// A repository-style link finds the page.
	if w := e.get("/docs/teams.md", out); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/docs/teams" {
		t.Errorf("teams.md: %d %q", w.Code, w.Header().Get("Location"))
	}
	if w := e.get("/help", out); w.Code != http.StatusFound || w.Header().Get("Location") != "/docs" {
		t.Errorf("/help: %d %q", w.Code, w.Header().Get("Location"))
	}
	if w := e.get("/docs/", out); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/docs" {
		t.Errorf("/docs/: %d %q", w.Code, w.Header().Get("Location"))
	}
	w := e.get("/docs/screenshots/01-agent-handoff-dark-desktop.png", out)
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" {
		t.Errorf("screenshot: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	w = e.get("/docs/examples/verify.sh", out)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || !strings.Contains(w.Body.String(), "AGORA_PIPELINE") {
		t.Errorf("verify.sh: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	expect(t, e.get("/docs/examples/config.json", out), 200, `"verify"`)

	// The filter works without JavaScript.
	body = expect(t, e.get("/docs?q=approve", out), 200)
	if !regexp.MustCompile(`data-docs-row [^>]*data-docs-page="[^"]*pipeline setup[^"]*">`).MatchString(body) {
		t.Error("filter hides the pipeline setup page")
	}
	if regexp.MustCompile(`data-docs-row [^>]*data-docs-page="invites[^"]*" hidden`).FindString(body) == "" {
		t.Error("filter shows the invites page")
	}
	expect(t, e.get("/docs?q=zzzqqq", out), 200, "No page matches")

	// Where the docs are linked from.
	expect(t, e.get("/", out), 200, `href="/docs/getting-started"`, `href="/docs">Documentation</a>`)
	// In the sidebar, Help is behind the pinned Account section's toggle
	// unless it is open (0100); the toggle sets the per-device cookie.
	expect(t, e.get("/agents", e.alex), 200, `data-account-toggle="open"`)
	tw := e.get("/settings/sidebar?account=open&next=/agents", e.alex)
	if tw.Code != 303 {
		t.Fatalf("open the account section: %d", tw.Code)
	}
	cs := tw.Result().Cookies()
	if len(cs) == 0 {
		t.Fatal("the toggle sets no cookie")
	}
	rq := httptest.NewRequest("GET", testBase+"/agents", nil)
	rq.Header.Set("X-Test-Member", e.alex.ID)
	for _, c := range cs {
		rq.AddCookie(c)
	}
	opened := httptest.NewRecorder()
	e.h.ServeHTTP(opened, rq)
	if !strings.Contains(opened.Body.String(), `href="/docs">`) || !strings.Contains(opened.Body.String(), "Help</span>") {
		t.Fatal("Help is not linked with the account section open")
	}
}

// TestDocsPagesHaveNoInlineCode is the CSP check of TestPagesHaveNoInlineCode
// for the documentation: no inline script, handler or style attribute.
func TestDocsPagesHaveNoInlineCode(t *testing.T) {
	e := newEnv(t)
	bad := regexp.MustCompile(`(?i)<script>|<script [^>]*>[^<]|\son[a-z]+=|\sstyle=|javascript:`)
	pages := []string{"/docs", "/docs?q=kolo"}
	for _, p := range docsite.Pages {
		pages = append(pages, "/docs/"+p.Slug)
	}
	for _, p := range pages {
		body := expect(t, e.get(p, store.Member{}), 200)
		if m := bad.FindString(body); m != "" {
			t.Errorf("%s contains %q", p, m)
		}
		if n := strings.Count(body, "<script"); n != 1 {
			t.Errorf("%s has %d scripts, want agora.js only", p, n)
		}
		if check := iconBtnTag.FindAllString(body, -1); len(check) > 0 {
			for _, tag := range check {
				if !strings.Contains(tag, ` title="`) {
					t.Errorf("%s: icon button without a title: %s", p, tag)
				}
			}
		}
		// Every heading's self-link has a tooltip (0017).
		for _, a := range regexp.MustCompile(`<a class="doc-anchor"[^>]*>`).FindAllString(body, -1) {
			if !strings.Contains(a, ` title="`) {
				t.Errorf("%s: %s", p, a)
			}
		}
	}
}
