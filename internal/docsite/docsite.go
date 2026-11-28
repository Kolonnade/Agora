// Package docsite renders Agora's user-facing documentation for the website
// (issue 0054). The Markdown in docs/ is the only source: the server embeds
// the files on Pages (see the repository's embed.go) and renders them once,
// at start, so each page always matches the server it is on.
//
// Rendering is goldmark with raw HTML dropped, plus Agora's own rules:
// headings get GitHub-style ids and a link to themselves; links between
// published docs (teams.md#the-pipeline) become /docs/teams#the-pipeline;
// links to anything else in the repository (unpublished docs, source files,
// issues) become plain text, since the repository is private; images are
// shown only from docs/screenshots. Nothing in a document can add a script,
// a style or an event handler.
package docsite

import (
	"bytes"
	"fmt"
	"html"
	"html/template"
	"io/fs"
	"net/url"
	"path"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	agora "github.com/Kolonnade/Agora"
)

// Page is one published document.
type Page struct {
	Slug    string // its address: /docs/<slug>
	File    string // the Markdown file in docs/
	Title   string // the name in the table of contents
	Summary string // one line for the index
}

// Pages are the published documents, in the order the table of contents
// lists them. Nothing else in docs/ is served.
var Pages = []Page{
	{"getting-started", "getting-started.md", "Getting started",
		"What Agora is, signing in, rooms and threads, adding an agent, connecting your computer and your first task."},
	{"kolo", "kolo.md", "Using kolo",
		"The command-line tool: install it, store a key, and read, post, run tasks, the daemon and the runner."},
	{"hosted-agents", "hosted-agents.md", "Hosted agents",
		"Agents as members: their settings, what wakes them, what a run is given, profiles and activity."},
	{"remote-agents", "remote-agents.md", "Bring your own agents",
		"Running your agents on your own computer: setting it up, what it sees, and how your subscription is protected."},
	{"standard-teams", "standard-teams.md", "Standard teams",
		"Ready-made teams your setup agent builds: the personal team for everyday life and the coding team, with their agents, models and profiles."},
	{"teams", "teams.md", "Teams, tasks and the pipeline",
		"Teams own tasks. The lead, work rooms, retiring and archiving rooms, the team instruction and the pipeline."},
	{"pipeline-setup", "pipeline-setup.md", "Pipeline setup",
		"Six steps from a repository to a team that builds, reviews and merges its issues, with a worked example."},
	{"broker", "broker.md", "The broker and tool presets",
		"Letting sandboxed agents use package managers, credentialed CLIs and a repository's approved scripts."},
	{"api", "api.md", "The API and MCP",
		"REST and MCP, public and with a key, and how to connect Claude Code, Codex and OpenCode."},
	{"notifications", "notifications.md", "Notifications",
		"The feed, push notifications, the evening email, muting rooms and the settings behind them."},
	{"invites", "invites.md", "Invites",
		"Sign-up and room invites: who can make them, what the invited person does, and the limits."},
	{"configuration", "configuration.md", "Configuration",
		"For people running a server: every setting, sign-in, storage, Web Push and local development."},
}

// Examples are the repository files the pipeline setup guide shows as a
// worked example, served as plain text at /docs/examples/<name>.
var Examples = []Example{
	{"verify.sh", "scripts/verify.sh"},
	{"config.json", ".agora/config.json"},
}

// Example is one example file: Name is its address, File its path in the
// repository.
type Example struct{ Name, File string }

// Heading is a section of a document, for "On this page".
type Heading struct {
	Level int
	ID    string
	Text  string
}

// Doc is a rendered page.
type Doc struct {
	Page
	Heading  string // the document's own title (its # heading)
	HTML     template.HTML
	Sections []Heading // its ## and ### headings
	// Words is the lower-cased text the index's filter matches: the title,
	// summary and section headings.
	Words string
}

// Site is every published page, rendered.
type Site struct {
	Docs   []*Doc
	bySlug map[string]*Doc
}

// Doc returns the published page with that slug.
func (s *Site) Doc(slug string) (*Doc, bool) {
	d, ok := s.bySlug[slug]
	return d, ok
}

// Published reports whether a docs/ file name (kolo.md) is on the list,
// and its slug.
func Published(file string) (string, bool) {
	for _, p := range Pages {
		if p.File == file {
			return p.Slug, true
		}
	}
	return "", false
}

// Source returns a published page's Markdown.
func Source(p Page) ([]byte, error) { return fs.ReadFile(agora.Docs, "docs/"+p.File) }

// Screenshot returns an image from docs/screenshots.
func Screenshot(name string) ([]byte, bool) {
	if name == "" || strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, ".") || path.Ext(name) != ".png" {
		return nil, false
	}
	b, err := fs.ReadFile(agora.Docs, "docs/screenshots/"+name)
	return b, err == nil
}

