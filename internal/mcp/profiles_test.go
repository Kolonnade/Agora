package mcp_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestMCPAgentProfiles: the profile tools add, change, switch and remove an
// agent's profiles (0037), and a key without agents:manage does not get them.
func TestMCPAgentProfiles(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	e.As(brennan).Do("POST", "/api/v1/agents", map[string]any{"handle": "elliot", "runtime": "claude", "model": "claude-opus-5-5"}).Expect(t, http.StatusCreated)
	_, secret := e.Key(brennan, api.KeyRequest{Label: "mcp", Scopes: []string{"rooms:read", "agents:manage"}})
	cs := connect(t, e, secret)
	names := toolNames(t, cs)
	for _, n := range []string{"add_agent_profile", "update_agent_profile", "remove_agent_profile", "update_agent"} {
		if !slices.Contains(names, n) {
			t.Fatalf("no %s in %v", n, names)
		}
	}
	agent := func(s string) store.Agent {
		t.Helper()
		var out struct {
			Agent store.Agent `json:"agent"`
		}
		if err := json.Unmarshal([]byte(s), &out); err != nil {
			t.Fatalf("%v: %s", err, s)
		}
		return out.Agent
	}

	a := agent(ok(t, call(t, cs, "add_agent_profile", map[string]any{"agent": "@elliot", "name": "B", "runtime": "codex", "effort": "high"})))
	if len(a.Profiles) != 2 || a.ActiveProfile != "A" {
		t.Fatalf("after add %+v", a)
	}
	if res := call(t, cs, "add_agent_profile", map[string]any{"agent": "elliot", "runtime": "codex"}); !res.IsError || !strings.Contains(text(res, 0), "name and runtime") {
		t.Fatalf("add without a name: %s", text(res, 0))
	}
	a = agent(ok(t, call(t, cs, "update_agent", map[string]any{"agent": "elliot", "active_profile": "B"})))
	if a.ActiveProfile != "B" || a.Runtime != "codex" || a.Effort != "high" || a.Model != "" {
		t.Fatalf("after switch %+v", a)
	}
	a = agent(ok(t, call(t, cs, "update_agent_profile", map[string]any{"agent": "elliot", "profile": "B", "model": "gpt-5.5"})))
	if a.Model != "gpt-5.5" {
		t.Fatalf("editing the active profile %+v", a)
	}
	if res := call(t, cs, "remove_agent_profile", map[string]any{"agent": "elliot", "profile": "B"}); !res.IsError || !strings.Contains(text(res, 0), "active") {
		t.Fatalf("removing the active profile: %s", text(res, 0))
	}
	ok(t, call(t, cs, "update_agent", map[string]any{"agent": "elliot", "active_profile": "A"}))
	a = agent(ok(t, call(t, cs, "remove_agent_profile", map[string]any{"agent": "elliot", "profile": "B"})))
	if len(a.Profiles) != 1 || a.ActiveProfile != "A" || a.Runtime != "claude" || a.Model != "claude-opus-5-5" {
		t.Fatalf("after remove %+v", a)
	}

	// A read-only key sees the profiles in get_agent, but has no tools to change them.
	_, ro := e.Key(brennan, api.KeyRequest{Label: "ro", Scopes: []string{"rooms:read"}})
	rcs := connect(t, e, ro)
	if names := toolNames(t, rcs); slices.Contains(names, "add_agent_profile") || slices.Contains(names, "update_agent") {
		t.Fatalf("read-only key tools %v", names)
	}
	if s := ok(t, call(t, rcs, "get_agent", map[string]any{"agent": "elliot"})); !strings.Contains(s, `"active_profile": "A"`) || !strings.Contains(s, `"available"`) {
		t.Fatalf("get_agent %s", s)
	}
}
