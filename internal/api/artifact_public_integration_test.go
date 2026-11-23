package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestArtifactPublic: "Anyone with the link" (0092). PATCH {public} is for
// whoever can share: the owner, their keys and agents with artifacts:share
// (only on the owner's artifacts), and editors when the owner lets them.
// It is audited. Content links made for anyone work, pages included, with
// no session, only while it is public. It never lists or finds it for
// anyone without a grant, and its API stays closed to them.
func TestArtifactPublic(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake, casey := e.Member("alex"), e.Member("blake"), e.Member("casey")
	a, b, c := e.As(alex), e.As(blake), e.As(casey)
	art := createArtifact(t, a, "Numbat notes", textFile("index.html", "<h1>Numbat</h1>")).Artifact
	if art.Public {
		t.Fatal("public by default")
	}
	id := art.ID
	page := func(link string) *tu.Resp {
		return e.Anon().DoHeader("GET", link, nil, http.Header{"Sec-Fetch-Dest": {"document"}})
	}
	link := e.API.ArtifactContentURL(id, 1, api.ArtifactPublicViewer)
	page(link).Expect(t, http.StatusNotFound)

	// The owner turns it on; the answer and access list say so; audited.
	var out struct {
		Artifact store.Artifact `json:"artifact"`
		URL      string         `json:"url"`
	}
	a.Do("PATCH", "/api/v1/artifacts/"+id, map[string]any{"public": true}).Expect(t, http.StatusOK).JSON(t, &out)
	if !out.Artifact.Public || !strings.HasSuffix(out.URL, "/a/"+shortid.Of(id)) {
		t.Fatalf("patch public %+v", out)
	}
	var acc struct {
		Public bool `json:"public"`
	}
	a.Do("GET", "/api/v1/artifacts/"+id+"/access", nil).Expect(t, http.StatusOK).JSON(t, &acc)
	if !acc.Public || artifactAudits(t, e, "artifact.public") != 1 {
		t.Fatalf("access %+v, audits %d", acc, artifactAudits(t, e, "artifact.public"))
	}
	// Again, unchanged: no new audit row.
	a.Do("PATCH", "/api/v1/artifacts/"+id, map[string]any{"public": true}).Expect(t, http.StatusOK)
	if n := artifactAudits(t, e, "artifact.public"); n != 1 {
		t.Fatalf("audits after a no-op: %d", n)
	}

	// Anyone opens its content, as a page with no session, more than once.
	for i := 0; i < 2; i++ {
		if r := page(link).Expect(t, http.StatusOK); !strings.Contains(string(r.Body), "Numbat") {
			t.Fatalf("public page %s", r.Body)
		}
	}
	// A member's own link still needs that member (0091).
	page(e.API.ArtifactContentURL(id, 1, casey.ID)).Expect(t, http.StatusNotFound)
	// Not a directory: Casey has no grant, so no list, search or API.
	c.Do("GET", "/api/v1/artifacts/"+id, nil).Expect(t, http.StatusNotFound)
	c.Do("GET", "/api/v1/artifacts/"+shortid.Of(id), nil).Expect(t, http.StatusNotFound)
	if r := c.Do("GET", "/api/v1/artifacts?shared=1", nil).Expect(t, http.StatusOK); strings.Contains(string(r.Body), id) {
		t.Fatalf("casey lists it: %s", r.Body)
	}
	if r := c.Do("GET", "/api/v1/search?q=numbat", nil).Expect(t, http.StatusOK); strings.Contains(string(r.Body), id) {
		t.Fatalf("casey finds it: %s", r.Body)
	}
	// The owner reaches it by the short id as well as the UUID.
	a.Do("GET", "/api/v1/artifacts/"+shortid.Of(id), nil).Expect(t, http.StatusOK)

	// Who may set it. Blake, an editor: 403, until the owner lets editors
	// share. Casey, no grant: 404.
	share(t, a, id, map[string]any{"member": "blake", "role": "editor"})
	b.Do("PATCH", "/api/v1/artifacts/"+id, map[string]any{"public": false}).Expect(t, http.StatusForbidden)
	c.Do("PATCH", "/api/v1/artifacts/"+id, map[string]any{"public": false}).Expect(t, http.StatusNotFound)
	a.Do("PATCH", "/api/v1/artifacts/"+id, map[string]any{"editors_can_share": true}).Expect(t, http.StatusOK)
	b.Do("PATCH", "/api/v1/artifacts/"+id, map[string]any{"public": false}).Expect(t, http.StatusOK)
	// Off: the link for anyone stops at once.
	page(link).Expect(t, http.StatusNotFound)
	a.Do("PATCH", "/api/v1/artifacts/"+id, map[string]any{}).Expect(t, http.StatusBadRequest)

	// The owner's agents: with artifacts:share on the owner's artifact,
	// yes; without it, the scope is missing; on another owner's, 404.
	rm := e.Room(alex, "Studio")
	el := e.Bearer(hostedRunTokenScopes(t, e, alex, rm, "elliot", []string{"rooms:read", "artifacts:read", "artifacts:write", "artifacts:share"}))
	el.Do("PATCH", "/api/v1/artifacts/"+id, map[string]any{"public": true}).Expect(t, http.StatusOK)
	page(link).Expect(t, http.StatusOK)
	jo := e.Bearer(hostedRunTokenScopes(t, e, alex, rm, "joey", []string{"rooms:read", "artifacts:read", "artifacts:write"}))
	if r := jo.Do("PATCH", "/api/v1/artifacts/"+id, map[string]any{"public": false}); r.ErrCode() != "missing_scope" {
		t.Fatalf("agent without artifacts:share: %d %s", r.Status, r.Body)
	}
	theirs := createArtifact(t, b, "Blake's", textFile("index.html", "b")).Artifact
	share(t, b, theirs.ID, map[string]any{"member": "elliot", "role": "editor"})
	b.Do("PATCH", "/api/v1/artifacts/"+theirs.ID, map[string]any{"editors_can_share": true}).Expect(t, http.StatusOK)
	el.Do("PATCH", "/api/v1/artifacts/"+theirs.ID, map[string]any{"public": true}).Expect(t, http.StatusNotFound)
	// The agent's change is in the owner's log, by the agent.
	var n int
	if err := e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = 'artifact.public' AND member_id = $1 AND target LIKE '%by @elliot'`, alex.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("owner's copy of the agent's change: %d %v", n, err)
	}

	// Deleted: never public, and its link for anyone is gone.
	a.Do("DELETE", "/api/v1/artifacts/"+id, nil).Expect(t, http.StatusAccepted)
	page(link).Expect(t, http.StatusNotFound)
}
