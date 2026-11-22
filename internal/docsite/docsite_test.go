package docsite

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	agora "github.com/Kolonnade/Agora"
)

// TestEmbeddedMatchesPages checks the binary carries exactly the listed
// documents: every page's file, and no other Markdown from docs/.
func TestEmbeddedMatchesPages(t *testing.T) {
	embedded, err := fs.Glob(agora.Docs, "docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, p := range Pages {
		want = append(want, "docs/"+p.File)
	}
	sort.Strings(embedded)
	sort.Strings(want)
	if strings.Join(embedded, " ") != strings.Join(want, " ") {
		t.Errorf("embedded %v, pages %v", embedded, want)
	}
	for _, internal := range []string{"handoff.md", "proposal.md", "deploy.md", "design.md", "system1-routing.md", "chat-notifications-spec.md"} {
		if _, ok := Published(internal); ok {
			t.Errorf("%s is published", internal)
		}
		if _, err := fs.Stat(agora.Docs, "docs/"+internal); err == nil {
			t.Errorf("%s is embedded", internal)
		}
	}
	for _, e := range Examples {
		if _, ok := ExampleFile(e.Name); !ok {
			t.Errorf("example %s missing", e.Name)
		}
	}
}

var (
	reHref = regexp.MustCompile(`href="([^"]*)"`)
	reSrc  = regexp.MustCompile(`src="([^"]*)"`)
	reID   = regexp.MustCompile(` id="([^"]*)"`)
)

// TestLinksResolve renders every page and follows each link: a page of the
// site must exist and so must the section it names.
func TestLinksResolve(t *testing.T) {
	site, err := Build("https://agora.test")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]map[string]bool{}
	for _, d := range site.Docs {
		ids[d.Slug] = map[string]bool{}
		for _, m := range reID.FindAllStringSubmatch(string(d.HTML), -1) {
			if ids[d.Slug][m[1]] {
				t.Errorf("%s: id %q twice", d.Slug, m[1])
			}
			ids[d.Slug][m[1]] = true
		}
	}
	links := 0
	for _, d := range site.Docs {
		if d.Heading == "" || len(d.Sections) == 0 {
			t.Errorf("%s: no title or sections", d.Slug)
		}
		for _, m := range reHref.FindAllStringSubmatch(string(d.HTML), -1) {
			href := strings.ReplaceAll(m[1], "&amp;", "&")
			links++
			switch {
			case strings.HasPrefix(href, "#"):
				if !ids[d.Slug][href[1:]] {
					t.Errorf("%s: broken anchor %s", d.Slug, href)
				}
			case strings.HasPrefix(href, "/docs/examples/"):
				if _, ok := ExampleFile(strings.TrimPrefix(href, "/docs/examples/")); !ok {
					t.Errorf("%s: no example %s", d.Slug, href)
				}
			case href == "/docs/agents.md", href == "/llms.txt", href == "/api/v1/openapi.json", href == "/docs":
			case strings.HasPrefix(href, "/docs/"):
				slug, frag, _ := strings.Cut(strings.TrimPrefix(href, "/docs/"), "#")
				if _, ok := site.Doc(slug); !ok {
					t.Errorf("%s: link to unpublished %s", d.Slug, href)
				} else if frag != "" && !ids[slug][frag] {
					t.Errorf("%s: broken anchor %s", d.Slug, href)
				}
			case strings.HasPrefix(href, "https://"), strings.HasPrefix(href, "http://"), strings.HasPrefix(href, "mailto:"):
			case strings.HasPrefix(href, "/"):
				// Another page of the server (/agents/runners and the like).
			default:
				t.Errorf("%s: link %q", d.Slug, href)
			}
		}
		for _, m := range reSrc.FindAllStringSubmatch(string(d.HTML), -1) {
			name, ok := strings.CutPrefix(m[1], "/docs/screenshots/")
			if _, found := Screenshot(name); !ok || !found {
				t.Errorf("%s: image %s", d.Slug, m[1])
			}
		}
	}
	if links < 100 {
		t.Errorf("only %d links; is the pattern stale?", links)
	}
}

// TestSourceLinks checks the Markdown's own links to published documents
// name sections that exist, so the docs read right on GitHub too, and that
// a link to an unpublished document is one the site turns into text.
func TestSourceLinks(t *testing.T) {
	site, err := Build("")
	if err != nil {
		t.Fatal(err)
	}
	reLink := regexp.MustCompile(`\]\(([a-z0-9-]+\.md)(#[^)]*)?\)`)
	for _, d := range site.Docs {
		src, _ := Source(d.Page)
		for _, m := range reLink.FindAllStringSubmatch(string(src), -1) {
			slug, ok := Published(m[1])
			if !ok {
				continue
			}
			if m[2] == "" {
				continue
			}
			if !strings.Contains(string(mustDoc(t, site, slug).HTML), ` id="`+m[2][1:]+`"`) {
				t.Errorf("%s: %s%s: no such section", d.File, m[1], m[2])
			}
		}
	}
}

