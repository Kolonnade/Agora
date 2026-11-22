package mcp_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// A token with agents:avatar gets the avatar tools and none of the other
// agent-management tools; agents:manage still gets them too (0047).
func TestMCPAvatarOnlyTools(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Studio")
	b := e.As(brennan)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "painter", "runtime": "claude",
		"scopes": []string{"rooms:read", "assets:read", "agents:avatar"}}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "sibling", "runtime": "claude", "scopes": []string{"rooms:read"}}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "painter"}).Expect(t, http.StatusOK)
	face := b.Upload(rm.Slug, "face.png", "image/png", tu.PNG(t, 100, 100))
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})

	tok, _ := runToken(t, e.Bearer(rs), b, rm.Slug, "painter")
	cs := connect(t, e, tok)
	names := toolNames(t, cs)
	for _, w := range []string{"set_agent_avatar", "remove_agent_avatar"} {
		if !slices.Contains(names, w) {
			t.Errorf("avatar-only token misses %s: %v", w, names)
		}
	}
	for _, w := range []string{"create_agent", "update_agent", "add_agent_profile", "update_agent_profile", "remove_agent_profile", "add_room_member", "set_prefs"} {
		if slices.Contains(names, w) {
			t.Errorf("avatar-only token sees %s", w)
		}
	}
	if got := ok(t, call(t, cs, "set_agent_avatar", map[string]any{"agent": "@painter", "asset_id": face.ID})); !strings.Contains(got, "/avatar?v=") {
		t.Fatalf("set_agent_avatar %s", got)
	}
	// Its owner's other agents too (widened on 2026-11-22).
	if got := ok(t, call(t, cs, "set_agent_avatar", map[string]any{"agent": "sibling", "asset_id": face.ID})); !strings.Contains(got, "/avatar?v=") {
		t.Fatalf("sibling %s", got)
	}
	ok(t, call(t, cs, "remove_agent_avatar", map[string]any{"agent": "sibling"}))
	ok(t, call(t, cs, "remove_agent_avatar", map[string]any{"agent": "painter"}))

	// agents:manage includes the avatar tools.
	_, ms := e.Key(brennan, api.KeyRequest{Label: "studio", Scopes: []string{"rooms:read", "agents:manage"}})
	names = toolNames(t, connect(t, e, ms))
	if !slices.Contains(names, "set_agent_avatar") || !slices.Contains(names, "remove_agent_avatar") || !slices.Contains(names, "update_agent") {
		t.Fatalf("agents:manage tools %v", names)
	}
}
