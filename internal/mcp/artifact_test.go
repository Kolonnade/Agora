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
	if made.Version != 1 || made.Artifact.Owner.ID != brennan.ID || made.Artifact.CreatedBy.Handle != "elliot" || made.URL != e.URL+"/a/"+made.Artifact.ID {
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
