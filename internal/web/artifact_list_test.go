package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
)

// newArtifact publishes an artifact as m through the API, with body's
// extra fields (room), and returns its id.
func (e *env) newArtifact(m store.Member, title, desc string, extra map[string]any) string {
	e.t.Helper()
	in := map[string]any{"title": title, "description": desc, "files": []any{map[string]any{"path": "index.html", "content": "<h1>" + title + "</h1>"}}}
	for k, v := range extra {
		in[k] = v
	}
	var out struct {
		Artifact store.Artifact `json:"artifact"`
	}
	if code := e.apiJSON("POST", "/api/v1/artifacts", m, in, &out); code != http.StatusCreated {
		e.t.Fatalf("create artifact %q: %d", title, code)
	}
	return out.Artifact.ID
}

func (e *env) shareArtifact(m store.Member, id string, with map[string]any) {
	e.t.Helper()
	with["role"] = "viewer"
	if code := e.apiJSON("POST", "/api/v1/artifacts/"+id+"/access", m, with, nil); code != http.StatusOK {
		e.t.Fatalf("share %s with %v: %d", id, with, code)
	}
}

// TestArtifactLinks: which /a/{id} links in a message become cards.
func TestArtifactLinks(t *testing.T) {
	const id1, id2 = "0b6f3c1e-6a43-4c55-9a43-7b1f0f1f9a01", "0b6f3c1e-6a43-4c55-9a43-7b1f0f1f9a02"
	o := "https://agora.example"
	for _, c := range []struct {
		body string
		want []string
	}{
		{"see /a/" + id1, []string{id1}},
		{"(/a/" + id1 + ") and " + o + "/a/" + id1 + "?version=2", []string{id1}},
		{o + "/a/" + strings.ToUpper(id2) + " then /a/" + id1, []string{id2, id1}},
		{"[the plan](" + o + "/a/" + id1 + ")", []string{id1}},
		{"https://elsewhere.example/a/" + id1, nil},
		{"elsewhere.example/a/" + id1, nil},
		{"/r/room/a/" + id1, nil},
		{"/a/" + id1 + "-more", nil},
		{"/a/" + id1 + "0", nil},
		{"/a/not-an-id /a/new", nil},
		{"/a/" + id1 + " /a/" + id2 + " /a/0b6f3c1e-6a43-4c55-9a43-7b1f0f1f9a03 /a/0b6f3c1e-6a43-4c55-9a43-7b1f0f1f9a04", []string{id1, id2, "0b6f3c1e-6a43-4c55-9a43-7b1f0f1f9a03"}},
	} {
		if got := artifactLinks(c.body, o); strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("%q: %v, want %v", c.body, got, c.want)
		}
	}
}

