package web

import (
	"bytes"
	"net/http"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/docsite"
)

// The documentation (issue 0054): docs/*.md from the explicit list in
// internal/docsite, rendered once at start and served to anyone, signed in
// or not, in the site frame with a table of contents. The agent guide
// (/docs/agents.md) and llms.txt are served by internal/discovery.

// docsNav is one entry of the table of contents.
type docsNav struct {
	Slug, Title string
	Current     bool
}

// docsData is what docs.html receives.
type docsData struct {
	Nav     []docsNav
	Doc     *docsite.Doc // nil on the index
	Index   []docsIndexRow
	Query   string
	Shown   int
	Version string
}

type docsIndexRow struct {
	Doc       *docsite.Doc
	PageWords string // the title and summary, lower-cased
	Sections  []docsSection
	Hidden    bool
}

type docsSection struct {
	docsite.Heading
	Words  string
	Hidden bool
}

func (u *UI) registerDocs(mux *http.ServeMux) {
	mux.HandleFunc("GET /docs", u.docsIndex)
	mux.HandleFunc("GET /docs/{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/docs", http.StatusMovedPermanently)
	})
	mux.HandleFunc("GET /docs/{page}", u.docsPage)
	mux.HandleFunc("GET /docs/screenshots/{file}", u.docsScreenshot)
	mux.HandleFunc("GET /docs/examples/{file}", u.docsExample)
	mux.HandleFunc("GET /help", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/docs", http.StatusFound)
	})
}

func (u *UI) docsNav(current string) []docsNav {
	nav := make([]docsNav, 0, len(u.docs.Docs))
	for _, d := range u.docs.Docs {
		nav = append(nav, docsNav{Slug: d.Slug, Title: d.Title, Current: d.Slug == current})
	}
	return nav
}

// docsIndex lists every page with its sections. ?q= keeps the pages and
// sections whose words include every word of the query (agora.js filters
// the same way as you type).
func (u *UI) docsIndex(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > 200 {
		q = q[:200]
	}
	words := strings.Fields(strings.ToLower(q))
	d := docsData{Nav: u.docsNav(""), Query: q, Version: u.cfg.Version}
	for _, doc := range u.docs.Docs {
		row := docsIndexRow{Doc: doc, PageWords: strings.ToLower(doc.Title + " " + doc.Summary + " " + doc.Heading)}
		pageHit := matchAll(row.PageWords, words)
		for _, s := range doc.Sections {
			if s.Level == 2 {
				w := strings.ToLower(s.Text)
				row.Sections = append(row.Sections, docsSection{Heading: s, Words: w, Hidden: !pageHit && !matchAll(w, words)})
			}
		}
		row.Hidden = len(words) > 0 && !matchAll(doc.Words, words)
		if !row.Hidden {
			d.Shown++
		}
		d.Index = append(d.Index, row)
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	u.render(w, r, http.StatusOK, "docs", &page{Title: "Documentation · Agora", Frame: "site", Wide: true, Data: d})
}

func matchAll(s string, words []string) bool {
	for _, w := range words {
		if !strings.Contains(s, w) {
			return false
		}
	}
	return true
}

func (u *UI) docsPage(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("page")
	if file, ok := strings.CutSuffix(slug, ".md"); ok {
		// A link written for the repository (teams.md) finds the page.
		if s, ok := docsite.Published(file + ".md"); ok {
			http.Redirect(w, r, "/docs/"+s, http.StatusMovedPermanently)
			return
		}
	}
	doc, ok := u.docs.Doc(slug)
	if !ok {
		u.notFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	u.render(w, r, http.StatusOK, "docs", &page{Title: doc.Heading + " · Agora docs", Frame: "site", Wide: true,
		Data: docsData{Nav: u.docsNav(slug), Doc: doc, Version: u.cfg.Version}})
}

func (u *UI) docsScreenshot(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	b, ok := docsite.Screenshot(name)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
}

func (u *UI) docsExample(w http.ResponseWriter, r *http.Request) {
	b, ok := docsite.ExampleFile(r.PathValue("file"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write(b)
}