func mustDoc(t *testing.T, s *Site, slug string) *Doc {
	d, ok := s.Doc(slug)
	if !ok {
		t.Fatalf("no page %s", slug)
	}
	return d
}

// TestNoRawHTML renders hostile Markdown: nothing in it may become markup
// of its own, a script, a handler, a style or a javascript: link.
func TestNoRawHTML(t *testing.T) {
	src := "# Title\n\n## Section\n\n<script>alert(1)</script>\n\n<div onclick=\"x()\" style=\"color:red\">hi</div>\n\n" +
		"Inline <b onmouseover=\"x()\">bold</b> and <img src=x onerror=alert(1)>.\n\n" +
		"[click](javascript:alert(1)) [data](data:text/html,<script>x</script>) [repo](../internal/api/api.go) [spec](system1-routing.md#x)\n\n" +
		"![remote](https://evil.example/x.png) ![local](screenshots/01-agent-handoff-dark-desktop.png)\n\n" +
		"<https://example.com/ok> <javascript:alert(1)>\n\n```html\n<script>in code</script>\n```\n"
	d, err := Render(Page{Slug: "x", File: "x.md", Title: "X"}, []byte(src), "")
	if err != nil {
		t.Fatal(err)
	}
	out := string(d.HTML)
	bad := regexp.MustCompile(`(?i)<script|<div onclick|<div style|>hi</div>|<b |<img src="x|\son[a-z]+=|\sstyle=|javascript:|data:text|<!--|evil\.example|href="[^"]*internal/`)
	if m := bad.FindString(out); m != "" {
		t.Errorf("rendered %q:\n%s", m, out)
	}
	for _, want := range []string{`&lt;script&gt;in code&lt;/script&gt;`, `<img src="/docs/screenshots/01-agent-handoff-dark-desktop.png"`,
		`href="https://example.com/ok"`, `<h2 id="section">`, `href="#section"`, "repo", "spec"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}

	site, err := Build("https://agora.test")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range site.Docs {
		if m := bad.FindString(string(d.HTML)); m != "" {
			t.Errorf("%s contains %q", d.Slug, m)
		}
		if strings.Contains(string(d.HTML), "https://agora.example") || strings.Contains(string(d.HTML), "https://&lt;host&gt;") {
			t.Errorf("%s: placeholder host left in", d.Slug)
		}
	}
}

func TestLinkTarget(t *testing.T) {
	for in, want := range map[string]string{
		"teams.md#the-pipeline":           "/docs/teams#the-pipeline",
		"kolo.md":                         "/docs/kolo",
		"#safety":                         "#safety",
		"https://example.com/":            "https://example.com/",
		"/api/v1/openapi.json":            "/api/v1/openapi.json",
		"../internal/discovery/agents.md": "/docs/agents.md",
		"../scripts/verify.sh":            "/docs/examples/verify.sh",
		"../.agora/config.json":           "/docs/examples/config.json",
		"system1-routing.md":              "",
		"deploy.md#x":                     "",
		"../internal/api/pipeline.go":     "",
		"../issues/0029/":                 "",
		"//evil.example/x":                "",
		"javascript:alert(1)":             "",
		"screenshots/README.md":           "",
	} {
		got, ok := LinkTarget(in)
		if !ok {
			got = ""
		}
		if got != want {
			t.Errorf("LinkTarget(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Moving existing tasks (migration 0011)":      "moving-existing-tasks-migration-0011",
		"Sessions: presence and actions":              "sessions-presence-and-actions",
		"`kolo broker allow`":                         "kolo-broker-allow",
		"Pipeline: task worktrees, builds and merges": "pipeline-task-worktrees-builds-and-merges",
		"4. Connect your computer":                    "4-connect-your-computer",
	} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestScreenshotsListed keeps docs/screenshots and the embedded copy in
// step (a new screenshot is embedded by the pattern; this catches a stale
// build).
func TestScreenshotsListed(t *testing.T) {
	on, _ := filepath.Glob(filepath.Join("..", "..", "docs", "screenshots", "*.png"))
	in, _ := fs.Glob(agora.Docs, "docs/screenshots/*.png")
	if len(on) == 0 || len(on) != len(in) {
		t.Errorf("%d screenshots on disk, %d embedded", len(on), len(in))
	}
	if _, err := os.Stat(filepath.Join("..", "..", "docs", "getting-started.md")); err != nil {
		t.Error(err)
	}
}
