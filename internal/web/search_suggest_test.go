package web

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

// The search box's suggestions (0070): the people and agents in the
// viewer's rooms and the viewer's teams, for the signed-in session.
func TestSearchSuggest(t *testing.T) {
	e := newEnv(t)
	core := e.createRoom(e.alex, "core")
	e.addMember(core, e.alex, e.mina)
	e.createRoom(e.jonas, "secret")
	if w := e.post("/r/"+core+"/team", e.alex, url.Values{"action": {"create"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("team: %d", w.Code)
	}
	teams, err := e.st.TeamsFor(context.Background(), e.alex.ID)
	if err != nil || len(teams) != 1 {
		t.Fatalf("teams: %v %d", err, len(teams))
	}

	type data struct {
		People []struct {
			Handle, Name string
			Agent        bool
		}
		Teams []struct{ Slug, Name string }
	}
	read := func(m store.Member) data {
		t.Helper()
		w := e.get("/search/suggest", m)
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("suggest: %d %s", w.Code, clip(w.Body.String()))
		}
		var d data
		if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
			t.Fatalf("json: %v", err)
		}
		return d
	}
	handles := func(d data) string {
		var hs []string
		for _, p := range d.People {
			hs = append(hs, p.Handle)
		}
		return strings.Join(hs, ",")
	}
	d := read(e.alex)
	if h := handles(d); !strings.Contains(h, e.alex.Handle) || !strings.Contains(h, e.mina.Handle) || strings.Contains(h, e.jonas.Handle) {
		t.Errorf("alex's people: %s", h)
	}
	if len(d.Teams) != 1 || d.Teams[0].Slug != teams[0].Slug || d.Teams[0].Name != teams[0].Name {
		t.Errorf("alex's teams: %+v", d.Teams)
	}
	d = read(e.jonas)
	if h := handles(d); h != e.jonas.Handle || len(d.Teams) != 0 {
		t.Errorf("jonas: %s %+v", h, d.Teams)
	}
	if w := e.get("/search/suggest", store.Member{}); w.Code == http.StatusOK {
		t.Errorf("signed out: %d", w.Code)
	}
}

// Just "#slug" in the search box goes to the room when exactly one of the
// viewer's rooms is that slug (0070).
func TestSearchHashJumpsToRoom(t *testing.T) {
	e := newEnv(t)
	netw := e.createRoom(e.alex, "Networking")
	e.createRoom(e.alex, "Network Ops")
	secret := e.createRoom(e.jonas, "Secret")

	w := e.get("/search?q="+url.QueryEscape("#"+netw), e.alex)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/"+netw {
		t.Fatalf("#%s: %d %q", netw, w.Code, w.Header().Get("Location"))
	}
	// Also from a room (here=) and in another case.
	if w := e.get("/search?here=x&q="+url.QueryEscape(" #NETWORKING "), e.alex); w.Code != http.StatusSeeOther {
		t.Errorf("#NETWORKING: %d", w.Code)
	}
	for _, q := range []string{"/search?q=" + url.QueryEscape("#netw"), "/search?q=" + url.QueryEscape("#"+netw+" coffee"),
		"/search?in=" + netw + "&q=" + url.QueryEscape("#"+netw), "/search?q=" + url.QueryEscape("#"+secret)} {
		if w := e.get(q, e.alex); w.Code == http.StatusSeeOther {
			t.Errorf("%s redirected to %s", q, w.Header().Get("Location"))
		}
	}
}