// TestArtifactCards: a message linking to an artifact shows a card with
// its title, description, owner and update time to those who can open it,
// and the same neutral "An artifact" card, with nothing about it, to
// everyone else, in the room page and in the live stream's partial (0078).
func TestArtifactCards(t *testing.T) {
	e := newEnv(t)
	studio := e.createRoom(e.alex, "Studio")
	e.addMember(studio, e.alex, e.mina)
	e.addMember(studio, e.alex, e.jonas)
	plan := e.newArtifact(e.alex, "Launch plan", "Dates and owners", nil)
	e.shareArtifact(e.alex, plan, map[string]any{"member": "@" + e.mina.Handle})
	const missing = "0b6f3c1e-6a43-4c55-9a43-7b1f0f1f9a99"
	var msg struct {
		Message store.Message `json:"message"`
	}
	if code := e.apiJSON("POST", "/api/v1/rooms/"+studio+"/messages", e.alex, map[string]any{
		"body": "Here it is: " + testBase + "/a/" + plan + " (also /a/" + plan + ") and /a/" + missing}, &msg); code != http.StatusCreated {
		t.Fatalf("post: %d", code)
	}

	owner := expect(t, e.get("/r/"+studio, e.alex), 200, `class="artifact-card" href="/a/`+shortid.Of(plan)+`" data-artifact-card="`+plan+`"`,
		`<span class="artifact-card-title">Launch plan</span>`, "Dates and owners", "Artifact · Alex Rivera · updated", "just now")
	if strings.Count(owner, `data-artifact-card="`+plan+`"`) != 1 {
		t.Error("the same artifact twice gets two cards")
	}
	// The link to an artifact that doesn't exist is the neutral card.
	lockedMissing := `data-artifact-card="` + missing + `" data-artifact-locked>`
	if !strings.Contains(owner, lockedMissing) {
		t.Error("no neutral card for a missing artifact")
	}
	// Mina has a grant: she sees it.
	expect(t, e.get("/r/"+studio, e.mina), 200, `<span class="artifact-card-title">Launch plan</span>`, "Dates and owners")
	// Jonas is in the room but can't open it: the neutral card, no title.
	for _, w := range []string{"/r/" + studio, "/r/" + studio + "/m/" + msg.Message.ID} {
		body := expect(t, e.get(w, e.jonas), 200, `data-artifact-card="`+plan+`" data-artifact-locked>`, "An artifact", "request access", lockedMissing)
		if strings.Contains(body, "Launch plan") || strings.Contains(body, "Dates and owners") || strings.Contains(body, `href="/a/`+shortid.Of(plan)+`" data-artifact-card`) {
			t.Errorf("%s leaks the artifact to someone without access", w)
		}
	}
	// The partial the live stream fetches is per viewer too.
	expect(t, e.get("/r/"+studio+"/m/"+msg.Message.ID, e.mina), 200, "Launch plan")
	// Once shared with the room, Jonas sees it.
	e.shareArtifact(e.alex, plan, map[string]any{"room": studio})
	expect(t, e.get("/r/"+studio, e.jonas), 200, `<span class="artifact-card-title">Launch plan</span>`)
}

