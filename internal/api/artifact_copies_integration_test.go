package api_test

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// Copies into an artifact (0090): avatar and asset file entries that Agora
// fills in itself.

func avatarFile(p, who string) map[string]any { return map[string]any{"path": p, "avatar": who} }
func assetFile(p, id string) map[string]any   { return map[string]any{"path": p, "asset": id} }

func setAvatar(t *testing.T, e *tu.Env, m store.Member, png []byte) {
	t.Helper()
	if err := e.Store.SetAvatar(context.Background(), m.ID, png); err != nil {
		t.Fatal(err)
	}
}

// fileBytes is one file of an artifact's current version.
func fileBytes(t *testing.T, c *tu.Client, id, path string) *tu.Resp {
	t.Helper()
	return fileBody(t, c, id, "?path="+path).Expect(t, http.StatusOK)
}

// TestArtifactAvatarCopy: an avatar entry copies a member's current avatar
// as a PNG, for members the caller may see: itself, its person and their
// agents, and anyone in a room with it. Anyone else is not found, and a
// member without an avatar is a clear 422.
func TestArtifactAvatarCopy(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake, casey, dana := e.Member("alex"), e.Member("blake"), e.Member("casey"), e.Member("dana")
	rm := e.Room(alex, "Hackers", blake, dana)
	e.Room(casey, "Elsewhere")
	pa, pb, pc := tu.PNG(t, 4, 4), tu.PNG(t, 6, 6), tu.PNG(t, 8, 8)
	setAvatar(t, e, alex, pa)
	setAvatar(t, e, blake, pb)
	setAvatar(t, e, casey, pc)
	a := e.As(alex)

	out := createArtifact(t, a, "Hackers", textFile("index.html", `<h1>Hackers</h1><img src="avatars/blake.png">`),
		avatarFile("avatars/blake.png", "blake"), avatarFile("avatars/me.png", "@alex"), avatarFile("avatars/by-id.png", blake.ID))
	types := map[string]string{}
	for _, f := range out.Files {
		types[f.Path] = f.ContentType
	}
	if types["avatars/blake.png"] != "image/png" || types["avatars/me.png"] != "image/png" || types["avatars/by-id.png"] != "image/png" {
		t.Fatalf("files %+v", out.Files)
	}
	id := out.Artifact.ID
	if got := fileBytes(t, a, id, "avatars/blake.png").Body; !bytes.Equal(got, pb) {
		t.Fatalf("blake's avatar copy is %d bytes, want %d", len(got), len(pb))
	}
	if got := fileBytes(t, a, id, "avatars/me.png").Body; !bytes.Equal(got, pa) {
		t.Fatal("alex's own avatar was not copied")
	}
	if got := fileBytes(t, a, id, "avatars/by-id.png").Body; !bytes.Equal(got, pb) {
		t.Fatal("an avatar by member id was not copied")
	}

	post := func(c *tu.Client, files ...map[string]any) *tu.Resp {
		return c.Do("POST", "/api/v1/artifacts", map[string]any{"title": "x", "files": append([]map[string]any{textFile("index.html", "x")}, files...)})
	}
	// Casey shares no room with alex: not found, the same as no such member.
	for _, who := range []string{"casey", casey.ID, "nobody", "casey@example.test"} {
		if r := post(a, avatarFile("c.png", who)); r.Status != http.StatusNotFound || r.ErrCode() != "not_found" {
			t.Errorf("avatar %q: %d %s", who, r.Status, r.Body)
		}
	}
	// Dana is in the room but has no avatar.
	if r := post(a, avatarFile("d.png", "dana")); r.Status != http.StatusUnprocessableEntity || r.ErrCode() != "no_avatar" || !strings.Contains(string(r.Body), "@dana has no avatar") {
		t.Errorf("no avatar: %d %s", r.Status, r.Body)
	}
	// A copy is one source, and keeps its own type.
	for name, f := range map[string]map[string]any{
		"with content": {"path": "x.png", "avatar": "blake", "content": "x"},
		"with asset":   {"path": "x.png", "avatar": "blake", "asset": blake.ID},
		"with type":    {"path": "x.png", "avatar": "blake", "content_type": "image/jpeg"},
		"empty":        {"path": "x.png", "avatar": " "},
	} {
		if r := post(a, f); r.Status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
	// Nothing refused was stored.
	var n int
	if err := e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM artifacts`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("artifacts %d %v", n, err)
	}

	// An update copies too, and the avatar copied is the current one.
	pb2 := tu.PNG(t, 10, 10)
	setAvatar(t, e, blake, pb2)
	a.Do("POST", "/api/v1/artifacts/"+id+"/versions", map[string]any{"base_version": 1, "files": []any{avatarFile("avatars/blake.png", "blake")}}).
		Expect(t, http.StatusOK)
	if got := fileBytes(t, a, id, "avatars/blake.png").Body; !bytes.Equal(got, pb2) {
		t.Fatal("the update did not copy blake's new avatar")
	}
	if got := fileBytes(t, a, id, "avatars/me.png").Body; !bytes.Equal(got, pa) {
		t.Fatal("the update dropped a file it did not name")
	}

	// A hosted agent copies its owner's avatar, a sibling agent's (in no
	// room with it), and room members'; another owner's agent is not found.
	tok := e.Bearer(hostedRunToken(t, e, alex, rm, "elliot"))
	a.Do("POST", "/api/v1/agents", map[string]any{"handle": "quill", "runtime": "claude"}).Expect(t, http.StatusCreated)
	quill, err := e.Store.MemberByHandleOrEmail(context.Background(), "quill")
	if err != nil {
		t.Fatal(err)
	}
	pq := tu.PNG(t, 5, 5)
	setAvatar(t, e, quill, pq)
	made := createArtifact(t, tok, "Team", textFile("index.html", "t"),
		avatarFile("a.png", "alex"), avatarFile("q.png", "quill"), avatarFile("b.png", "blake"))
	if got := fileBytes(t, a, made.Artifact.ID, "q.png").Body; !bytes.Equal(got, pq) {
		t.Fatal("the agent did not copy its sibling's avatar")
	}
	rc := e.Room(casey, "Casey's")
	ctok := e.Bearer(hostedRunToken(t, e, casey, rc, "zed"))
	if r := post(ctok, avatarFile("q.png", "quill")); r.Status != http.StatusNotFound {
		t.Errorf("another owner's agent copies quill: %d %s", r.Status, r.Body)
	}
	if r := post(ctok, avatarFile("c.png", "casey")); r.Status != http.StatusCreated {
		t.Errorf("an agent copies its owner's avatar: %d %s", r.Status, r.Body)
	}
}

// TestArtifactAssetCopy: an asset entry copies a file from a room the
// caller is in; any other is not found.
func TestArtifactAssetCopy(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Lab")
	a := e.As(alex)
	img := tu.PNG(t, 12, 12)
	as := a.Upload(rm.Slug, "diagram.png", "image/png", img)
	doc := a.Upload(rm.Slug, "notes.md", "text/markdown", []byte("# Notes\n"))

	out := createArtifact(t, a, "Diagram", textFile("index.html", `<img src="img/diagram.png">`),
		assetFile("img/diagram.png", as.ID), assetFile("notes.md", doc.ID))
	types := map[string]string{}
	for _, f := range out.Files {
		types[f.Path] = f.ContentType
	}
	if types["img/diagram.png"] != "image/png" || !strings.HasPrefix(types["notes.md"], "text/markdown") {
		t.Fatalf("files %+v", out.Files)
	}
	if got := fileBytes(t, a, out.Artifact.ID, "img/diagram.png").Body; !bytes.Equal(got, img) {
		t.Fatal("the asset's bytes were not copied")
	}

	// Blake is not in the room: the file is not found for him.
	b := e.As(blake)
	for _, ref := range []string{as.ID, "not-an-id", store.NewUUID()} {
		r := b.Do("POST", "/api/v1/artifacts", map[string]any{"title": "x", "files": []any{textFile("index.html", "x"), assetFile("x.png", ref)}})
		if r.Status != http.StatusNotFound || r.ErrCode() != "not_found" {
			t.Errorf("asset %q: %d %s", ref, r.Status, r.Body)
		}
	}
	// Once he is in the room, he can.
	a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "blake"}).Expect(t, http.StatusOK)
	createArtifact(t, b, "Mine", textFile("index.html", "x"), assetFile("x.png", as.ID))

	// A key that may not read files cannot copy one either (0228).
	_, wk := e.Key(alex, api.KeyRequest{Label: "no-files", Scopes: []string{"rooms:read", "artifacts:read", "artifacts:write"}})
	if r := e.Bearer(wk).Do("POST", "/api/v1/artifacts", map[string]any{"title": "x", "files": []any{textFile("index.html", "x"), assetFile("x.png", as.ID)}}).
		Expect(t, http.StatusForbidden); r.ErrCode() != "missing_scope" {
		t.Errorf("copy without assets:read: %s", r.Body)
	}

	// A key limited to other rooms cannot use artifacts at all.
	other := e.Room(alex, "Other")
	_, rk := e.Key(alex, api.KeyRequest{Label: "room", Scopes: []string{"artifacts:read", "artifacts:write"}, RoomIDs: []string{other.ID}})
	e.Bearer(rk).Do("POST", "/api/v1/artifacts", map[string]any{"title": "x", "files": []any{textFile("index.html", "x"), assetFile("x.png", as.ID)}}).
		Expect(t, http.StatusForbidden)
}

// TestArtifactCopySizeLimit: copies count against a version's size.
func TestArtifactCopySizeLimit(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{ArtifactMaxBytes: 300})
	alex := e.Member("alex")
	rm := e.Room(alex, "Lab")
	a := e.As(alex)
	big := a.Upload(rm.Slug, "big.txt", "text/plain", bytes.Repeat([]byte("x"), 400))
	r := a.Do("POST", "/api/v1/artifacts", map[string]any{"title": "x", "files": []any{textFile("index.html", "x"), assetFile("big.txt", big.ID)}})
	if r.Status != http.StatusRequestEntityTooLarge || r.ErrCode() != "too_large" {
		t.Errorf("a copy over the limit: %d %s", r.Status, r.Body)
	}
	// Two copies under the limit each, over it together.
	half := a.Upload(rm.Slug, "half.txt", "text/plain", bytes.Repeat([]byte("y"), 200))
	r = a.Do("POST", "/api/v1/artifacts", map[string]any{"title": "x", "files": []any{textFile("index.html", "x"), assetFile("1.txt", half.ID), assetFile("2.txt", half.ID)}})
	if r.Status != http.StatusRequestEntityTooLarge || r.ErrCode() != "too_large" {
		t.Errorf("copies over the limit together: %d %s", r.Status, r.Body)
	}
	// An avatar counts too.
	setAvatar(t, e, alex, bytes.Repeat([]byte("z"), 250))
	r = a.Do("POST", "/api/v1/artifacts", map[string]any{"title": "x", "files": []any{textFile("index.html", strings.Repeat("h", 100)), avatarFile("me.png", "alex")}})
	if r.Status != http.StatusRequestEntityTooLarge || r.ErrCode() != "too_large" {
		t.Errorf("an avatar over the limit: %d %s", r.Status, r.Body)
	}
	createArtifact(t, a, "fits", textFile("index.html", "x"), assetFile("half.txt", half.ID))
}

// TestRoomMembersHasAvatar: the members list says who has an uploaded
// avatar, for a roster page (0090).
func TestRoomMembersHasAvatar(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Hackers", blake)
	setAvatar(t, e, blake, tu.PNG(t, 4, 4))
	var out struct {
		Members []struct {
			Handle    string `json:"handle"`
			Name      string `json:"name"`
			Kind      string `json:"kind"`
			Role      string `json:"role"`
			HasAvatar bool   `json:"has_avatar"`
		} `json:"members"`
	}
	e.As(alex).Do("GET", "/api/v1/rooms/"+rm.Slug+"/members", nil).Expect(t, http.StatusOK).JSON(t, &out)
	got := map[string]bool{}
	for _, m := range out.Members {
		if m.Kind != "person" || m.Role == "" || m.Name == "" {
			t.Errorf("member %+v", m)
		}
		got[m.Handle] = m.HasAvatar
	}
	if len(got) != 2 || !got["blake"] || got["alex"] {
		t.Fatalf("has_avatar %v", got)
	}
}

// claimInstructions creates owner's agent with scopes, wakes it and
// returns the instructions its claimed run is given.
func claimInstructions(t *testing.T, e *tu.Env, owner store.Member, rm store.Room, handle string, body map[string]any) string {
	t.Helper()
	o := e.As(owner)
	body["handle"], body["runtime"] = handle, "claude"
	o.Do("POST", "/api/v1/agents", body).Expect(t, http.StatusCreated)
	o.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": handle}).Expect(t, http.StatusOK)
	_, rs := e.Key(owner, api.KeyRequest{Label: "mac-" + handle, Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac-" + handle, "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}}).
		Expect(t, http.StatusOK)
	o.Post(rm.Slug, "@"+handle+" make a page with everyone's avatar")
	var c struct {
		Run struct {
			Agent struct {
				Instructions string `json:"instructions"`
			} `json:"agent"`
		} `json:"run"`
	}
	runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c)
	return c.Run.Agent.Instructions
}

// TestRunArtifactsNote: a run is told whether it can publish artifacts,
// in the instructions Agora sends with the claim, so no kolo update is
// needed (0090).
func TestRunArtifactsNote(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	rm := e.Room(alex, "Hackers")

	off := claimInstructions(t, e, alex, rm, "dade", map[string]any{"instructions": "You are Dade.", "scopes": []string{"rooms:read", "messages:write", "assets:read", "assets:write"}})
	if !strings.HasPrefix(off, "You are Dade.\n\n## Artifacts\n\n") || !strings.Contains(off, api.ArtifactsOffNote) ||
		!strings.Contains(off, "ask your owner to enable artifacts:write") || strings.Contains(off, api.ArtifactsOnNote) {
		t.Fatalf("instructions without artifacts:write:\n%s", off)
	}
	on := claimInstructions(t, e, alex, rm, "kate", map[string]any{})
	if !strings.Contains(on, api.ArtifactsOnNote) || !strings.Contains(on, "never as an HTML attachment") || !strings.Contains(on, `"avatar": "<handle>"`) ||
		strings.Contains(on, "Artifacts are off") {
		t.Fatalf("instructions with artifacts:write:\n%s", on)
	}
	// The stored instructions are unchanged.
	var got struct {
		Agent store.Agent `json:"agent"`
	}
	e.As(alex).Do("GET", "/api/v1/agents/dade", nil).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Agent.Instructions != "You are Dade." {
		t.Fatalf("stored instructions %q", got.Agent.Instructions)
	}
}

// TestEnableAgentArtifacts: the owner's one action gives every active
// agent of theirs that lacks them artifacts:read and artifacts:write, and
// nobody else's; browser session only, and audited (0090).
func TestEnableAgentArtifacts(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	a, b := e.As(alex), e.As(blake)
	old := []string{"rooms:read", "messages:write"}
	a.Do("POST", "/api/v1/agents", map[string]any{"handle": "dade", "runtime": "claude", "scopes": old}).Expect(t, http.StatusCreated)
	a.Do("POST", "/api/v1/agents", map[string]any{"handle": "kate", "runtime": "claude", "scopes": append(old, "artifacts:read")}).Expect(t, http.StatusCreated)
	a.Do("POST", "/api/v1/agents", map[string]any{"handle": "fresh", "runtime": "claude"}).Expect(t, http.StatusCreated)
	a.Do("POST", "/api/v1/agents", map[string]any{"handle": "sleepy", "runtime": "claude", "scopes": old}).Expect(t, http.StatusCreated)
	a.Do("PATCH", "/api/v1/agents/sleepy", map[string]any{"status": "disabled"}).Expect(t, http.StatusOK)
	a.Do("POST", "/api/v1/agents", map[string]any{"handle": "gone", "runtime": "claude", "scopes": old}).Expect(t, http.StatusCreated)
	a.Do("DELETE", "/api/v1/agents/gone", nil).Expect(t, http.StatusNoContent)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "nikon", "runtime": "claude", "scopes": old}).Expect(t, http.StatusCreated)

	// Keys cannot, not even the owner's own with agents:manage.
	_, k := e.Key(alex, api.KeyRequest{Label: "admin", Scopes: []string{"rooms:read", "agents:manage"}})
	if r := e.Bearer(k).Do("POST", "/api/v1/agents/enable-artifacts", nil); r.Status != http.StatusForbidden {
		t.Fatalf("a key enables artifacts: %d %s", r.Status, r.Body)
	}

	var out struct {
		Enabled []string `json:"enabled"`
	}
	a.Do("POST", "/api/v1/agents/enable-artifacts", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if !slices.Equal(out.Enabled, []string{"dade", "kate"}) {
		t.Fatalf("enabled %v", out.Enabled)
	}
	scopes := func(c *tu.Client, h string) []string {
		var got struct {
			Agent store.Agent `json:"agent"`
		}
		c.Do("GET", "/api/v1/agents/"+h, nil).Expect(t, http.StatusOK).JSON(t, &got)
		return got.Agent.Scopes
	}
	has := func(s []string) bool {
		return slices.Contains(s, "artifacts:read") && slices.Contains(s, "artifacts:write")
	}
	if s := scopes(a, "dade"); !has(s) || !slices.Contains(s, "messages:write") || len(s) != 4 {
		t.Errorf("dade %v", s)
	}
	if s := scopes(a, "kate"); !has(s) || len(s) != 4 {
		t.Errorf("kate %v (artifacts:read must not be doubled)", s)
	}
	for _, h := range []string{"sleepy", "gone"} {
		if s := scopes(a, h); has(s) {
			t.Errorf("%s was changed: %v", h, s)
		}
	}
	if s := scopes(b, "nikon"); has(s) {
		t.Errorf("another owner's agent was changed: %v", s)
	}
	if n := artifactAudits(t, e, "agent.scopes"); n != 1 {
		t.Fatalf("audit rows %d", n)
	}
	// Again: nothing to do, nothing audited.
	a.Do("POST", "/api/v1/agents/enable-artifacts", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if len(out.Enabled) != 0 || artifactAudits(t, e, "agent.scopes") != 1 {
		t.Fatalf("second time %v", out.Enabled)
	}
}
