package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// pendingArtifactsOut is GET /api/v1/me/artifacts/pending-deletion.
type pendingArtifactsOut struct {
	Artifacts []struct {
		Artifact store.PendingArtifact `json:"artifact"`
		URL      string                `json:"url"`
	} `json:"artifacts"`
}

func pendingIDs(t *testing.T, c *tu.Client) []string {
	t.Helper()
	var out pendingArtifactsOut
	c.Do("GET", "/api/v1/me/artifacts/pending-deletion", nil).Expect(t, http.StatusOK).JSON(t, &out)
	var ids []string
	for _, a := range out.Artifacts {
		ids = append(ids, a.Artifact.ID)
	}
	return ids
}

// TestArtifactDeletion (0077): only the owner deletes; a pending artifact
// is gone from every read, list, search and content link, for its owner
// too, until it is restored, with its versions and grants as they were.
func TestArtifactDeletion(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	alex, blake, casey, dana := e.Member("alex"), e.Member("blake"), e.Member("casey"), e.Member("dana")
	rm := e.Room(alex, "Design", casey)
	a, b, c, d := e.As(alex), e.As(blake), e.As(casey), e.As(dana)

	art := createArtifact(t, a, "Zebra roadmap", textFile("index.html", "v1"), textFile("app.js", "1")).Artifact
	a.Do("POST", "/api/v1/artifacts/"+art.ID+"/versions", map[string]any{"base_version": 1, "files": []any{textFile("index.html", "v2")}}).Expect(t, http.StatusOK)
	a.Do("POST", "/api/v1/artifacts/"+art.ID+"/access", map[string]any{"member": "blake", "role": "editor"}).Expect(t, http.StatusOK)
	a.Do("POST", "/api/v1/artifacts/"+art.ID+"/access", map[string]any{"room": rm.Slug}).Expect(t, http.StatusOK)
	keys, _ := e.Store.ArtifactObjectKeys(ctx, art.ID)
	bkt, _ := e.Assets.ArtifactBucket(art.ID)

	// Not the owner: an editor or a viewer is refused, anyone else can't
	// see it. A key without artifacts:write can't.
	for name, cl := range map[string]*tu.Client{"editor": b, "viewer": c} {
		if r := cl.Do("DELETE", "/api/v1/artifacts/"+art.ID, nil); r.Status != http.StatusForbidden || r.ErrCode() != "owner_only" {
			t.Fatalf("%s deletes: %d %s", name, r.Status, r.Body)
		}
	}
	d.Do("DELETE", "/api/v1/artifacts/"+art.ID, nil).Expect(t, http.StatusNotFound)
	d.Do("DELETE", "/api/v1/artifacts/not-an-id", nil).Expect(t, http.StatusNotFound)
	_, ro := e.Key(alex, api.KeyRequest{Label: "ro", Scopes: []string{"artifacts:read"}})
	if r := e.Bearer(ro).Do("DELETE", "/api/v1/artifacts/"+art.ID, nil); r.ErrCode() != "missing_scope" {
		t.Fatalf("read-only key deletes: %d %s", r.Status, r.Body)
	}
	a.Do("POST", "/api/v1/artifacts/"+art.ID+"/restore", nil).Expect(t, http.StatusConflict)

	tokA, tokB := e.API.ArtifactContentToken(art.ID, 2, alex.ID), e.API.ArtifactContentToken(art.ID, 2, blake.ID)
	anon := e.Anon()
	anon.Do("GET", "/ac/"+tokB+"/index.html", nil).Expect(t, http.StatusOK)

	// The owner deletes: 202 with delete_at, the rooms' default 14 days on.
	before := time.Now()
	var del struct {
		Status   string    `json:"status"`
		DeleteAt time.Time `json:"delete_at"`
	}
	a.Do("DELETE", "/api/v1/artifacts/"+art.ID, nil).Expect(t, http.StatusAccepted).JSON(t, &del)
	if want := before.Add(api.DefaultRoomDeleteAfter); del.Status != "pending_delete" || del.DeleteAt.Before(want.Add(-time.Minute)) || del.DeleteAt.After(want.Add(time.Minute)) {
		t.Fatalf("delete %+v", del)
	}
	if r := a.Do("DELETE", "/api/v1/artifacts/"+art.ID, nil); r.Status != http.StatusConflict || r.ErrCode() != "pending_deletion" {
		t.Fatalf("delete again: %d %s", r.Status, r.Body)
	}

	// Gone for everyone at once: reads, writes, sharing, lists, search and
	// content links.
	for name, cl := range map[string]*tu.Client{"owner": a, "editor": b, "viewer": c} {
		for _, p := range []string{"/api/v1/artifacts/" + art.ID, "/api/v1/artifacts/" + art.ID + "/file", "/api/v1/artifacts/" + art.ID + "/access"} {
			if r := cl.Do("GET", p, nil); r.Status != http.StatusNotFound {
				t.Errorf("%s GET %s: %d", name, p, r.Status)
			}
		}
		if r := cl.Do("GET", "/api/v1/artifacts?shared=1", nil).Expect(t, http.StatusOK); strings.Contains(string(r.Body), art.ID) {
			t.Errorf("%s's list still has it", name)
		}
		if r := cl.Do("GET", "/api/v1/search?q=zebra&kind=artifact", nil).Expect(t, http.StatusOK); strings.Contains(string(r.Body), art.ID) {
			t.Errorf("%s's search still finds it: %s", name, r.Body)
		}
	}
	b.Do("POST", "/api/v1/artifacts/"+art.ID+"/versions", map[string]any{"base_version": 2, "files": []any{textFile("index.html", "v3")}}).Expect(t, http.StatusNotFound)
	a.Do("POST", "/api/v1/artifacts/"+art.ID+"/access", map[string]any{"member": "dana"}).Expect(t, http.StatusNotFound)
	a.Do("PATCH", "/api/v1/artifacts/"+art.ID, map[string]any{"editors_can_share": true}).Expect(t, http.StatusNotFound)
	for _, tok := range []string{tokA, tokB} {
		anon.Do("GET", "/ac/"+tok+"/index.html", nil).Expect(t, http.StatusNotFound)
	}
	// Nothing in storage or the rows is touched yet.
	for _, k := range keys {
		if _, _, err := e.Provider.Get(ctx, bkt, k); err != nil {
			t.Fatalf("object %s removed while pending: %v", k, err)
		}
	}

	// Only the owner sees it pending, and only the owner restores.
	if ids := pendingIDs(t, a); len(ids) != 1 || ids[0] != art.ID {
		t.Fatalf("owner's pending %v", ids)
	}
	if ids := pendingIDs(t, b); len(ids) != 0 {
		t.Fatalf("editor's pending %v", ids)
	}
	for _, cl := range []*tu.Client{b, c, d} {
		cl.Do("POST", "/api/v1/artifacts/"+art.ID+"/restore", nil).Expect(t, http.StatusNotFound)
		cl.Do("DELETE", "/api/v1/artifacts/"+art.ID, nil).Expect(t, http.StatusNotFound)
	}

	// Restored: as it was, with its versions and both grants.
	var got artifactOut
	a.Do("POST", "/api/v1/artifacts/"+art.ID+"/restore", nil).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Artifact.ID != art.ID || got.Artifact.Version != 2 {
		t.Fatalf("restored %+v", got)
	}
	if r := a.Do("POST", "/api/v1/artifacts/"+art.ID+"/restore", nil); r.Status != http.StatusConflict || r.ErrCode() != "not_pending" {
		t.Fatalf("restore again: %d %s", r.Status, r.Body)
	}
	var acc struct {
		Grants []store.ArtifactGrant `json:"grants"`
	}
	a.Do("GET", "/api/v1/artifacts/"+art.ID+"/access", nil).Expect(t, http.StatusOK).JSON(t, &acc)
	if len(acc.Grants) != 2 {
		t.Fatalf("grants after restore %+v", acc.Grants)
	}
	c.Do("GET", "/api/v1/artifacts/"+art.ID, nil).Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/artifacts/"+art.ID+"/versions", map[string]any{"base_version": 2, "files": []any{textFile("index.html", "v3")}}).Expect(t, http.StatusOK)
	if r := anon.Do("GET", "/ac/"+tokB+"/index.html", nil).Expect(t, http.StatusOK); string(r.Body) != "v2" {
		t.Fatalf("content after restore %q", r.Body)
	}
	if r := c.Do("GET", "/api/v1/search?q=zebra&kind=artifact", nil).Expect(t, http.StatusOK); !strings.Contains(string(r.Body), art.ID) {
		t.Fatalf("search after restore: %s", r.Body)
	}
	if ids := pendingIDs(t, a); len(ids) != 0 {
		t.Fatalf("pending after restore %v", ids)
	}
	if artifactAudits(t, e, "artifact.delete_scheduled") != 1 || artifactAudits(t, e, "artifact.delete_cancelled") != 1 {
		t.Fatalf("audit rows")
	}
}

