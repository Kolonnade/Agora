package api_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// accessOut is GET /api/v1/artifacts/{id}/access.
type accessOut struct {
	Owner           store.ArtifactMember  `json:"owner"`
	EditorsCanShare bool                  `json:"editors_can_share"`
	Grants          []store.ArtifactGrant `json:"grants"`
}

// grantOut is POST /api/v1/artifacts/{id}/access.
type grantOut struct {
	Grant   store.ArtifactGrant `json:"grant"`
	Changed bool                `json:"changed"`
}

func share(t *testing.T, c *tu.Client, id string, body map[string]any) grantOut {
	t.Helper()
	var out grantOut
	c.Do("POST", "/api/v1/artifacts/"+id+"/access", body).Expect(t, http.StatusOK).JSON(t, &out)
	return out
}

func canSee(c *tu.Client, id string) bool {
	return c.Do("GET", "/api/v1/artifacts/"+id, nil).Status == http.StatusOK
}

func artifactAudits(t *testing.T, e *tu.Env, action string) int {
	t.Helper()
	var n int
	if err := e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = $1`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestArtifactSharing covers each kind of grant (person, agent, room,
// team), roles, access following membership, revoking, editors_can_share,
// the list of shared artifacts and the audit log (0076).
func TestArtifactSharing(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake, casey, dana := e.Member("alex"), e.Member("blake"), e.Member("casey"), e.Member("dana")
	a, b, c, d := e.As(alex), e.As(blake), e.As(casey), e.As(dana)
	art := createArtifact(t, a, "Plan", textFile("index.html", "<h1>Plan</h1>")).Artifact
	if art.EditorsCanShare {
		t.Fatal("editors_can_share defaults on")
	}
	id := art.ID
	update := func(c *tu.Client, base int) *tu.Resp {
		return c.Do("POST", "/api/v1/artifacts/"+id+"/versions", map[string]any{"base_version": base, "files": []any{textFile("index.html", "edit")}})
	}

	// A person: viewer sees it but cannot change or share it.
	if canSee(b, id) {
		t.Fatal("blake sees an unshared artifact")
	}
	g := share(t, a, id, map[string]any{"member": "@blake"})
	if !g.Changed || g.Grant.Role != "viewer" || g.Grant.Kind != "member" || g.Grant.Member.ID != blake.ID || g.Grant.GrantedBy.ID != alex.ID {
		t.Fatalf("grant %+v", g)
	}
	if !canSee(b, id) {
		t.Fatal("viewer cannot see")
	}
	b.Do("GET", "/api/v1/artifacts/"+id+"/file", nil).Expect(t, http.StatusOK)
	if r := update(b, 1); r.Status != http.StatusForbidden {
		t.Fatalf("viewer updates: %d %s", r.Status, r.Body)
	}
	b.Do("GET", "/api/v1/artifacts/"+id+"/access", nil).Expect(t, http.StatusForbidden)
	b.Do("POST", "/api/v1/artifacts/"+id+"/access", map[string]any{"member": "casey"}).Expect(t, http.StatusForbidden)

	// Granting again changes the role: an editor publishes.
	g2 := share(t, a, id, map[string]any{"member": "blake", "role": "editor"})
	if !g2.Changed || g2.Grant.ID != g.Grant.ID || g2.Grant.Role != "editor" {
		t.Fatalf("regrant %+v", g2)
	}
	if again := share(t, a, id, map[string]any{"member": "blake", "role": "editor"}); again.Changed {
		t.Fatal("the same grant again reports a change")
	}
	update(b, 1).Expect(t, http.StatusOK)

	// editors_can_share: off, an editor cannot share; on, it can; only the
	// owner changes it.
	if r := b.Do("POST", "/api/v1/artifacts/"+id+"/access", map[string]any{"member": "casey"}); r.Status != http.StatusForbidden {
		t.Fatalf("editor shares: %d %s", r.Status, r.Body)
	}
	b.Do("PATCH", "/api/v1/artifacts/"+id, map[string]any{"editors_can_share": true}).Expect(t, http.StatusForbidden)
	d.Do("PATCH", "/api/v1/artifacts/"+id, map[string]any{"editors_can_share": true}).Expect(t, http.StatusNotFound)
	a.Do("PATCH", "/api/v1/artifacts/"+id, map[string]any{"editors_can_share": true}).Expect(t, http.StatusOK)
	byEditor := share(t, b, id, map[string]any{"member": "casey"})
	if byEditor.Grant.GrantedBy.ID != blake.ID || !canSee(c, id) {
		t.Fatalf("editor's grant %+v", byEditor)
	}
	var acc accessOut
	b.Do("GET", "/api/v1/artifacts/"+id+"/access", nil).Expect(t, http.StatusOK).JSON(t, &acc)
	if !acc.EditorsCanShare || acc.Owner.ID != alex.ID || len(acc.Grants) != 2 {
		t.Fatalf("access %+v", acc)
	}

	// Revoking: casey loses it at once.
	b.Do("DELETE", "/api/v1/artifacts/"+id+"/access/"+byEditor.Grant.ID, nil).Expect(t, http.StatusOK)
	if canSee(c, id) {
		t.Fatal("casey still sees it after the revoke")
	}
	a.Do("DELETE", "/api/v1/artifacts/"+id+"/access/"+byEditor.Grant.ID, nil).Expect(t, http.StatusNotFound)
	a.Do("PATCH", "/api/v1/artifacts/"+id, map[string]any{"editors_can_share": false}).Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/artifacts/"+id+"/access", map[string]any{"member": "casey"}).Expect(t, http.StatusForbidden)

	// A room: its members now and later, and not after they leave.
	studio := e.Room(alex, "Studio", casey)
	rg := share(t, a, id, map[string]any{"room": "#" + studio.Slug})
	if rg.Grant.Kind != "room" || rg.Grant.Room.ID != studio.ID || !canSee(c, id) || canSee(d, id) {
		t.Fatalf("room grant %+v", rg)
	}
	if r := update(c, 2); r.Status != http.StatusForbidden {
		t.Fatalf("room viewer updates: %d", r.Status)
	}
	a.Do("POST", "/api/v1/rooms/"+studio.Slug+"/members", map[string]string{"member": "dana"}).Expect(t, http.StatusOK)
	if !canSee(d, id) {
		t.Fatal("dana joined the room and cannot see it")
	}
	a.Do("DELETE", "/api/v1/rooms/"+studio.Slug+"/members/dana", nil).Expect(t, http.StatusNoContent)
	if canSee(d, id) {
		t.Fatal("dana left the room and still sees it")
	}

	// A team, as editors: whoever is on it publishes; leaving ends it.
	crew := e.Room(alex, "Crew")
	team := e.Team(alex, crew)
	tg := share(t, a, id, map[string]any{"team": team.Slug, "role": "editor"})
	if tg.Grant.Kind != "team" || tg.Grant.Team.ID != team.ID || canSee(d, id) {
		t.Fatalf("team grant %+v", tg)
	}
	a.Do("POST", "/api/v1/teams/"+team.Slug+"/members", map[string]string{"member": "dana"}).Expect(t, http.StatusOK)
	update(d, 2).Expect(t, http.StatusOK)
	a.Do("DELETE", "/api/v1/teams/"+team.Slug+"/members/dana", nil).Expect(t, http.StatusNoContent)
	if canSee(d, id) {
		t.Fatal("dana left the team and still sees it")
	}

	// An agent: the grant is the agent's own, not its owner's.
	rb := e.Room(blake, "Blake's")
	qtok := hostedRunToken(t, e, blake, rb, "quill")
	quill := e.Bearer(qtok)
	if canSee(quill, id) {
		t.Fatal("blake's agent sees it through blake's grant")
	}
	share(t, a, id, map[string]any{"member": "quill"})
	if !canSee(quill, id) {
		t.Fatal("the agent's grant does not let it see")
	}
	if r := update(quill, 3); r.Status != http.StatusForbidden {
		t.Fatalf("agent viewer updates: %d", r.Status)
	}
	// Without artifacts:share (not a default scope), it can't share; with
	// it, still not someone else's artifact (artifacts:share tests below).
	if r := quill.Do("POST", "/api/v1/artifacts/"+id+"/access", map[string]any{"member": "dana"}); r.ErrCode() != "missing_scope" {
		t.Fatalf("agent shares: %d %s", r.Status, r.Body)
	}

	// Refusals.
	for _, tc := range []struct {
		body map[string]any
		want int
	}{
		{map[string]any{}, http.StatusBadRequest},
		{map[string]any{"member": "blake", "room": studio.Slug}, http.StatusBadRequest},
		{map[string]any{"member": "blake", "role": "owner"}, http.StatusBadRequest},
		{map[string]any{"member": "alex"}, http.StatusBadRequest},
		{map[string]any{"member": "nobody"}, http.StatusNotFound},
		{map[string]any{"room": rb.Slug}, http.StatusNotFound},
		{map[string]any{"team": "no-such-team"}, http.StatusNotFound},
	} {
		if r := a.Do("POST", "/api/v1/artifacts/"+id+"/access", tc.body); r.Status != tc.want {
			t.Errorf("%v: %d %s", tc.body, r.Status, r.Body)
		}
	}
	d.Do("GET", "/api/v1/artifacts/"+id+"/access", nil).Expect(t, http.StatusNotFound)

	// ?shared=1 lists what is shared with the caller, with its role.
	var list struct {
		Artifacts []struct {
			Artifact store.Artifact `json:"artifact"`
			Role     string         `json:"role"`
		} `json:"artifacts"`
	}
	c.Do("GET", "/api/v1/artifacts", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Artifacts) != 0 {
		t.Fatalf("plain list has shared ones %+v", list)
	}
	mine := createArtifact(t, c, "Casey's", textFile("index.html", "c")).Artifact
	c.Do("GET", "/api/v1/artifacts?shared=1", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Artifacts) != 2 || list.Artifacts[0].Artifact.ID != mine.ID || list.Artifacts[0].Role != "owner" ||
		list.Artifacts[1].Artifact.ID != id || list.Artifacts[1].Role != "viewer" {
		t.Fatalf("shared list %+v", list)
	}

	// Every grant, change and revoke is audited.
	if n := artifactAudits(t, e, "artifact.share"); n < 7 {
		t.Errorf("artifact.share rows %d", n)
	}
	if n := artifactAudits(t, e, "artifact.unshare"); n != 2 { // blake's, and a copy in alex's log
		t.Errorf("artifact.unshare rows %d", n)
	}
	if n := artifactAudits(t, e, "artifact.settings"); n != 2 {
		t.Errorf("artifact.settings rows %d", n)
	}
	// The editor's share shows in the owner's log too.
	var owners int
	if err := e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = 'artifact.share' AND member_id = $1 AND target LIKE '%by @blake'`, alex.ID).Scan(&owners); err != nil || owners != 1 {
		t.Errorf("owner's log of blake's share %d %v", owners, err)
	}
}