// ExampleFile returns an example's bytes.
func ExampleFile(name string) ([]byte, bool) {
	for _, e := range Examples {
		if e.Name == name {
			b, err := fs.ReadFile(agora.Docs, e.File)
			return b, err == nil
		}
	}
	return nil, false
}

// Build renders every page. base is the server's public origin: the
// placeholders https://<host> and https://agora.example in the documents
// become it, so commands can be copied as they are.
func Build(base string) (*Site, error) {
	base = strings.TrimRight(base, "/")
	s := &Site{bySlug: map[string]*Doc{}}
	for _, p := range Pages {
		src, err := Source(p)
		if err != nil {
			return nil, fmt.Errorf("docsite: %s: %w", p.File, err)
		}
		d, err := Render(p, src, base)
		if err != nil {
			return nil, err
		}
		s.Docs = append(s.Docs, d)
		s.bySlug[p.Slug] = d
	}
	return s, nil
}

var md = goldmark.New(
	goldmark.WithExtensions(
		extension.NewTable(extension.WithTableCellAlignMethod(extension.TableCellAlignNone)),
		extension.Strikethrough,
		extension.Linkify,
	),
	goldmark.WithParserOptions(parser.WithAutoHeadingID()),
	goldmark.WithRendererOptions(
		renderer.WithNodeRenderers(util.Prioritized(&headingRenderer{}, 100)),
	),
)

// Render renders one document.
func Render(p Page, src []byte, base string) (*Doc, error) {
	if base != "" {
		src = bytes.ReplaceAll(src, []byte("https://<host>"), []byte(base))
		src = bytes.ReplaceAll(src, []byte("https://agora.example"), []byte(base))
	}
	ctx := parser.NewContext(parser.WithIDs(newIDs()))
	doc := md.Parser().Parse(text.NewReader(src), parser.WithContext(ctx))
	d := &Doc{Page: p}
	if err := rewrite(doc, src, d); err != nil {
		return nil, fmt.Errorf("docsite: %s: %w", p.File, err)
	}
	var buf bytes.Buffer
	if err := md.Renderer().Render(&buf, src, doc); err != nil {
		return nil, fmt.Errorf("docsite: %s: %w", p.File, err)
	}
	out := buf.String()
	// Wide tables scroll inside their own box on a phone.
	out = strings.ReplaceAll(out, "<table>", `<div class="doc-table"><table>`)
	out = strings.ReplaceAll(out, "</table>", "</table></div>")
	d.HTML = template.HTML(out)
	if d.Heading == "" {
		d.Heading = p.Title
	}
	words := []string{p.Title, p.Summary, d.Heading}
	for _, h := range d.Sections {
		words = append(words, h.Text)
	}
	d.Words = strings.ToLower(strings.Join(words, " "))
	return d, nil
}

// rewrite applies the site's rules to the parsed document: it drops raw
// HTML, rewrites or unlinks links and images, and collects the headings.
func rewrite(doc ast.Node, src []byte, d *Doc) error {
	var drop, unwrap []ast.Node
	var images []*ast.Image
	err := ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.HTMLBlock, *ast.RawHTML:
			drop = append(drop, n)
			return ast.WalkSkipChildren, nil
		case *ast.Heading:
			t := plainText(n, src)
			if n.Level == 1 && d.Heading == "" {
				d.Heading = t
			} else if n.Level == 2 || n.Level == 3 {
				id, _ := n.AttributeString("id")
				b, _ := id.([]byte)
				d.Sections = append(d.Sections, Heading{Level: n.Level, ID: string(b), Text: t})
			}
		case *ast.Link:
			dest, ok := LinkTarget(string(n.Destination))
			if !ok {
				unwrap = append(unwrap, n)
				return ast.WalkContinue, nil
			}
			n.Destination = []byte(dest)
		case *ast.AutoLink:
			if n.AutoLinkType == ast.AutoLinkURL {
				u := strings.ToLower(string(n.URL(src)))
				if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "www.") {
					drop = append(drop, n)
				}
			}
		case *ast.Image:
			images = append(images, n)
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	if err != nil {
		return err
	}
	for _, n := range drop {
		if p := n.Parent(); p != nil {
			p.RemoveChild(p, n)
		}
	}
	for _, n := range unwrap {
		replaceWithChildren(n)
	}
	for _, img := range images {
		dest := string(img.Destination)
		if name, ok := strings.CutPrefix(dest, "screenshots/"); ok {
			if _, ok := Screenshot(name); ok {
				img.Destination = []byte("/docs/screenshots/" + name)
				continue
			}
		}
		// Not a screenshot: keep the words, not the picture.
		alt := ast.NewString([]byte(plainText(img, src)))
		img.Parent().ReplaceChild(img.Parent(), img, alt)
	}
	return nil
}