// TestArtifactListPage: /a lists the artifacts the viewer can open, with
// the mine / shared / room / team filters and words (with in: and team:),
// and the sidebar links to it (0078).
func TestArtifactListPage(t *testing.T) {
	e := newEnv(t)
	studio := e.createRoom(e.alex, "Studio")
	e.addMember(studio, e.alex, e.mina)
	crew := e.createRoom(e.mina, "Crew")
	e.addMember(crew, e.mina, e.alex)
	var team struct {
		Team store.Team `json:"team"`
	}
	if code := e.apiJSON("POST", "/api/v1/teams", e.mina, map[string]any{"room": crew}, &team); code != http.StatusCreated {
		t.Fatalf("team: %d", code)
	}

	launch := e.newArtifact(e.alex, "Launch plan", "Dates and owners", map[string]any{"room": studio})
	budget := e.newArtifact(e.alex, "Budget sheet", "Costs per quarter", nil)
	notes := e.newArtifact(e.mina, "Mina's notes", "", nil)
	e.shareArtifact(e.mina, notes, map[string]any{"member": "@" + e.alex.Handle})
	chart := e.newArtifact(e.mina, "Org chart", "Who reports to whom", nil)
	e.shareArtifact(e.mina, chart, map[string]any{"team": team.Team.Slug})
	private := e.newArtifact(e.mina, "Private draft", "", nil)

	has := func(path string, m store.Member, want ...string) {
		t.Helper()
		body := expect(t, e.get(path, m), 200)
		all := map[string]string{launch: "Launch plan", budget: "Budget sheet", notes: "Mina&#39;s notes", chart: "Org chart", private: "Private draft"}
		in := map[string]bool{}
		for _, id := range want {
			in[id] = true
		}
		for id, title := range all {
			listed := strings.Contains(body, `data-artifact="`+id+`"`)
			if listed != in[id] {
				t.Errorf("%s as %s: %s listed %v, want %v", path, m.Handle, title, listed, in[id])
			}
			if !in[id] && strings.Contains(body, title) {
				t.Errorf("%s as %s: shows %q", path, m.Handle, title)
			}
		}
	}
	body := expect(t, e.get("/a", e.alex), 200, `href="/a" aria-current="page" data-side-artifacts`, `name="room"`, `name="team"`, "#"+studio+"</option>", team.Team.Name+"</option>",
		"Dates and owners", "Yours", "Mina Okafor", `<span class="tag">viewer</span>`, `<span class="tag">owner</span>`)
	if !strings.Contains(body, `aria-current="page">All</a>`) {
		t.Error("All is not the current tab")
	}
	has("/a", e.alex, launch, budget, notes, chart)
	has("/a?show=mine", e.alex, launch, budget)
	has("/a?show=shared", e.alex, notes, chart)
	has("/a?room="+studio, e.alex, launch)
	has("/a?team="+team.Team.Slug, e.alex, chart)
	has("/a?show=mine&team="+team.Team.Slug, e.alex)
	has("/a?q=budget", e.alex, budget)
	has("/a?q=quarter", e.alex, budget)
	has("/a?q="+url.QueryEscape("in:#"+studio), e.alex, launch)
	has("/a?q="+url.QueryEscape("team:"+team.Team.Slug+" reports"), e.alex, chart)
	has("/a?q="+url.QueryEscape("plan in:#"+studio), e.alex, launch)
	has("/a?q=nothingmatches", e.alex)
	expect(t, e.get("/a?q=nothingmatches", e.alex), 200, "No artifacts match")
	expect(t, e.get("/a?q=is:banana", e.alex), http.StatusUnprocessableEntity, "is:banana is not a kind")

	// Mina: hers, and Alex's launch plan through the room.
	has("/a", e.mina, launch, notes, chart, private)
	has("/a?show=shared", e.mina, launch)
	// Jonas: nothing, and a room he isn't in matches nothing.
	has("/a", e.jonas)
	expect(t, e.get("/a", e.jonas), 200, "No artifacts yet")
	has("/a?room="+studio, e.jonas)
	// Alex can't use a room filter to see Mina's private draft, or a team
	// filter on a team he isn't on.
	has("/a?room="+crew, e.alex)

	// The sidebar links to it from every app page.
	expect(t, e.get("/r/"+studio, e.alex), 200, `href="/a" data-side-artifacts`)
}

// TestArtifactSearchPage: the search page finds artifacts by title and
// description, opens them at their page, and in:#room keeps those shared
// with the room (0078).
func TestArtifactSearchPage(t *testing.T) {
	e := newEnv(t)
	studio := e.createRoom(e.alex, "Studio")
	launch := e.newArtifact(e.alex, "Capybara launch", "Dates and owners", map[string]any{"room": studio})
	other := e.newArtifact(e.alex, "Capybara budget", "", nil)

	body := expect(t, e.get("/search?q=capybara", e.alex), 200, `href="/a/`+shortid.Of(launch)+`"`, `href="/a/`+shortid.Of(other)+`"`, "search-kind-artifact", ">Artifact<", "Artifacts</a>")
	if strings.Contains(body, `<span class="mono">#</span>`) {
		t.Error("an artifact in no room shows an empty room")
	}
	body = expect(t, e.get("/search?q="+url.QueryEscape("capybara in:#"+studio), e.alex), 200, `href="/a/`+shortid.Of(launch)+`"`)
	if strings.Contains(body, `href="/a/`+shortid.Of(other)+`"`) {
		t.Error("in:#room finds an artifact not shared with it")
	}
	expect(t, e.get("/search?q=owners&kind=artifact", e.alex), 200, `href="/a/`+shortid.Of(launch)+`"`)
	if body := expect(t, e.get("/search?q=capybara", e.jonas), 200); strings.Contains(body, "/a/") {
		t.Error("someone without access finds the artifacts")
	}
}
