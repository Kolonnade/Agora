package mcp_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestMCPSetProfile (0046): a person's key changes their name and handle; a
// hosted agent changes its owner's name when asked, never the handle.
func TestMCPSetProfile(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Studio", blake)
	b := e.As(brennan)
	_, key := e.Key(brennan, api.KeyRequest{Label: "cli", Scopes: []string{"rooms:read", "prefs:write"}})
	cs := connect(t, e, key)
	if !slices.Contains(toolNames(t, cs), "set_profile") {
		t.Fatal("set_profile not listed for a key with prefs:write")
	}
	if got := ok(t, call(t, cs, "set_profile", map[string]any{"handle": "bren"})); !strings.Contains(got, `"to": "bren"`) {
		t.Fatalf("set_profile handle %s", got)
	}
	_, ro := e.Key(brennan, api.KeyRequest{Label: "ro", Preset: "read-only"})
	if slices.Contains(toolNames(t, connect(t, e, ro)), "set_profile") {
		t.Fatal("set_profile listed without prefs:write")
	}

	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "elliot", "runtime": "claude", "mention_policy": "room",
		"scopes": []string{"rooms:read", "messages:write", "prefs:write"}}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	tok, _ := runToken(t, e.Bearer(rs), b, rm.Slug, "elliot")
	acs := connect(t, e, tok)
	res := call(t, acs, "set_profile", map[string]any{"handle": "mallory"})
	if !res.IsError || !strings.Contains(text(res, 0), "handle_not_for_agents") {
		t.Fatalf("agent handle change %+v %s", res, text(res, 0))
	}
	if got := ok(t, call(t, acs, "set_profile", map[string]any{"name": "Bren"})); !strings.Contains(got, `"to": "Bren"`) {
		t.Fatalf("agent name change %s", got)
	}
}
