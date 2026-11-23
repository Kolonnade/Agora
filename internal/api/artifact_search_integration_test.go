package api_test

import (
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestArtifactSearch: search finds the titles and descriptions of the
// artifacts the caller can open, and nobody else's (0078). in:#room and
// team: keep those shared with that room or team; keys need
// artifacts:read, and a key limited to rooms finds none.
func TestArtifactSearch(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake, casey := e.Member("alex"), e.Member("blake"), e.Member("casey")
	rm := e.Room(alex, "Zoo", blake)
	other := e.Room(alex, "Elsewhere")
	a := e.As(alex)
	var shared, private, teamOnly artifactOut
	a.Do("POST", "/api/v1/artifacts", map[string]any{"title": "Quokka census", "description": "Counts by island.", "room": rm.Slug,
		"files": []any{textFile("index.html", "q")}}).Expect(t, http.StatusCreated).JSON(t, &shared)
	a.Do("POST", "/api/v1/artifacts", map[string]any{"title": "Budget", "description": "Quokka food costs.",
		"files": []any{textFile("index.html", "b")}}).Expect(t, http.StatusCreated).JSON(t, &private)
	a.Do("POST", "/api/v1/artifacts", map[string]any{"title": "Quokka roster",
		"files": []any{textFile("index.html", "r")}}).Expect(t, http.StatusCreated).JSON(t, &teamOnly)
	team := e.Team(alex, other)
	a.Do("POST", "/api/v1/artifacts/"+teamOnly.Artifact.ID+"/access", map[string]any{"team": team.Slug, "role": "viewer"}).Expect(t, http.StatusOK)
	// A message that matches, so artifacts come alongside other kinds.
	a.Post(rm.Slug, "the quokka photos are up")

	search := func(c *tu.Client, q string) (ids []string, page store.SearchPage) {
		t.Helper()
		c.Do("GET", "/api/v1/search?q="+url.QueryEscape(q), nil).Expect(t, http.StatusOK).JSON(t, &page)
		for _, r := range page.Results {
			if r.Kind == store.KindArtifact {
				ids = append(ids, r.ID)
			}
		}
		sort.Strings(ids)
		return ids, page
	}
	want := func(ids ...string) []string { sort.Strings(ids); return ids }
	same := func(what string, got, w []string) {
		t.Helper()
		if strings.Join(got, ",") != strings.Join(w, ",") {
			t.Errorf("%s: %v, want %v", what, got, w)
		}
	}

	got, page := search(a, "quokka")
	same("alex", got, want(shared.Artifact.ID, private.Artifact.ID, teamOnly.Artifact.ID))
	kinds := map[string]bool{}
	for _, r := range page.Results {
		kinds[r.Kind] = true
		switch r.ID {
		case shared.Artifact.ID:
			if r.Room != rm.Slug || r.RoomID != rm.ID || r.Title != "Quokka census" || !strings.Contains(r.Snippet, "<b>") && !strings.Contains(r.Snippet, "island") {
				t.Errorf("shared result %+v", r)
			}
		case private.Artifact.ID:
			if r.Room != "" || r.RoomID != "" || r.Title != "Budget" || !strings.Contains(r.Snippet, "<b>Quokka</b>") || r.Author.Handle != alex.Handle {
				t.Errorf("private result %+v", r)
			}
		}
	}
	if !kinds[store.KindMessage] || !kinds[store.KindArtifact] {
		t.Errorf("kinds %v", kinds)
	}
	got, _ = search(e.As(blake), "quokka")
	same("blake, in the room", got, want(shared.Artifact.ID))
	got, _ = search(e.As(casey), "quokka")
	same("casey", got, nil)

	got, _ = search(a, "quokka in:#"+rm.Slug)
	same("in:#room", got, want(shared.Artifact.ID))
	got, _ = search(a, "is:artifact team:"+team.Slug)
	same("team:", got, want(teamOnly.Artifact.ID))
	got, _ = search(a, "is:artifact food")
	same("description", got, want(private.Artifact.ID))
	got, _ = search(a, "is:artifact from:@"+blake.Handle)
	same("from: someone else", got, nil)
	got, _ = search(a, "quokka has:file")
	same("has:file", got, nil)
	// Counts per room include the artifact shared with the room.
	var counted store.SearchPage
	a.Do("GET", "/api/v1/search?counts=1&q="+url.QueryEscape("is:artifact quokka"), nil).Expect(t, http.StatusOK).JSON(t, &counted)
	if len(counted.Rooms) != 1 || counted.Rooms[0].Room != rm.Slug || counted.Rooms[0].Count != 1 {
		t.Errorf("counts %+v", counted.Rooms)
	}

	// Keys: artifacts:read finds them; without it, or limited to rooms, none.
	_, plain := e.Key(alex, api.KeyRequest{Label: "plain", Scopes: []string{"rooms:read"}})
	_, reader := e.Key(alex, api.KeyRequest{Label: "reader", Scopes: []string{"rooms:read", "artifacts:read"}})
	_, roomKey := e.Key(alex, api.KeyRequest{Label: "roomkey", Scopes: []string{"rooms:read", "artifacts:read"}, RoomIDs: []string{rm.ID}})
	got, _ = search(e.Bearer(plain), "quokka")
	same("key without artifacts:read", got, nil)
	got, _ = search(e.Bearer(reader), "quokka")
	same("key with artifacts:read", got, want(shared.Artifact.ID, private.Artifact.ID, teamOnly.Artifact.ID))
	got, _ = search(e.Bearer(roomKey), "quokka")
	same("room-limited key", got, nil)

	// A bad kind names artifact among the kinds.
	r := a.Do("GET", "/api/v1/search?q=is:banana", nil).Expect(t, http.StatusBadRequest)
	if !strings.Contains(string(r.Body), "file or artifact") {
		t.Errorf("bad kind: %s", r.Body)
	}
}