// LinkTarget says where a link in a document goes on the site, or false
// when it must become plain text: a link to the web, to another page of
// this site, to a section, or to a published document stays a link; one to
// an unpublished document or a file of the (private) repository does not.
func LinkTarget(dest string) (string, bool) {
	if dest == "" {
		return "", false
	}
	if strings.HasPrefix(dest, "#") {
		return dest, true
	}
	if strings.HasPrefix(dest, "/") && !strings.HasPrefix(dest, "//") {
		return dest, true
	}
	u, err := url.Parse(dest)
	if err != nil {
		return "", false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "mailto":
		return dest, true
	case "":
	default:
		return "", false
	}
	if u.Path == "" {
		return "", false
	}
	// The path in the repository: links are relative to docs/.
	p := path.Join("docs", u.Path)
	frag := ""
	if u.Fragment != "" {
		frag = "#" + u.Fragment
	}
	if p == "internal/discovery/agents.md" {
		return "/docs/agents.md" + frag, true
	}
	for _, e := range Examples {
		if p == e.File {
			return "/docs/examples/" + e.Name, true
		}
	}
	file, ok := strings.CutPrefix(p, "docs/")
	if !ok || strings.Contains(file, "/") {
		return "", false
	}
	slug, ok := Published(file)
	if !ok {
		return "", false
	}
	return "/docs/" + slug + frag, true
}

func replaceWithChildren(n ast.Node) {
	parent := n.Parent()
	if parent == nil {
		return
	}
	for c := n.FirstChild(); c != nil; {
		next := c.NextSibling()
		parent.InsertBefore(parent, n, c)
		c = next
	}
	parent.RemoveChild(parent, n)
}

// plainText is a node's text without its markup.
func plainText(n ast.Node, src []byte) string {
	var b strings.Builder
	var walk func(ast.Node)
	walk = func(n ast.Node) {
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			switch c := c.(type) {
			case *ast.Text:
				b.Write(c.Segment.Value(src))
				if c.SoftLineBreak() || c.HardLineBreak() {
					b.WriteByte(' ')
				}
			case *ast.String:
				b.Write(c.Value)
			case *ast.AutoLink:
				b.Write(c.Label(src))
			default:
				walk(c)
			}
		}
	}
	walk(n)
	return strings.TrimSpace(b.String())
}

// Slug is GitHub's heading id: lower case, letters, digits, spaces, - and _
// kept, spaces turned into -. Links in the documents are written for
// GitHub's ids, so the site uses the same.
func Slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
	}
	return b.String()
}

// ids makes heading ids from the heading's text, as GitHub does, numbering
// repeats (-1, -2).
type ids struct{ seen map[string]bool }

func newIDs() *ids { return &ids{seen: map[string]bool{}} }

func (s *ids) Generate(value []byte, kind ast.NodeKind) []byte {
	base := Slug(stripInline(string(value)))
	if base == "" {
		base = "section"
	}
	id := base
	for i := 1; s.seen[id]; i++ {
		id = fmt.Sprintf("%s-%d", base, i)
	}
	s.seen[id] = true
	return []byte(id)
}

func (s *ids) Put(value []byte) { s.seen[string(value)] = true }

// stripInline drops the inline markup GitHub leaves out of an id: the
// destination of [text](dest), so only the text is left.
func stripInline(s string) string {
	for {
		i := strings.Index(s, "](")
		if i < 0 {
			return s
		}
		j := strings.IndexByte(s[i:], ')')
		if j < 0 {
			return s
		}
		s = s[:i] + s[i+j+1:]
	}
}

// headingRenderer writes a heading with its id and a link to itself.
type headingRenderer struct{}

func (r *headingRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindHeading, r.render)
}

func (r *headingRenderer) render(w util.BufWriter, src []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	n := node.(*ast.Heading)
	id := ""
	if v, ok := n.AttributeString("id"); ok {
		if b, ok := v.([]byte); ok {
			id = string(b)
		}
	}
	if entering {
		fmt.Fprintf(w, "<h%d", n.Level)
		if id != "" {
			fmt.Fprintf(w, ` id="%s"`, html.EscapeString(id))
		}
		_ = w.WriteByte('>')
		return ast.WalkContinue, nil
	}
	if id != "" && n.Level > 1 {
		t := html.EscapeString(plainText(n, src))
		fmt.Fprintf(w, `<a class="doc-anchor" href="#%s" aria-label="Link to %s" title="Link to this section">#</a>`, html.EscapeString(id), t)
	}
	fmt.Fprintf(w, "</h%d>\n", n.Level)
	return ast.WalkContinue, nil
}