// TestArtifactPublishedInRoom checks the room argument of create and update
// (0076): the room gets a viewer grant, and the caller must be in it.
func TestArtifactPublishedInRoom(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake, casey := e.Member("alex"), e.Member("blake"), e.Member("casey")
	a, b, c := e.As(alex), e.As(blake), e.As(casey)
	studio := e.Room(alex, "Studio", blake)
	other := e.Room(casey, "Elsewhere")

	var out artifactOut
	a.Do("POST", "/api/v1/artifacts", map[string]any{"title": "Mock", "room": studio.Slug, "files": []any{textFile("index.html", "m")}}).
		Expect(t, http.StatusCreated).JSON(t, &out)
	id := out.Artifact.ID
	if !canSee(b, id) || canSee(c, id) {
		t.Fatal("the room's member should see it and no one else")
	}
	a.Do("POST", "/api/v1/artifacts", map[string]any{"title": "No", "room": other.Slug, "files": []any{textFile("index.html", "m")}}).Expect(t, http.StatusNotFound)

	// An update in another room adds it; the first room's grant stays.
	a.Do("POST", "/api/v1/rooms/"+studio.Slug+"/members", map[string]string{"member": "casey"}).Expect(t, http.StatusOK)
	shared := e.Room(alex, "Shared", casey)
	a.Do("DELETE", "/api/v1/rooms/"+studio.Slug+"/members/casey", nil).Expect(t, http.StatusNoContent)
	a.Do("POST", "/api/v1/artifacts/"+id+"/versions", map[string]any{"base_version": 1, "room": shared.Slug, "files": []any{textFile("index.html", "v2")}}).Expect(t, http.StatusOK)
	if !canSee(c, id) || !canSee(b, id) {
		t.Fatal("rooms after the update")
	}
	// A room's editor grant is kept when the artifact is published there again.
	share(t, a, id, map[string]any{"room": shared.Slug, "role": "editor"})
	a.Do("POST", "/api/v1/artifacts/"+id+"/versions", map[string]any{"base_version": 2, "room": shared.Slug, "title": "Mock 3"}).Expect(t, http.StatusOK)
	var acc accessOut
	a.Do("GET", "/api/v1/artifacts/"+id+"/access", nil).Expect(t, http.StatusOK).JSON(t, &acc)
	if len(acc.Grants) != 2 || !slices.ContainsFunc(acc.Grants, func(g store.ArtifactGrant) bool { return g.Room != nil && g.Room.ID == shared.ID && g.Role == "editor" }) {
		t.Fatalf("grants %+v", acc.Grants)
	}
	// An editor who cannot share can't publish into a room.
	if r := c.Do("POST", "/api/v1/artifacts/"+id+"/versions", map[string]any{"base_version": 3, "room": shared.Slug, "title": "x"}); r.Status != http.StatusForbidden {
		t.Fatalf("editor publishes in a room: %d %s", r.Status, r.Body)
	}
	if n := artifactAudits(t, e, "artifact.share"); n != 3 {
		t.Errorf("artifact.share rows %d, want 3 (two rooms published in, one role change)", n)
	}
}

