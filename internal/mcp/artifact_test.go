package mcp_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

var artifactTools = []string{"create_artifact", "update_artifact", "get_artifact", "list_artifacts", "read_artifact_file"}

// A hosted agent publishes and updates an artifact through MCP (0075): it
// belongs to the agent's owner, a stale base_version is refused, and the
// files read back as text or base64.
func TestMCPArtifactTools(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Studio")
	b := e.As(brennan)
	// Default scopes: new hosted agents get artifacts:read and :write.
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "elliot", "runtime": "claude", "mention_policy": "room"}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	tok, _ := runToken(t, e.Bearer(rs), b, rm.Slug, "elliot")
	cs := connect(t, e, tok)
	names := toolNames(t, cs)
	for _, w := range artifactTools {
		if !slices.Contains(names, w) {
			t.Fatalf("hosted agent misses %s: %v", w, names)
		}
	}
	// Read-only tools are annotated so; the writes are not.
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range res.Tools {
		ro := tl.Annotations != nil && tl.Annotations.ReadOnlyHint
		switch tl.Name {
		case "get_artifact", "list_artifacts", "read_artifact_file":
			if !ro {
				t.Errorf("%s is not annotated read-only", tl.Name)
			}
		case "create_artifact", "update_artifact":
			if ro {
				t.Errorf("%s is annotated read-only", tl.Name)
			}
		}
	}

	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nfake"))
	var made struct {
		Artifact store.Artifact `json:"artifact"`
		URL      string         `json:"url"`
		Version  int            `json:"version"`
	}
	if err := json.Unmarshal([]byte(ok(t, call(t, cs, "create_artifact", map[string]any{"title": "Dashboard", "files": []any{
		map[string]any{"path": "index.html", "content": "<h1>Hi</h1>"},
		map[string]any{"path": "logo.png", "content_base64": png},
	}}))), &made); err != nil {
		t.Fatal(err)
	}
	if made.Version != 1 || made.Artifact.Owner.ID != brennan.ID || made.Artifact.CreatedBy.Handle != "elliot" || made.URL != e.URL+"/a/"+shortid.Of(made.Artifact.ID) {
		t.Fatalf("create_artifact %+v", made)
	}
	id := made.Artifact.ID

	if got := ok(t, call(t, cs, "update_artifact", map[string]any{"artifact_id": id, "base_version": 1,
		"files": []any{map[string]any{"path": "index.html", "content": "<h1>Hello</h1>"}}})); !strings.Contains(got, `"version": 2`) {
		t.Fatalf("update_artifact %s", got)
	}
	stale := call(t, cs, "update_artifact", map[string]any{"artifact_id": id, "base_version": 1, "title": "Late"})
	if !stale.IsError || !strings.Contains(text(stale, 0), "stale_version") || !strings.Contains(text(stale, 0), `"current_version":2`) {
		t.Fatalf("stale update %+v %s", stale, text(stale, 0))
	}
	if got := ok(t, call(t, cs, "get_artifact", map[string]any{"artifact_id": id, "version": 1})); !strings.Contains(got, `"logo.png"`) || !strings.Contains(got, `"version": 1`) {
		t.Fatalf("get_artifact %s", got)
	}
	if got := ok(t, call(t, cs, "list_artifacts", map[string]any{})); !strings.Contains(got, id) {
		t.Fatalf("list_artifacts %s", got)
	}
	page := call(t, cs, "read_artifact_file", map[string]any{"artifact_id": id})
	if ok(t, page); text(page, 1) != "<h1>Hello</h1>" {
		t.Fatalf("read_artifact_file index %q", text(page, 1))
	}
	if got := ok(t, call(t, cs, "read_artifact_file", map[string]any{"artifact_id": id, "path": "index.html", "version": 1})); !strings.Contains(got, `"version": "1"`) {
		t.Fatalf("read v1 %s", got)
	}
	if got := ok(t, call(t, cs, "read_artifact_file", map[string]any{"artifact_id": id, "path": "logo.png"})); !strings.Contains(got, `"content_base64": "`+png+`"`) {
		t.Fatalf("read logo %s", got)
	}

	// The owner sees it in the browser; nobody else does.
	b.Do("GET", "/api/v1/artifacts/"+id, nil).Expect(t, http.StatusOK)
	e.As(blake).Do("GET", "/api/v1/artifacts/"+id, nil).Expect(t, http.StatusNotFound)

	// A key without the artifact scopes is not offered the tools.
	_, preset := e.AgentKey(brennan, "bot")
	names = toolNames(t, connect(t, e, preset))
	for _, w := range artifactTools {
		if slices.Contains(names, w) {
			t.Errorf("agent preset key sees %s", w)
		}
	}
	_, ro := e.Key(brennan, api.KeyRequest{Label: "ro", Scopes: []string{"artifacts:read"}})
	names = toolNames(t, connect(t, e, ro))
	if !slices.Contains(names, "get_artifact") || slices.Contains(names, "create_artifact") || slices.Contains(names, "update_artifact") {
		t.Errorf("artifacts:read key tools %v", names)
	}
}