// TestArtifactDeletionByAgent: the owner's hosted agent deletes and
// restores with artifacts:write, and both go in the owner's audit log; an
// agent without the scope, or one that is only an editor, cannot.
func TestArtifactDeletionByAgent(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Work")
	brm := e.Room(blake, "Blakes")
	quill := e.Bearer(hostedRunToken(t, e, alex, rm, "quill"))
	art := createArtifact(t, quill, "Agent page", textFile("index.html", "hi")).Artifact
	if art.Owner.ID != alex.ID {
		t.Fatalf("owner %+v", art.Owner)
	}

	// Blake's agent, an editor of it, can't delete it.
	ink := e.Bearer(hostedRunTokenScopes(t, e, blake, brm, "ink", []string{"artifacts:read", "artifacts:write"}))
	e.As(alex).Do("POST", "/api/v1/artifacts/"+art.ID+"/access", map[string]any{"member": "ink", "role": "editor"}).Expect(t, http.StatusOK)
	if r := ink.Do("DELETE", "/api/v1/artifacts/"+art.ID, nil); r.Status != http.StatusForbidden {
		t.Fatalf("editor agent deletes: %d %s", r.Status, r.Body)
	}
	// Alex's agent without artifacts:write can list but not delete.
	reader := e.Bearer(hostedRunTokenScopes(t, e, alex, rm, "reader", []string{"artifacts:read"}))
	if r := reader.Do("DELETE", "/api/v1/artifacts/"+art.ID, nil); r.ErrCode() != "missing_scope" {
		t.Fatalf("agent without write deletes: %d %s", r.Status, r.Body)
	}

	quill.Do("DELETE", "/api/v1/artifacts/"+art.ID, nil).Expect(t, http.StatusAccepted)
	if ids := pendingIDs(t, quill); len(ids) != 1 || ids[0] != art.ID {
		t.Fatalf("agent's pending %v", ids)
	}
	if ids := pendingIDs(t, reader); len(ids) != 1 {
		t.Fatalf("reader's pending %v", ids)
	}
	ink.Do("POST", "/api/v1/artifacts/"+art.ID+"/restore", nil).Expect(t, http.StatusNotFound)
	quill.Do("POST", "/api/v1/artifacts/"+art.ID+"/restore", nil).Expect(t, http.StatusOK)

	var n int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE member_id = $1 AND action IN ('artifact.delete_scheduled', 'artifact.delete_cancelled')
		AND target LIKE '%by @quill'`, alex.ID).Scan(&n); err != nil || n != 2 {
		t.Fatalf("owner's audit copies %d %v", n, err)
	}
}
