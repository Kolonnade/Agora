package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// An agent asked for a page with everyone's avatars (0090): the guidance
// says a page is an artifact, not an HTML attachment; list_room_members
// says who has an avatar; and create_artifact copies them in.
func TestMCPArtifactAvatars(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, joey := e.Member("brennan"), e.Member("joey")
	rm := e.Room(brennan, "Hackers", joey)
	png := tu.PNG(t, 6, 6)
	if err := e.Store.SetAvatar(context.Background(), joey.ID, png); err != nil {
		t.Fatal(err)
	}
	b := e.As(brennan)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "dade", "runtime": "claude", "mention_policy": "room"}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "dade"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	tok, _ := runToken(t, e.Bearer(rs), b, rm.Slug, "dade")
	cs := connect(t, e, tok)

	// The instructions and the tools that post and attach say so.
	ins := cs.InitializeResult().Instructions
	if !strings.Contains(ins, "create_artifact") || !strings.Contains(ins, "never as an HTML attachment") || strings.Contains(ins, "Artifacts are off") {
		t.Errorf("instructions with artifacts:write:\n%s", ins)
	}
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range res.Tools {
		switch tl.Name {
		case "post_message", "reply", "upload_asset":
			if !strings.Contains(tl.Description, "publish it as an artifact with create_artifact") || !strings.Contains(tl.Description, "Never attach an HTML file") {
				t.Errorf("%s: %s", tl.Name, tl.Description)
			}
		case "create_artifact":
			raw, _ := json.Marshal(tl.InputSchema)
			if !strings.Contains(tl.Description, "never an HTML attachment") || !strings.Contains(tl.Description, `"avatar": "joey"`) || !strings.Contains(tl.Description, "get_agent_guide") ||
				!strings.Contains(string(raw), `"avatar"`) || !strings.Contains(string(raw), `"asset"`) {
				t.Errorf("create_artifact: %s\n%s", tl.Description, raw)
			}
		case "list_room_members":
			if !strings.Contains(tl.Description, "has_avatar") {
				t.Errorf("list_room_members: %s", tl.Description)
			}
		}
	}

	// list_room_members gives has_avatar.
	var members struct {
		Members []struct {
			Handle    string `json:"handle"`
			Kind      string `json:"kind"`
			HasAvatar bool   `json:"has_avatar"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(ok(t, call(t, cs, "list_room_members", map[string]any{"room": rm.Slug}))), &members); err != nil {
		t.Fatal(err)
	}
	with := map[string]bool{}
	for _, m := range members.Members {
		with[m.Handle] = m.HasAvatar
	}
	if !with["joey"] || with["brennan"] || with["dade"] || len(with) != 3 {
		t.Fatalf("has_avatar %v", with)
	}

	// One create_artifact with an avatar entry: the bytes land in the page.
	var made struct {
		Artifact store.Artifact `json:"artifact"`
	}
	if err := json.Unmarshal([]byte(ok(t, call(t, cs, "create_artifact", map[string]any{"title": "Hackers", "room": rm.Slug, "files": []any{
		map[string]any{"path": "index.html", "content": `<h1>Hackers</h1><img src="avatars/joey.png">`},
		map[string]any{"path": "avatars/joey.png", "avatar": "joey"},
	}}))), &made); err != nil {
		t.Fatal(err)
	}
	r := b.Do("GET", "/api/v1/artifacts/"+made.Artifact.ID+"/file?path=avatars/joey.png", nil).Expect(t, http.StatusOK)
	if !bytes.Equal(r.Body, png) || r.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("copied avatar: %d bytes, %s", len(r.Body), r.Header.Get("Content-Type"))
	}
	// A member without one is a clear error.
	none := call(t, cs, "create_artifact", map[string]any{"title": "x", "files": []any{
		map[string]any{"path": "index.html", "content": "x"}, map[string]any{"path": "b.png", "avatar": "brennan"}}})
	if !none.IsError || !strings.Contains(text(none, 0), "no_avatar") {
		t.Fatalf("no avatar: %s", text(none, 0))
	}
}

// Without artifacts:write, the instructions say artifacts are off and to
// ask the owner, rather than attach HTML (0090).
func TestMCPArtifactsOffNote(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	_, k := e.Key(alex, api.KeyRequest{Label: "old", Scopes: []string{"rooms:read", "messages:write", "assets:write"}})
	ins := connect(t, e, k).InitializeResult().Instructions
	if !strings.Contains(ins, "Artifacts are off for you") || !strings.Contains(ins, "ask your owner to enable artifacts:write") ||
		!strings.Contains(ins, "do not attach an HTML file") {
		t.Errorf("instructions without artifacts:write:\n%s", ins)
	}
}
