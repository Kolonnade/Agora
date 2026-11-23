package web

import (
	"bytes"
	"context"
	"html"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

// postArtifactForm posts the publish form as m, with fields and files
// (name to content).
func (e *env) postArtifactForm(path string, m store.Member, fields map[string]string, files map[string]string, origin string) *httptest.ResponseRecorder {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	for name, content := range files {
		fw, _ := mw.CreateFormFile("files", name)
		_, _ = fw.Write([]byte(content))
	}
	_ = mw.Close()
	r := httptest.NewRequest("POST", testBase+path, &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("Origin", origin)
	r.Header.Set("X-Test-Member", m.ID)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

var frameSrc = regexp.MustCompile(`<iframe class="artifact-frame" src="([^"]+)"`)

// TestArtifactPages publishes an artifact from the web form, shows it in a
// sandboxed frame to its owner only, and publishes a new version (0075).
func TestArtifactPages(t *testing.T) {
	e := newEnv(t)
	expect(t, e.get("/a/new", e.alex), 200, `action="/a"`, `enctype="multipart/form-data"`, `name="html"`, `name="files"`, "Up to 50 files and 25 MB")

	// The form is refused from another site, and without a page.
	if w := e.postArtifactForm("/a", e.alex, map[string]string{"title": "x", "html": "<p>x</p>"}, nil, "https://evil.example"); w.Code != http.StatusForbidden {
		t.Fatalf("cross-site publish: %d", w.Code)
	}
	expect(t, e.postArtifactForm("/a", e.alex, map[string]string{"title": "Empty"}, nil, testBase), http.StatusUnprocessableEntity, "paste a page")

	w := e.postArtifactForm("/a", e.alex, map[string]string{"title": "Roadmap", "description": "Q1 plans", "html": `<link rel="stylesheet" href="style.css"><h1>Roadmap</h1>`},
		map[string]string{"style.css": "h1{color:red}"}, testBase)
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/a/") {
		t.Fatalf("publish: %d %q %s", w.Code, w.Header().Get("Location"), clip(w.Body.String()))
	}
	page := w.Header().Get("Location")

	body := expect(t, e.get(page, e.alex), 200, "Roadmap", "Q1 plans", "Version 1", `sandbox="allow-scripts allow-forms allow-popups allow-modals"`,
		"index.html", "style.css", "Publish version 2")
	if strings.Contains(body, "allow-same-origin") {
		t.Fatal("the frame allows same-origin")
	}
	m := frameSrc.FindStringSubmatch(body)
	if m == nil || !strings.HasPrefix(m[1], "/ac/") || !strings.Contains(m[1], "/index.html?ticket=") {
		t.Fatalf("frame src %v", m)
	}
	// The frame's first load: its one-time ticket stands in for the session
	// (a sandboxed frame sends no cookies), and the page is sandboxed.
	src := html.UnescapeString(m[1])
	c := e.get(src, store.Member{})
	if c.Code != 200 || !strings.Contains(c.Body.String(), "<h1>Roadmap</h1>") || !strings.HasPrefix(c.Header().Get("Content-Security-Policy"), "sandbox allow-scripts") {
		t.Fatalf("content %d %v %q", c.Code, c.Header(), c.Body.String())
	}
	// Used up: the same link, copied, opens nothing (0091).
	if c := e.get(src, store.Member{}); c.Code != 404 || strings.Contains(c.Body.String(), "Roadmap") {
		t.Fatalf("a used frame link still opens: %d", c.Code)
	}
	// Open on its own: the tab needs the viewer signed in, and only them.
	open := html.UnescapeString(regexp.MustCompile(`href="(/ac/[^"]+)" target="_blank"`).FindStringSubmatch(body)[1])
	if strings.Contains(open, "ticket=") {
		t.Fatalf("the tab link carries a ticket: %s", open)
	}
	expect(t, e.get(open, e.alex), 200, "<h1>Roadmap</h1>")
	if c := e.get(open, store.Member{}); c.Code != 404 {
		t.Fatalf("signed out, the tab link opens: %d", c.Code)
	}
	if c := e.get(open, e.mina); c.Code != 404 {
		t.Fatalf("another member opens the viewer's tab link: %d", c.Code)
	}

	// Nobody else sees the page, and the form refuses them.
	expect(t, e.get(page, e.mina), 404)
	expect(t, e.postArtifactForm(page, e.mina, map[string]string{"base_version": "1", "html": "mine"}, nil, testBase), 404)

	// A new version: the uploaded style.css replaces the old one; the page
	// is kept.
	w = e.postArtifactForm(page, e.alex, map[string]string{"base_version": "1", "title": "Roadmap", "description": "Q1 plans"}, map[string]string{"style.css": "h1{color:blue}"}, testBase)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("new version: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get(page, e.alex), 200, "Version 2", "Publish version 3", `?version=1">Version 1</a>`)
	expect(t, e.get(page+"?version=1", e.alex), 200, "This is version 1", "See the current version (2)")
	expect(t, e.get(page+"?version=9", e.alex), 404)

	// A stale form: someone published version 3 meanwhile.
	expect(t, e.postArtifactForm(page, e.alex, map[string]string{"base_version": "2", "title": "Roadmap 3"}, nil, testBase), http.StatusSeeOther)
	expect(t, e.postArtifactForm(page, e.alex, map[string]string{"base_version": "2", "html": "late"}, nil, testBase), http.StatusUnprocessableEntity,
		"Someone published a new version", "Publish version 4")
}

var grantRow = regexp.MustCompile(`data-grant="([^"]+)"`)

// TestArtifactSharingPages publishes in a room from /a/new, then shares
// and unshares from the Access card on /a/{id}, which only those who can
// share see (0076).
func TestArtifactSharingPages(t *testing.T) {
	e := newEnv(t)
	studio := e.createRoom(e.alex, "Studio")
	e.addMember(studio, e.alex, e.mina)
	expect(t, e.get("/a/new?room="+studio, e.alex), 200, `name="room"`, `#`+studio+`</option>`, " selected>#"+studio)

	w := e.postArtifactForm("/a", e.alex, map[string]string{"title": "Board", "html": "<h1>Board</h1>", "room": studio}, nil, testBase)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("publish in room: %d %s", w.Code, clip(w.Body.String()))
	}
	page := w.Header().Get("Location")
	body := expect(t, e.get(page, e.alex), 200, `id="access"`, "#"+studio, "everyone in the room", `name="member"`, "Editors can share it too")
	if grantRow.FindStringSubmatch(body) == nil {
		t.Fatal("no grant row")
	}
	// Mina is in the room: she sees it, with its owner, and no Access card.
	viewer := expect(t, e.get(page, e.mina), 200, "Board", "Alex Rivera")
	if strings.Contains(viewer, `id="access"`) || strings.Contains(viewer, "Publish version 2") {
		t.Fatal("a viewer sees the Access card or the publish form")
	}
	expect(t, e.get(page, e.jonas), 404)
	// She can't share it.
	expect(t, e.post(page+"/access", e.mina, url.Values{"member": {"@" + e.jonas.Handle}}), 422, "owner can share")

	// Alex shares with Jonas as editor, then removes it.
	expect(t, e.post(page+"/access", e.alex, url.Values{"member": {"@" + e.jonas.Handle}, "role": {"editor"}}), http.StatusSeeOther)
	body = expect(t, e.get(page, e.jonas), 200, "Publish version 2")
	if strings.Contains(body, `id="access"`) {
		t.Fatal("an editor sees the Access card without editors_can_share")
	}
	expect(t, e.post(page+"/settings", e.alex, url.Values{"editors_can_share": {"on"}}), http.StatusSeeOther)
	expect(t, e.get(page, e.jonas), 200, `id="access"`)
	body = expect(t, e.get(page, e.alex), 200, "@"+e.jonas.Handle, "checked")
	expect(t, e.post(page+"/access", e.alex, url.Values{}), 422, "Choose a person or agent")
	expect(t, e.post(page+"/access", e.alex, url.Values{"member": {"@nobody"}}), 422, "no one has the handle", `value="@nobody"`)
	var jonasGrant string
	for _, m := range grantRow.FindAllStringSubmatch(body, -1) {
		if g, err := e.st.GetArtifactGrant(context.Background(), strings.TrimPrefix(page, "/a/"), m[1]); err == nil && g.Member != nil && g.Member.ID == e.jonas.ID {
			jonasGrant = m[1]
		}
	}
	if jonasGrant == "" {
		t.Fatal("no row for jonas's grant")
	}
	expect(t, e.post(page+"/access/"+jonasGrant+"/remove", e.alex, url.Values{}), http.StatusSeeOther)
	expect(t, e.get(page, e.jonas), 404)

	// A new agent's form offers artifacts:share, unticked.
	expect(t, e.get("/agents/new", e.alex), 200, `value="artifacts:share">`, `value="artifacts:write" checked>`)
}
