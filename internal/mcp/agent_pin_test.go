package mcp_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestMCPAgentRunnerPin: update_agent's runner pins an agent to one of its
// owner's runners, any unpins it, and an unknown runner is refused (0067).
func TestMCPAgentRunnerPin(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	e.As(brennan).Do("POST", "/api/v1/agents", map[string]any{"handle": "dennis", "runtime": "opencode"}).Expect(t, http.StatusCreated)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "pi", Preset: "runner"})
	e.Bearer(rs).Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "yoyo", "runtimes": map[string]any{"opencode": map[string]any{"version": "1"}},
		"environment": map[string]any{"os": "linux", "arch": "arm64", "cpus": 4, "memory_mb": 8192, "sandbox": "bwrap", "network": "open", "tools": []string{"git"}},
		"notes":       "Raspberry Pi 5; no Postgres"}).Expect(t, http.StatusOK)
	_, secret := e.Key(brennan, api.KeyRequest{Label: "mcp", Scopes: []string{"rooms:read", "agents:manage"}})
	cs := connect(t, e, secret)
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
	a := agent(ok(t, call(t, cs, "update_agent", map[string]any{"agent": "dennis", "runner": "yoyo"})))
	if !a.Runner.Pinned || a.Runner.Name != "yoyo" || !a.Runner.Online || a.Runner.Notes != "Raspberry Pi 5; no Postgres" ||
		a.Runner.Environment == nil || a.Runner.Environment.Arch != "arm64" {
		t.Fatalf("pinned %+v", a.Runner)
	}
	if res := call(t, cs, "update_agent", map[string]any{"agent": "dennis", "runner": "nope"}); !res.IsError || !strings.Contains(text(res, 0), "no runner named nope") {
		t.Fatalf("unknown runner: %s", text(res, 0))
	}
	a = agent(ok(t, call(t, cs, "update_agent", map[string]any{"agent": "dennis", "runner": "any"})))
	if a.Runner.Pinned {
		t.Fatalf("unpinned %+v", a.Runner)
	}
}