// A hosted agent with artifacts:share publishes in its room and shares,
// lists and revokes access to its owner's artifacts through MCP; another
// owner's artifact is not found. Without the scope it isn't offered the
// share tools (0076).
func TestMCPArtifactSharing(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake, casey := e.Member("brennan"), e.Member("blake"), e.Member("casey")
	rm := e.Room(brennan, "Studio", blake)
	b := e.As(brennan)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "elliot", "runtime": "claude", "mention_policy": "room",
		"scopes": []string{"rooms:read", "messages:write", "artifacts:read", "artifacts:write", "artifacts:share"}}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	tok, _ := runToken(t, e.Bearer(rs), b, rm.Slug, "elliot")
	cs := connect(t, e, tok)

	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, tl := range res.Tools {
		ro := tl.Annotations != nil && tl.Annotations.ReadOnlyHint
		seen[tl.Name] = true
		switch tl.Name {
		case "list_artifact_access":
			if !ro {
				t.Errorf("%s is not annotated read-only", tl.Name)
			}
		case "share_artifact", "unshare_artifact", "set_artifact_public":
			if ro {
				t.Errorf("%s is annotated read-only", tl.Name)
			}
		}
	}
	for _, w := range []string{"share_artifact", "unshare_artifact", "list_artifact_access", "set_artifact_public"} {
		if !seen[w] {
			t.Fatalf("agent with artifacts:share misses %s", w)
		}
	}

	var made struct {
		Artifact store.Artifact `json:"artifact"`
	}
	if err := json.Unmarshal([]byte(ok(t, call(t, cs, "create_artifact", map[string]any{"title": "Board", "room": rm.Slug,
		"files": []any{map[string]any{"path": "index.html", "content": "<h1>Board</h1>"}}}))), &made); err != nil {
		t.Fatal(err)
	}
	id := made.Artifact.ID
	// Made in the room: its members can open it.
	e.As(blake).Do("GET", "/api/v1/artifacts/"+id, nil).Expect(t, http.StatusOK)
	e.As(casey).Do("GET", "/api/v1/artifacts/"+id, nil).Expect(t, http.StatusNotFound)

	var g struct {
		Grant store.ArtifactGrant `json:"grant"`
	}
	if err := json.Unmarshal([]byte(ok(t, call(t, cs, "share_artifact", map[string]any{"artifact_id": id, "member": "casey", "role": "editor"}))), &g); err != nil {
		t.Fatal(err)
	}
	if g.Grant.Role != "editor" || g.Grant.Member == nil || g.Grant.Member.ID != casey.ID {
		t.Fatalf("share_artifact %+v", g)
	}
	e.As(casey).Do("GET", "/api/v1/artifacts/"+id, nil).Expect(t, http.StatusOK)
	if got := ok(t, call(t, cs, "list_artifact_access", map[string]any{"artifact_id": id})); !strings.Contains(got, g.Grant.ID) || !strings.Contains(got, `"kind": "room"`) {
		t.Fatalf("list_artifact_access %s", got)
	}
	ok(t, call(t, cs, "unshare_artifact", map[string]any{"artifact_id": id, "grant_id": g.Grant.ID}))
	e.As(casey).Do("GET", "/api/v1/artifacts/"+id, nil).Expect(t, http.StatusNotFound)

	// Someone else's artifact: not found.
	var theirs struct {
		Artifact store.Artifact `json:"artifact"`
	}
	e.As(blake).Do("POST", "/api/v1/artifacts", map[string]any{"title": "Blake's", "files": []any{map[string]any{"path": "index.html", "content": "b"}}}).
		Expect(t, http.StatusCreated).JSON(t, &theirs)
	nf := call(t, cs, "share_artifact", map[string]any{"artifact_id": theirs.Artifact.ID, "member": "casey"})
	if !nf.IsError || !strings.Contains(text(nf, 0), "404") && !strings.Contains(text(nf, 0), "not_found") {
		t.Fatalf("share someone else's: %s", text(nf, 0))
	}

	// set_artifact_public (0092): on its owner's artifact, yes, by the
	// short id too; on someone else's, not found.
	if got := ok(t, call(t, cs, "set_artifact_public", map[string]any{"artifact_id": shortid.Of(id), "public": true})); !strings.Contains(got, `"public": true`) {
		t.Fatalf("set_artifact_public %s", got)
	}
	var got struct {
		Artifact store.Artifact `json:"artifact"`
	}
	e.As(brennan).Do("GET", "/api/v1/artifacts/"+id, nil).Expect(t, http.StatusOK).JSON(t, &got)
	if !got.Artifact.Public {
		t.Fatal("not public after set_artifact_public")
	}
	ok(t, call(t, cs, "set_artifact_public", map[string]any{"artifact_id": id, "public": false}))
	if nf := call(t, cs, "set_artifact_public", map[string]any{"artifact_id": theirs.Artifact.ID, "public": true}); !nf.IsError {
		t.Fatalf("set_artifact_public on someone else's: %s", text(nf, 0))
	}

	// The default agent scopes don't include artifacts:share.
	_, key := e.Key(brennan, api.KeyRequest{Label: "rw", Scopes: []string{"artifacts:read", "artifacts:write"}})
	names := toolNames(t, connect(t, e, key))
	if slices.Contains(names, "share_artifact") || slices.Contains(names, "unshare_artifact") || slices.Contains(names, "set_artifact_public") || !slices.Contains(names, "list_artifact_access") {
		t.Errorf("artifacts:read/write key tools %v", names)
	}
}