// The results page shows the active filters as chips that remove them,
// offers "Only this room" and "Only this team", and old scope= URLs still
// work (0070).
func TestSearchChips(t *testing.T) {
	e := newEnv(t)
	core := e.createRoom(e.alex, "core")
	e.addMember(core, e.alex, e.mina)
	other := e.createRoom(e.alex, "other")
	if w := e.post("/r/"+core+"/team", e.alex, url.Values{"action": {"create"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("team: %d", w.Code)
	}
	teams, _ := e.st.TeamsFor(context.Background(), e.alex.ID)
	team := teams[0]
	var root store.Message
	post := func(room string, m store.Member, body, thread string) {
		t.Helper()
		var res struct {
			Message store.Message `json:"message"`
		}
		in := map[string]any{"body": body}
		if thread != "" {
			in["thread_id"] = thread
		}
		if code := e.apiJSON("POST", "/api/v1/rooms/"+room+"/messages", m, in, &res); code != http.StatusCreated {
			t.Fatalf("post %q: %d", body, code)
		}
		if thread == "" {
			root = res.Message
		}
	}
	post(core, e.alex, "capybara plan", "")
	post(core, e.mina, "capybara reply", root.ID)
	post(other, e.alex, "capybara elsewhere", "")
	hits := func(body string) int { return strings.Count(body, `class="search-hit"`) }
	href := func(s string) string { return `href="` + strings.ReplaceAll(html.EscapeString(s), "+", "&#43;") + `"` }

	// Typed filters become chips; each removes only itself.
	body := expect(t, e.get("/search?q="+url.QueryEscape("capy in:core from:"+e.mina.Handle+" is:reply"), e.alex), 200,
		`class="search-chip"`, "In #core", "From @"+e.mina.Handle, "Only replies",
		href("/search?q="+url.QueryEscape("capy from:"+e.mina.Handle+" is:reply")),
		href("/search?q="+url.QueryEscape("capy in:core is:reply")),
		href("/search?q="+url.QueryEscape("capy in:core from:"+e.mina.Handle)))
	if hits(body) != 1 {
		t.Errorf("filtered: %d hits", hits(body))
	}
	// Chosen filters too, and the room facet follows a typed in:.
	body = expect(t, e.get("/search?q=capy&kind=reply&has=file", e.alex), 200, "Only replies", "With files",
		href("/search?has=file&q=capy"), href("/search?kind=reply&q=capy"))
	if hits(body) != 0 {
		t.Errorf("has:file: %d hits", hits(body))
	}
	if body := e.get("/search?q="+url.QueryEscape("capy in:other"), e.alex).Body.String(); !strings.Contains(body, `<a class="search-room" href="/search?in=core&amp;q=capy">`) {
		t.Errorf("room facet keeps the typed in: %s", clip(body))
	}
	// A quoted value.
	if body := e.get("/search?q="+url.QueryEscape(`capy in:"core"`), e.alex).Body.String(); hits(body) != 2 {
		t.Errorf(`in:"core": %d hits`, hits(body))
	}
	// No filters, no chips.
	if body := e.get("/search?q=capy", e.alex).Body.String(); strings.Contains(body, `class="search-chip"`) || hits(body) != 3 {
		t.Errorf("plain: %d hits", hits(body))
	}

	// Searched from a room: offer that room and its team.
	expect(t, e.get("/search?q=capy&here="+core, e.alex), 200, "Only #core", "Only team "+team.Name,
		href("/search?here=core&in=core&q=capy"), href("/search?here=core&q=capy&team="+team.Slug))
	body = e.get("/search?here="+core+"&q="+url.QueryEscape("capy in:core"), e.alex).Body.String()
	if strings.Contains(body, "Only #core") {
		t.Errorf("Only #core offered with in:core")
	}
	// A room the viewer is not in is not offered.
	if body := e.get("/search?q=capy&here=nowhere", e.alex).Body.String(); strings.Contains(body, `class="search-narrow"`) {
		t.Errorf("here=nowhere offered")
	}

	// Old scope= URLs, from the removed dropdown.
	expect(t, e.get("/search?q=capy&scope=room:"+core, e.alex), 200, "In #core")
	body = expect(t, e.get("/search?q=capy&scope=team:"+team.Slug, e.alex), 200, "Team "+team.Name)
	if hits(body) != 2 {
		t.Errorf("scope=team: %d hits", hits(body))
	}
}
