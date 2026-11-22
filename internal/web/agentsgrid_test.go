package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// The Agents page's list and grid views (0039): the toggle, the cards, the
// pref saved by the no-JavaScript links, and both sections following it.
func TestAgentsGridView(t *testing.T) {
	e := newEnvWith(t, envOpts{AllowShared: true})
	ctx := context.Background()
	for _, a := range []struct{ owner, name, handle, role string }{
		{"alex", "Elliot", "elliot", "Top engineer: code, bugs, tests, builds, architecture and security reviews, and a very long role that has to be cut off"},
		{"mina", "Quill", "quill", ""},
	} {
		m := e.alex
		form := url.Values{"name": {a.name}, "handle": {a.handle}, "role": {a.role}, "runtime": {"claude"}, "access": {"chat"}, "scopes": {"rooms:read"}}
		if a.owner == "mina" {
			m = e.mina
			form.Set("shared", "1")
		}
		if w := e.post("/agents", m, form); w.Code != http.StatusSeeOther {
			t.Fatalf("create %s: %d %s", a.handle, w.Code, clip(w.Body.String()))
		}
	}

	// List by default; the grid is rendered too, hidden, so the toggle can
	// switch in place.
	body := expect(t, e.get("/agents", e.alex), 200,
		`data-agents-views data-view="list"`,
		`<a class="icon-btn" href="/agents?view=list" data-agents-view="list" aria-label="List view" title="List view" aria-current="true">`,
		`<a class="icon-btn" href="/agents?view=grid" data-agents-view="grid" aria-label="Grid view" title="Grid view">`,
		`<ul class="rows agents-list">`, `<ul class="agent-grid">`,
		`<a class="agent-card" href="/agents/elliot" aria-label="Elliot, @elliot, runner offline, active">`,
		`<span class="avatar avatar-xl avatar-agent" aria-hidden="true">E</span>`,
		`<span class="agent-card-handle">@elliot</span>`, `<span class="agent-card-role">Top engineer:`,
		// Shared with you follows the same view.
		`aria-label="Quill, @quill, runner offline, active, shared, owned by @mina"`)
	if n := strings.Count(body, `class="agent-grid"`); n != 2 {
		t.Errorf("%d grids, want one per section", n)
	}

	// The no-JavaScript toggle saves the pref and comes back.
	w := e.get("/agents?view=grid", e.alex)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/agents" {
		t.Fatalf("toggle: %d %s", w.Code, w.Header().Get("Location"))
	}
	if p, _ := e.st.Prefs(ctx, e.alex.ID); p.AgentsView != "grid" {
		t.Fatalf("pref not saved: %+v", p)
	}
	expect(t, e.get("/agents", e.alex), 200, `data-agents-views data-view="grid"`,
		`data-agents-view="grid" aria-label="Grid view" title="Grid view" aria-current="true">`)
	// It is per person.
	expect(t, e.get("/agents", e.mina), 200, `data-agents-views data-view="list"`)
	// A bad value is ignored.
	expect(t, e.get("/agents?view=cards", e.alex), 200, `data-view="grid"`)
	if w := e.get("/agents?view=list", e.alex); w.Code != http.StatusSeeOther {
		t.Fatalf("back to list: %d", w.Code)
	}
	expect(t, e.get("/agents", e.alex), 200, `data-view="list"`)

	// It is on the profile's settings list too, like the other prefs.
	if p, _ := e.st.Prefs(ctx, e.mina.ID); p.AgentsView != "list" {
		t.Errorf("mina's pref %+v", p)
	}
}