// A hosted agent deletes, lists and restores its owner's artifact through
// MCP (0077); delete and restore are write tools, the list read-only.
func TestMCPArtifactDeletion(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Studio")
	b := e.As(brennan)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "elliot", "runtime": "claude", "mention_policy": "room"}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	tok, _ := runToken(t, e.Bearer(rs), b, rm.Slug, "elliot")
	cs := connect(t, e, tok)

	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, tl := range res.Tools {
		ro := tl.Annotations != nil && tl.Annotations.ReadOnlyHint
		switch tl.Name {
		case "list_pending_artifact_deletions":
			seen++
			if !ro {
				t.Errorf("%s is not annotated read-only", tl.Name)
			}
		case "delete_artifact", "restore_artifact":
			seen++
			if ro {
				t.Errorf("%s is annotated read-only", tl.Name)
			}
		}
	}
	if seen != 3 {
		t.Fatalf("deletion tools offered: %d of 3", seen)
	}

	var made struct {
		Artifact store.Artifact `json:"artifact"`
	}
	if err := json.Unmarshal([]byte(ok(t, call(t, cs, "create_artifact", map[string]any{"title": "Old page", "files": []any{
		map[string]any{"path": "index.html", "content": "<h1>Old</h1>"}}}))), &made); err != nil {
		t.Fatal(err)
	}
	id := made.Artifact.ID
	if out := ok(t, call(t, cs, "delete_artifact", map[string]any{"artifact_id": id})); !strings.Contains(out, `"delete_at"`) || !strings.Contains(out, "pending_delete") {
		t.Fatalf("delete_artifact %s", out)
	}
	if r := call(t, cs, "get_artifact", map[string]any{"artifact_id": id}); !r.IsError {
		t.Fatal("get_artifact finds a pending artifact")
	}
	if out := ok(t, call(t, cs, "list_pending_artifact_deletions", map[string]any{})); !strings.Contains(out, id) {
		t.Fatalf("pending list %s", out)
	}
	if out := ok(t, call(t, cs, "list_artifacts", map[string]any{})); strings.Contains(out, id) {
		t.Fatalf("list_artifacts still lists it: %s", out)
	}
	ok(t, call(t, cs, "restore_artifact", map[string]any{"artifact_id": id}))
	ok(t, call(t, cs, "get_artifact", map[string]any{"artifact_id": id}))
	if r := call(t, cs, "restore_artifact", map[string]any{"artifact_id": id}); !r.IsError || !strings.Contains(text(r, 0), "not_pending") {
		t.Fatalf("restore again: %v", r)
	}
}
