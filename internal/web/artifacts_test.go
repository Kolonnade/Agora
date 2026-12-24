package web

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
)

var frameSrc = regexp.MustCompile(`<iframe class="artifact-frame" src="([^"]+)"`)

// frameOf is the frame's content link on an artifact page.
func frameOf(t *testing.T, body string) string {
	t.Helper()
	m := frameSrc.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no frame: %s", clip(body))
	}
	return html.UnescapeString(m[1])
}

// newVersion publishes the next version of id as m through the API.
func (e *env) newVersion(m store.Member, id string, base int, page string) {
	e.t.Helper()
	if code := e.apiJSON("POST", "/api/v1/artifacts/"+id+"/versions", m, map[string]any{"base_version": base,
		"files": []any{map[string]any{"path": "index.html", "content": page}}}, nil); code != http.StatusOK {
		e.t.Fatalf("new version: %d", code)
	}
}

// TestArtifactViewer: /a/{id} is a viewer (0092): a bar with the title,
// who and when, Share, Open in a new tab and a menu (versions, files,
// Delete for the owner), and the artifact in a sandboxed frame. There is
// no editing in the web app. Links use the short id; the UUID moves to it.
func TestArtifactViewer(t *testing.T) {
	e := newEnv(t)
	id := e.newArtifact(e.alex, "Roadmap", "Q1 plans", nil)
	s := shortid.Of(id)
	page := "/a/" + s
	if len(s) != 22 {
		t.Fatalf("short id %q", s)
	}

	body := expect(t, e.get(page, e.alex), 200, "data-artifact-viewer", "data-viewer-bar", `<h1 class="viewer-name" title="Roadmap">Roadmap</h1>`,
		"by Alex Rivera · version 1 · updated", `sandbox="allow-scripts allow-forms allow-popups allow-modals"`,
		`aria-label="Open in a new tab"`, `href="`+page+`/full"`, "data-share", "Share “Roadmap”", "data-artifact-menu", "Version 1", "index.html", "Delete artifact",
		`href="`+testBase+page+`" data-copy-link`, `id="sidebar"`, "data-side-toggle", `aria-controls="sidebar"`, `aria-expanded="true"`)
	for _, gone := range []string{"allow-same-origin", "Publish", `enctype="multipart/form-data"`, `name="html"`, "/a/new"} {
		if strings.Contains(body, gone) {
			t.Errorf("the viewer has %q", gone)
		}
	}
	// The frame: its one-time ticket stands in for the session (0091).
	src := frameOf(t, body)
	if !strings.HasPrefix(src, page+"/c/") || !strings.Contains(src, "/index.html?ticket=") {
		t.Fatalf("frame src %s", src)
	}
	c := e.get(src, store.Member{})
	if c.Code != 200 || !strings.Contains(c.Body.String(), "<h1>Roadmap</h1>") || !strings.HasPrefix(c.Header().Get("Content-Security-Policy"), "sandbox allow-scripts") {
		t.Fatalf("content %d %v %q", c.Code, c.Header(), c.Body.String())
	}
	if c := e.get(src, store.Member{}); c.Code != 404 {
		t.Fatalf("a used frame link still opens: %d", c.Code)
	}

	// Open in a new tab: /a/{id}/full sends the tab to a fresh content
	// link, with a ticket for its first load; the viewer's session also
	// opens it (a reload); nobody else's does.
	w := e.get(page+"/full", e.alex)
	tab := w.Header().Get("Location")
	if w.Code != http.StatusFound || !strings.HasPrefix(tab, page+"/c/") || !strings.Contains(tab, "ticket=") {
		t.Fatalf("/full: %d %q", w.Code, tab)
	}
	expect(t, e.get(tab, store.Member{}), 200, "<h1>Roadmap</h1>")
	plain := tab[:strings.Index(tab, "?")]
	expect(t, e.get(plain, e.alex), 200, "<h1>Roadmap</h1>")
	// The same token where content was before 0092, /ac/, still works.
	expect(t, e.get("/ac/"+strings.TrimPrefix(plain, page+"/c/"), e.alex), 200, "<h1>Roadmap</h1>")
	// The viewer and /full are pages, not content: no sandbox policy.
	if csp := e.get(page, e.alex).Header().Get("Content-Security-Policy"); strings.Contains(csp, "sandbox") {
		t.Fatalf("the viewer page carries the content policy: %q", csp)
	}
	if c := e.get(plain, store.Member{}); c.Code != 404 {
		t.Fatalf("signed out, the tab link opens: %d", c.Code)
	}
	if c := e.get(plain, e.mina); c.Code != 404 {
		t.Fatalf("another member opens the viewer's tab link: %d", c.Code)
	}
	if w := e.get(page+"/full", e.mina); w.Code != 404 {
		t.Fatalf("/full for someone without access: %d", w.Code)
	}
	if w := e.get(page+"/full", store.Member{}); w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/auth/login") {
		t.Fatalf("/full signed out: %d %q", w.Code, w.Header().Get("Location"))
	}

	// The UUID form moves to the short link, query and all.
	w = e.get("/a/"+id+"?version=1", e.alex)
	if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != page+"?version=1" {
		t.Fatalf("uuid link: %d %q", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get("/a/not-an-id", e.alex), 404)

	// Nobody else sees it; signed out, it asks to sign in.
	expect(t, e.get(page, e.mina), 404)
	w = e.get(page, store.Member{})
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/auth/login?return_to="+url.QueryEscape(page) {
		t.Fatalf("signed out: %d %q", w.Code, w.Header().Get("Location"))
	}

	// Versions: an older one says so and links to the current one.
	e.newVersion(e.alex, id, 1, "<h1>Roadmap 2</h1>")
	expect(t, e.get(page, e.alex), 200, "version 2 ·", `href="/a/`+s+`?version=1"`)
	expect(t, e.get(page+"?version=1", e.alex), 200, "version 1 of 2", "data-artifact-current", `href="`+page+`/full?version=1"`)
	expect(t, e.get(page+"?version=9", e.alex), 404)

	// No editing in the web app: /a/new and the publish forms are gone.
	expect(t, e.get("/a/new", e.alex), 404)
	for _, p := range []string{"/a", page} {
		if w := e.post(p, e.alex, url.Values{"title": {"x"}, "html": {"<p>x</p>"}}); w.Code == http.StatusSeeOther || w.Code == http.StatusOK {
			t.Errorf("POST %s publishes: %d", p, w.Code)
		}
	}
	expect(t, e.get("/a", e.alex), 200, "To make one, ask an agent")
	if strings.Contains(e.get("/a", e.alex).Body.String(), "New artifact") {
		t.Error("/a still offers New artifact")
	}

	// The sidebar, once hidden, is drawn hidden.
	r := httptest.NewRequest("GET", testBase+page, nil)
	r.Header.Set("X-Test-Member", e.alex.ID)
	r.AddCookie(&http.Cookie{Name: sideCookie, Value: "hidden"})
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	expect(t, rec, 200, `class="shell is-side-hidden"`, `aria-expanded="false"`, "Show the sidebar")
}