// hostedRunTokenScopes is hostedRunToken for an agent created with scopes.
func hostedRunTokenScopes(t *testing.T, e *tu.Env, owner store.Member, rm store.Room, handle string, scopes []string) string {
	t.Helper()
	o := e.As(owner)
	o.Do("POST", "/api/v1/agents", map[string]any{"handle": handle, "runtime": "claude", "scopes": scopes}).Expect(t, http.StatusCreated)
	o.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": handle}).Expect(t, http.StatusOK)
	_, rs := e.Key(owner, api.KeyRequest{Label: "mac-" + handle, Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac-" + handle, "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}}).
		Expect(t, http.StatusOK)
	o.Post(rm.Slug, "@"+handle+" share the page")
	var c struct {
		Run struct {
			Token string `json:"token"`
		} `json:"run"`
	}
	runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c)
	if c.Run.Token == "" {
		t.Fatal("no run token")
	}
	return c.Run.Token
}

// TestArtifactShareScope checks artifacts:share: not a default, and on a
// hosted agent's run token it reaches only its owner's artifacts; anything
// else is a 404, even one it can see (0076).
func TestArtifactShareScope(t *testing.T) {
	if slices.Contains(authz.DefaultAgentScopes, authz.ArtifactsShare) || !authz.ValidAgentScope("artifacts:share") || authz.ScopeInfo[authz.ArtifactsShare] == "" {
		t.Fatal("artifacts:share must be a valid, described scope that new agents don't get")
	}
	e := tu.NewEnv(t, tu.Options{})
	alex, blake, casey := e.Member("alex"), e.Member("blake"), e.Member("casey")
	a, b := e.As(alex), e.As(blake)
	mine := createArtifact(t, a, "Alex's", textFile("index.html", "a")).Artifact
	theirs := createArtifact(t, b, "Blake's", textFile("index.html", "b")).Artifact
	hidden := createArtifact(t, b, "Blake's hidden", textFile("index.html", "h")).Artifact

	rm := e.Room(alex, "Studio")
	scopes := []string{"rooms:read", "messages:write", "artifacts:read", "artifacts:write", "artifacts:share"}
	tok := hostedRunTokenScopes(t, e, alex, rm, "elliot", scopes)
	el := e.Bearer(tok)

	// Its owner's artifact: it shares, lists and revokes.
	g := share(t, el, mine.ID, map[string]any{"member": "casey"})
	if g.Grant.GrantedBy.Handle != "elliot" || !canSee(e.As(casey), mine.ID) {
		t.Fatalf("agent's grant %+v", g)
	}
	el.Do("GET", "/api/v1/artifacts/"+mine.ID+"/access", nil).Expect(t, http.StatusOK)
	el.Do("DELETE", "/api/v1/artifacts/"+mine.ID+"/access/"+g.Grant.ID, nil).Expect(t, http.StatusOK)
	// editors_can_share is the owner's own choice, not their agents'.
	el.Do("PATCH", "/api/v1/artifacts/"+mine.ID, map[string]any{"editors_can_share": true}).Expect(t, http.StatusForbidden)

	// Someone else's: 404 whether or not it can see it, even as an editor
	// whose owner lets editors share.
	share(t, b, theirs.ID, map[string]any{"member": "elliot", "role": "editor"})
	b.Do("PATCH", "/api/v1/artifacts/"+theirs.ID, map[string]any{"editors_can_share": true}).Expect(t, http.StatusOK)
	if !canSee(el, theirs.ID) {
		t.Fatal("the agent's own grant")
	}
	var bg grantOut
	b.Do("POST", "/api/v1/artifacts/"+theirs.ID+"/access", map[string]any{"member": "casey"}).Expect(t, http.StatusOK).JSON(t, &bg)
	for _, art := range []string{theirs.ID, hidden.ID} {
		el.Do("POST", "/api/v1/artifacts/"+art+"/access", map[string]any{"member": "alex"}).Expect(t, http.StatusNotFound)
		el.Do("GET", "/api/v1/artifacts/"+art+"/access", nil).Expect(t, http.StatusNotFound)
		el.Do("DELETE", "/api/v1/artifacts/"+art+"/access/"+bg.Grant.ID, nil).Expect(t, http.StatusNotFound)
		el.Do("PATCH", "/api/v1/artifacts/"+art, map[string]any{"editors_can_share": false}).Expect(t, http.StatusNotFound)
	}
	if !canSee(e.As(casey), theirs.ID) {
		t.Fatal("the agent's refused revoke took effect")
	}

	// A person's key: artifacts:share on what the person owns.
	_, share1 := e.Key(alex, api.KeyRequest{Label: "share", Scopes: []string{"artifacts:read", "artifacts:share"}})
	k := e.Bearer(share1)
	share(t, k, mine.ID, map[string]any{"member": "blake"})
	k.Do("PATCH", "/api/v1/artifacts/"+mine.ID, map[string]any{"editors_can_share": true}).Expect(t, http.StatusOK)
	_, rw := e.Key(alex, api.KeyRequest{Label: "rw", Scopes: []string{"artifacts:read", "artifacts:write"}})
	if r := e.Bearer(rw).Do("POST", "/api/v1/artifacts/"+mine.ID+"/access", map[string]any{"member": "casey"}); r.ErrCode() != "missing_scope" {
		t.Fatalf("key without artifacts:share: %d %s", r.Status, r.Body)
	}
	e.Bearer(rw).Do("GET", "/api/v1/artifacts/"+mine.ID+"/access", nil).Expect(t, http.StatusOK)
}

