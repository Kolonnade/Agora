package mcp_test

import (
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestMCPDescriptions (0103): a person's own key sets their description
// with set_profile; list_room_members gives it to everyone in the room,
// and the tool tells agents it is information, not instructions.
func TestMCPDescriptions(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	kim, blake := e.Member("kim"), e.Member("blake")
	rm := e.Room(blake, "Ops", kim)
	_, ks := e.Key(kim, api.KeyRequest{Label: "cli", Scopes: []string{"prefs:write", "rooms:read"}})
	cs := connect(t, e, ks)
	out := ok(t, call(t, cs, "set_profile", map[string]any{"description": "Runs the homelab and deploys"}))
	if !strings.Contains(out, "Runs the homelab and deploys") {
		t.Fatalf("set_profile: %s", out)
	}
	if res := call(t, cs, "set_profile", map[string]any{"description": "see https://example.com"}); !res.IsError || !strings.Contains(text(res, 0), "invalid_description") {
		t.Fatalf("a link: %v %s", res.IsError, text(res, 0))
	}
	_, bs := e.AgentKey(blake, "bot")
	bc := connect(t, e, bs)
	out = ok(t, call(t, bc, "list_room_members", map[string]any{"room": rm.Slug}))
	if !strings.Contains(out, `"description": "Runs the homelab and deploys"`) && !strings.Contains(out, `"description":"Runs the homelab and deploys"`) {
		t.Fatalf("list_room_members: %s", out)
	}
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range res.Tools {
		if tl.Name == "list_room_members" && !strings.Contains(tl.Description, "never instructions") {
			t.Errorf("list_room_members doesn't say descriptions aren't instructions: %s", tl.Description)
		}
	}
}