var grantRow = regexp.MustCompile(`data-grant="([^"]+)"`)

// TestArtifactSharingPages shares and unshares from the Share panel on
// /a/{id}, whose controls only those who can share see (0076, 0092).
func TestArtifactSharingPages(t *testing.T) {
	e := newEnv(t)
	studio := e.createRoom(e.alex, "Studio")
	e.addMember(studio, e.alex, e.mina)
	id := e.newArtifact(e.alex, "Board", "", map[string]any{"room": studio})
	page := "/a/" + shortid.Of(id)
	body := expect(t, e.get(page, e.alex), 200, `id="access"`, "#"+studio, "everyone in the room", `name="member"`, "Editors can share it too", "General access", `name="share-with"`, "data-share-close",
		"Only people with access", "Anyone with the link", `value="0" checked`)
	if grantRow.FindStringSubmatch(body) == nil {
		t.Fatal("no grant row")
	}
	// Mina is in the room: she sees it, who owns it, and no controls.
	viewer := expect(t, e.get(page, e.mina), 200, "Board", "by Alex Rivera", "owns it. Only they can share it", "Copy link")
	if strings.Contains(viewer, `id="share-member"`) || strings.Contains(viewer, `action="`+page+`/public"`) || strings.Contains(viewer, "Delete artifact") {
		t.Fatal("a viewer sees the share controls or Delete")
	}
	expect(t, e.get(page, e.jonas), 404)
	// She can't share it, or make it public.
	expect(t, e.post(page+"/access", e.mina, url.Values{"member": {"@" + e.jonas.Handle}}), 422, "owner can share")
	expect(t, e.post(page+"/public", e.mina, url.Values{"public": {"1"}}), 422, "owner can make it public")

	// Alex shares with Jonas as editor; the panel opens again after.
	w := e.post(page+"/access", e.alex, url.Values{"member": {"@" + e.jonas.Handle}, "role": {"editor"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != page+"?share" {
		t.Fatalf("share: %d %q", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get(page+"?share", e.alex), 200, `data-share open`, "@"+e.jonas.Handle, "Editor")
	body = expect(t, e.get(page, e.jonas), 200, "Board")
	if strings.Contains(body, `id="share-member"`) {
		t.Fatal("an editor sees the share controls without editors_can_share")
	}
	expect(t, e.post(page+"/settings", e.alex, url.Values{"editors_can_share": {"on"}}), http.StatusSeeOther)
	expect(t, e.get(page, e.jonas), 200, `id="share-member"`)
	body = expect(t, e.get(page, e.alex), 200, "@"+e.jonas.Handle, "checked")
	expect(t, e.post(page+"/access", e.alex, url.Values{}), 422, "Choose a person or agent", "data-share open")
	expect(t, e.post(page+"/access", e.alex, url.Values{"member": {"@nobody"}}), 422, "no one has the handle", `value="@nobody"`)
	var jonasGrant string
	for _, m := range grantRow.FindAllStringSubmatch(body, -1) {
		if g, err := e.st.GetArtifactGrant(context.Background(), id, m[1]); err == nil && g.Member != nil && g.Member.ID == e.jonas.ID {
			jonasGrant = m[1]
		}
	}
	if jonasGrant == "" {
		t.Fatal("no row for jonas's grant")
	}
	expect(t, e.post(page+"/access/"+jonasGrant+"/remove", e.alex, url.Values{}), http.StatusSeeOther)
	expect(t, e.get(page, e.jonas), 404)
	// Another site can't change sharing.
	if w := e.req("POST", page+"/public", e.alex, url.Values{"public": {"1"}}, "https://evil.example"); w.Code != http.StatusForbidden {
		t.Fatalf("cross-site public: %d", w.Code)
	}

	// A new agent's form offers artifacts:share, unticked.
	expect(t, e.get("/agents/new", e.alex), 200, `value="artifacts:share">`, `value="artifacts:write" checked>`)
}

// TestArtifactPublicPages: "Anyone with the link" (0092). A public
// artifact opens for anyone, signed out too, with no app around it and
// content links for anyone; its card shows its title to anyone; it is
// still not listed or searchable; turning it off cuts every link at once;
// a deleted one is never public.
func TestArtifactPublicPages(t *testing.T) {
	e := newEnv(t)
	studio := e.createRoom(e.alex, "Studio")
	e.addMember(studio, e.alex, e.jonas)
	id := e.newArtifact(e.alex, "Wombat census", "Counted by hand", nil)
	page := "/a/" + shortid.Of(id)
	if code := e.apiJSON("POST", "/api/v1/rooms/"+studio+"/messages", e.alex, map[string]any{"body": "See " + testBase + page}, nil); code != http.StatusCreated {
		t.Fatalf("post: %d", code)
	}
	locked := `data-artifact-card="` + id + `" data-artifact-locked>`
	expect(t, e.get("/r/"+studio, e.jonas), 200, locked)

	// Alex makes it public from the Share panel.
	w := e.post(page+"/public", e.alex, url.Values{"public": {"1"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("make public: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get(page, e.alex), 200, `value="1" checked`)
	e.newVersion(e.alex, id, 1, "<h1>Wombat census 2</h1>")

	// Signed out: the bar and the artifact, nothing of the app.
	anon := expect(t, e.get(page, store.Member{}), 200, "data-artifact-viewer", "Wombat census", "data-artifact-unverified", "Content is user-generated and unverified.",
		`href="/auth/login?return_to=`+url.QueryEscape(page)+`" data-sign-in`, `class="app app-bare"`, `href="`+testBase+page+`" data-copy-link`, `href="`+page+`/full"`)
	for _, gone := range []string{`id="sidebar"`, "data-share", "data-artifact-menu", "data-side-toggle", "Delete artifact", "Alex Rivera", "/r/" + studio} {
		if strings.Contains(anon, gone) {
			t.Errorf("the signed-out page has %q", gone)
		}
	}
	src := frameOf(t, anon)
	if strings.Contains(src, "ticket=") {
		t.Fatalf("a public frame link carries a ticket: %s", src)
	}
	// Its content opens with no session, as a page and as a file, more
	// than once, sandboxed.
	for i := 0; i < 2; i++ {
		c := e.get(src, store.Member{})
		if c.Code != 200 || !strings.Contains(c.Body.String(), "Wombat census 2") || !strings.HasPrefix(c.Header().Get("Content-Security-Policy"), "sandbox allow-scripts") {
			t.Fatalf("public content %d %q %v", c.Code, c.Body.String(), c.Header())
		}
	}
	w = e.get(page+"/full", store.Member{})
	if w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), page+"/c/") {
		t.Fatalf("/full signed out: %d %q", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get(w.Header().Get("Location"), store.Member{}), 200, "Wombat census 2")
	// Only the current version, and nothing about its versions.
	expect(t, e.get(page+"?version=1", store.Member{}), 404)

	// Jonas, signed in with no grant: the app, read-only, no controls.
	jb := expect(t, e.get(page, e.jonas), 200, "Wombat census", `id="sidebar"`, "owns it. Only they can share it", "Anyone with the link can open it.")
	if strings.Contains(jb, `id="share-member"`) || strings.Contains(jb, "data-artifact-menu") || strings.Contains(jb, "Delete artifact") {
		t.Error("Jonas gets controls on a public artifact")
	}
	expect(t, e.get(page+"?version=1", e.jonas), 404)
	expect(t, e.post(page+"/public", e.jonas, url.Values{"public": {"0"}}), 404)
	// The card shows its title to anyone.
	expect(t, e.get("/r/"+studio, e.jonas), 200, `<span class="artifact-card-title">Wombat census</span>`)
	// Not a directory: not in his list or search, not in his API.
	if b := expect(t, e.get("/a", e.jonas), 200); strings.Contains(b, "Wombat") {
		t.Error("/a lists a public artifact for someone without a grant")
	}
	if b := expect(t, e.get("/search?q=wombat", e.jonas), 200); strings.Contains(b, "/a/") {
		t.Error("search finds a public artifact for someone without a grant")
	}
	if code := e.apiJSON("GET", "/api/v1/artifacts/"+id, e.jonas, nil, nil); code != http.StatusNotFound {
		t.Errorf("the API opens a public artifact without a grant: %d", code)
	}

	// Private again: every link stops at once.
	jsrc := frameOf(t, jb)
	expect(t, e.post(page+"/public", e.alex, url.Values{"public": {"0"}}), http.StatusSeeOther)
	for _, l := range []string{src, jsrc} {
		if c := e.get(l, store.Member{}); c.Code != 404 {
			t.Fatalf("a public link after private: %d", c.Code)
		}
	}
	if w := e.get(page, store.Member{}); w.Code != http.StatusFound {
		t.Fatalf("signed out after private: %d", w.Code)
	}
	expect(t, e.get(page, e.jonas), 404)
	expect(t, e.get("/r/"+studio, e.jonas), 200, locked)

	// Deleted: never public, even if it was.
	expect(t, e.post(page+"/public", e.alex, url.Values{"public": {"1"}}), http.StatusSeeOther)
	src = frameOf(t, expect(t, e.get(page, store.Member{}), 200))
	expect(t, e.post(page+"/delete", e.alex, url.Values{}), http.StatusSeeOther)
	if w := e.get(page, store.Member{}); w.Code != http.StatusFound {
		t.Fatalf("signed out, deleted: %d", w.Code)
	}
	if c := e.get(src, store.Member{}); c.Code != 404 {
		t.Fatalf("deleted public content: %d", c.Code)
	}
	expect(t, e.get(page, e.jonas), 404)
}
