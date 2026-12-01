package mcp_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/mcp"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// profileSession serves a profile the way kolo's runner does for a run:
// in-process, with a caller that adds the key itself.
func profileSession(t *testing.T, e *tu.Env, secret string, scopes []string, p mcp.Profile) *sdk.ClientSession {
	t.Helper()
	srv := mcp.BuildProfile(client.New(e.URL, secret).Caller(), scopes, "test", nil, p)
	ct, st := sdk.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "profile"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// A run's profile lists a few tools; agora_read and agora_call reach the
// others its scopes allow, with the same checks, and never more (0117).
func TestToolProfileAndFallback(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	rm := e.Room(alex, "Studio")
	scopes := []string{"rooms:read", "messages:write", "artifacts:read", "artifacts:write"}
	_, sec := e.Key(alex, api.KeyRequest{Label: "run", Scopes: scopes})
	cs := profileSession(t, e, sec, scopes, mcp.ProfileCore)

	names := toolNames(t, cs)
	for _, want := range []string{"post_message", "read_room", "agora_read", "agora_call"} {
		if !slices.Contains(names, want) {
			t.Errorf("core lacks %s: %v", want, names)
		}
	}
	for _, not := range []string{"create_artifact", "list_rooms", "whoami"} {
		if slices.Contains(names, not) {
			t.Errorf("core lists %s", not)
		}
	}

	idx := ok(t, call(t, cs, "agora_read", map[string]any{}))
	if !strings.Contains(idx, "create_artifact") || !strings.Contains(idx, "list_rooms") || strings.Contains(idx, "create_agent") {
		t.Errorf("index:\n%s", idx)
	}
	one := ok(t, call(t, cs, "agora_read", map[string]any{"tool": "create_artifact"}))
	if !strings.Contains(one, "inputSchema") || !strings.Contains(one, "index.html") {
		t.Errorf("create_artifact:\n%s", one)
	}

	// A tool outside the profile runs through agora_call.
	out := ok(t, call(t, cs, "agora_call", map[string]any{"tool": "create_artifact", "arguments": map[string]any{
		"title": "Hello", "room": rm.Slug, "files": []map[string]any{{"path": "index.html", "content": "<h1>hi</h1>"}}}}))
	if !strings.Contains(out, "/a/") {
		t.Errorf("create_artifact through agora_call: %s", out)
	}
	if out := ok(t, call(t, cs, "agora_call", map[string]any{"tool": "list_rooms"})); !strings.Contains(out, rm.Slug) {
		t.Errorf("list_rooms: %s", out)
	}
	// Its arguments are checked against the tool's schema.
	if res := call(t, cs, "agora_call", map[string]any{"tool": "list_rooms", "arguments": map[string]any{"bogus": 1}}); !res.IsError {
		t.Errorf("unknown argument accepted: %s", text(res, 0))
	}
	if res := call(t, cs, "agora_call", map[string]any{"tool": "create_artifact", "arguments": map[string]any{"title": "x"}}); !res.IsError {
		t.Errorf("missing files accepted: %s", text(res, 0))
	}
	// 0130: models that can't send a nested object pass the parameters
	// next to tool, or arguments as a JSON string.
	flat := call(t, cs, "agora_call", map[string]any{"tool": "create_artifact", "title": "Flat", "room": rm.Slug, "files": []map[string]any{{"path": "index.html", "content": "<h1>flat</h1>"}}})
	if flat.IsError || !strings.Contains(text(flat, 0), "/a/") {
		t.Errorf("flat create_artifact: %s", text(flat, 0))
	}
	str := call(t, cs, "agora_call", map[string]any{"tool": "create_artifact", "arguments": `{"title":"Str","room":"` + rm.Slug + `","files":[{"path":"index.html","content":"<p>s</p>"}]}`})
	if str.IsError || !strings.Contains(text(str, 0), "/a/") {
		t.Errorf("string arguments: %s", text(str, 0))
	}
	// A wrong call says how to make it right.
	if res := call(t, cs, "agora_call", map[string]any{"tool": "create_artifact"}); !res.IsError || !strings.Contains(text(res, 0), "Pass create_artifact's parameters in arguments") || !strings.Contains(text(res, 0), `"files"`) {
		t.Errorf("hint: %s", text(res, 0))
	}
	if res := call(t, cs, "agora_call", map[string]any{"arguments": map[string]any{}}); !res.IsError || !strings.Contains(text(res, 0), "needs tool") {
		t.Errorf("no tool: %s", text(res, 0))
	}
	// Scope parity: what the key can't call directly it can't call here.
	for _, tool := range []string{"create_agent", "get_prefs", "no_such_tool"} {
		if res := call(t, cs, "agora_call", map[string]any{"tool": tool, "arguments": map[string]any{}}); !res.IsError {
			t.Errorf("%s through agora_call: %s", tool, text(res, 0))
		}
		if res := call(t, cs, "agora_read", map[string]any{"tool": tool}); !res.IsError {
			t.Errorf("agora_read %s: %s", tool, text(res, 0))
		}
	}

	// full lists every scoped tool and no fallback.
	full := toolNames(t, profileSession(t, e, sec, scopes, mcp.ProfileFull))
	if !slices.Contains(full, "create_artifact") || slices.Contains(full, "agora_call") {
		t.Errorf("full: %v", full)
	}
}

// Every profile is narrower than the next, and core stays small.
func TestToolProfileSizes(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	var all []string
	for _, s := range []string{"rooms:read", "rooms:create", "rooms:manage", "rooms:delete", "messages:write", "tasks:write", "teams:manage", "teams:instruct",
		"assets:read", "assets:write", "artifacts:read", "artifacts:write", "artifacts:share", "agents:manage", "agents:avatar", "prefs:write"} {
		all = append(all, s)
	}
	_, sec := e.Key(alex, api.KeyRequest{Label: "all", Scopes: all})
	prev := 0
	for _, name := range mcp.ProfileNames() {
		p, _ := mcp.ParseProfile(name)
		res, err := profileSession(t, e, sec, all, p).ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		chars := 0
		for _, tl := range res.Tools {
			b, _ := json.Marshal(tl)
			chars += len(b)
		}
		t.Logf("%-8s %2d tools, about %5d tokens", name, len(res.Tools), chars/4)
		if len(res.Tools) <= prev && name != "full" {
			t.Errorf("%s lists %d tools, not more than the narrower profile's %d", name, len(res.Tools), prev)
		}
		prev = len(res.Tools)
		if name == "chat" && chars/4 > 3500 {
			t.Errorf("chat costs about %d tokens; the goal is under 3,500", chars/4)
		}
	}
}