// TestArtifactRevokeContent checks that a content link stops working as
// soon as access ends: a revoke, or leaving the room it was shared with.
func TestArtifactRevokeContent(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake, casey := e.Member("alex"), e.Member("blake"), e.Member("casey")
	a := e.As(alex)
	art := createArtifact(t, a, "Page", textFile("index.html", "hello")).Artifact
	anon := e.Anon()
	link := func(m store.Member) string { return e.API.ArtifactContentURL(art.ID, 1, m.ID) }

	g := share(t, a, art.ID, map[string]any{"member": "blake"})
	bl := link(blake)
	anon.Do("GET", bl, nil).Expect(t, http.StatusOK)
	a.Do("DELETE", "/api/v1/artifacts/"+art.ID+"/access/"+g.Grant.ID, nil).Expect(t, http.StatusOK)
	anon.Do("GET", bl, nil).Expect(t, http.StatusNotFound)

	studio := e.Room(alex, "Studio", casey)
	share(t, a, art.ID, map[string]any{"room": studio.Slug})
	cl := link(casey)
	anon.Do("GET", cl, nil).Expect(t, http.StatusOK)
	a.Do("DELETE", "/api/v1/rooms/"+studio.Slug+"/members/casey", nil).Expect(t, http.StatusNoContent)
	anon.Do("GET", cl, nil).Expect(t, http.StatusNotFound)
}
