package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type agentOut struct {
	Agent store.Agent `json:"agent"`
}

func profileNamed(a store.Agent, name string) (store.AgentProfile, bool) {
	for _, p := range a.Profiles {
		if p.Name == name {
			return p, true
		}
	}
	return store.AgentProfile{}, false
}

func auditHas(t *testing.T, c *tu.Client, action, target string) bool {
	t.Helper()
	var out struct {
		Entries []store.AuditEntry `json:"entries"`
	}
	c.Do("GET", "/api/v1/audit", nil).Expect(t, http.StatusOK).JSON(t, &out)
	for _, en := range out.Entries {
		if en.Action == action && strings.Contains(en.Target, target) {
			return true
		}
	}
	return false
}

// TestAgentProfiles covers 0037: a new agent starts with profile A, more can
// be added, switching changes the top-level fields and is audited, a run
// keeps the profile it was claimed with, the next run uses the new one,
// a profile whose runtime no runner reports is unavailable, and only the
// owner (or the owner's agents) can change them.
func TestAgentProfiles(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Studio", blake)
	b := e.As(brennan)

	elliot := createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude", "model": "claude-opus-5-5", "effort": "high",
		"mention_policy": "room", "scopes": []string{"rooms:read", "messages:write", "agents:manage"}})
	if elliot.ActiveProfile != "A" || len(elliot.Profiles) != 1 || !elliot.Profiles[0].Active || elliot.ActiveProfileID != elliot.Profiles[0].ID {
		t.Fatalf("new agent profiles %+v", elliot)
	}
	if p := elliot.Profiles[0]; p.Runtime != "claude" || p.Model != "claude-opus-5-5" || p.Effort != "high" {
		t.Fatalf("profile A %+v", p)
	}
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "x", "runtime": "claude", "active_profile": "B"}).Expect(t, http.StatusBadRequest)

	// Add B and C; names are unique per agent, settings are checked.
	var out agentOut
	b.Do("POST", "/api/v1/agents/elliot/profiles", map[string]any{"name": "B", "runtime": "codex", "model": "gpt-5.5", "effort": "xhigh"}).
		Expect(t, http.StatusCreated).JSON(t, &out)
	if len(out.Agent.Profiles) != 2 || out.Agent.ActiveProfile != "A" || out.Agent.Runtime != "claude" {
		t.Fatalf("after adding B %+v", out.Agent)
	}
	b.Do("POST", "/api/v1/agents/elliot/profiles", map[string]any{"name": "b", "runtime": "claude"}).Expect(t, http.StatusConflict)
	b.Do("POST", "/api/v1/agents/elliot/profiles", map[string]any{"name": "C", "runtime": "codex", "effort": "max"}).Expect(t, http.StatusBadRequest)
	b.Do("POST", "/api/v1/agents/elliot/profiles", map[string]any{"name": "C", "runtime": "gpt"}).Expect(t, http.StatusBadRequest)
	b.Do("POST", "/api/v1/agents/elliot/profiles", map[string]any{"name": "  ", "runtime": "claude"}).Expect(t, http.StatusBadRequest)
	b.Do("POST", "/api/v1/agents/elliot/profiles", map[string]any{"runtime": "claude"}).Expect(t, http.StatusBadRequest)
	b.Do("POST", "/api/v1/agents/elliot/profiles", map[string]any{"name": "local", "runtime": "opencode", "model": "lmstudio/qwen/qwen3.6-27b"}).
		Expect(t, http.StatusCreated)

	// Only the owner may change profiles.
	e.As(blake).Do("POST", "/api/v1/agents/elliot/profiles", map[string]any{"name": "Z", "runtime": "claude"}).Expect(t, http.StatusNotFound)
	e.As(blake).Do("PATCH", "/api/v1/agents/elliot", map[string]any{"active_profile": "B"}).Expect(t, http.StatusNotFound)
	_, ro := e.Key(brennan, api.KeyRequest{Label: "ro", Scopes: []string{"rooms:read"}})
	e.Bearer(ro).Do("PATCH", "/api/v1/agents/elliot", map[string]any{"active_profile": "B"}).Expect(t, http.StatusForbidden)

	// The runner reports claude only: B (codex) and local (opencode) are unavailable.
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{}, "codex": map[string]any{}}}).
		Expect(t, http.StatusOK)
	b.Do("GET", "/api/v1/agents/elliot", nil).Expect(t, http.StatusOK).JSON(t, &out)
	for name, want := range map[string]bool{"A": true, "B": true, "local": false} {
		if p, ok := profileNamed(out.Agent, name); !ok || p.Available != want {
			t.Errorf("profile %s available %v, want %v (%+v)", name, p.Available, want, out.Agent.Profiles)
		}
	}

	// A run is claimed with A; switching to B during it changes nothing for
	// that run, and is audited.
	e.As(blake).Post(rm.Slug, "@elliot first")
	c := claim(t, runner)
	if c == nil || c.Run.Agent.Runtime != "claude" || c.Run.Agent.ActiveProfile != "A" || c.Run.Agent.Model != "claude-opus-5-5" {
		t.Fatalf("first claim %+v", c)
	}
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"active_profile": "b"}).Expect(t, http.StatusOK).JSON(t, &out)
	if a := out.Agent; a.ActiveProfile != "B" || a.Runtime != "codex" || a.Model != "gpt-5.5" || a.Effort != "xhigh" || a.Instructions != elliot.Instructions {
		t.Fatalf("after switching %+v", a)
	}
	if !auditHas(t, b, "agent.profile.switch", "@elliot: A → B (codex, gpt-5.5, xhigh)") {
		t.Error("switch not audited")
	}
	e.As(blake).Post(rm.Slug, "@elliot second")
	if c2 := claim(t, runner); c2 != nil {
		t.Fatalf("claimed a second run while the first runs: %+v", c2.Run)
	}
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	c = claim(t, runner)
	if c == nil || c.Run.Agent.Runtime != "codex" || c.Run.Agent.ActiveProfile != "B" || c.Run.Agent.Model != "gpt-5.5" {
		t.Fatalf("second claim %+v", c)
	}
	bID := c.Run.Agent.ActiveProfileID

	// The run's agent (agents:manage) may switch itself back to A by id,
	// and the owner's log shows it.
	tok := e.Bearer(c.Run.Token)
	a, _ := profileNamed(out.Agent, "A")
	tok.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"active_profile": a.ID}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Agent.ActiveProfile != "A" || out.Agent.Runtime != "claude" {
		t.Fatalf("agent switching itself %+v", out.Agent)
	}
	if !auditHas(t, b, "agent.profile.switch", "by @elliot on @elliot: B → A") {
		t.Error("agent's switch not in the owner's log")
	}
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)

	// Top-level runtime, model and effort change the active profile.
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"model": "claude-sonnet-5-5"}).Expect(t, http.StatusOK).JSON(t, &out)
	if p, _ := profileNamed(out.Agent, "A"); p.Model != "claude-sonnet-5-5" || out.Agent.Model != "claude-sonnet-5-5" {
		t.Fatalf("model change did not reach profile A: %+v", out.Agent)
	}
	// Switching with settings changes the profile switched to.
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"active_profile": "B", "effort": "low"}).Expect(t, http.StatusOK).JSON(t, &out)
	if p, _ := profileNamed(out.Agent, "B"); out.Agent.ActiveProfile != "B" || p.Effort != "low" || out.Agent.Effort != "low" {
		t.Fatalf("switch with effort %+v", out.Agent)
	}
	if p, _ := profileNamed(out.Agent, "A"); p.Effort != "high" {
		t.Fatalf("profile A changed by B's effort: %+v", p)
	}
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"active_profile": "nope"}).Expect(t, http.StatusNotFound)

	// Editing the active profile moves the agent; editing another does not.
	b.Do("PATCH", "/api/v1/agents/elliot/profiles/"+bID, map[string]any{"runtime": "claude"}).Expect(t, http.StatusOK).JSON(t, &out)
	if p, _ := profileNamed(out.Agent, "B"); p.Runtime != "claude" || p.Model != "" || p.Effort != "" || out.Agent.Runtime != "claude" || out.Agent.Model != "" {
		t.Fatalf("editing the active profile %+v", out.Agent)
	}
	b.Do("PATCH", "/api/v1/agents/elliot/profiles/local", map[string]any{"name": "Local", "effort": "high"}).Expect(t, http.StatusOK).JSON(t, &out)
	if p, ok := profileNamed(out.Agent, "Local"); !ok || p.Effort != "high" || out.Agent.Runtime != "claude" {
		t.Fatalf("editing another profile %+v", out.Agent)
	}
	b.Do("PATCH", "/api/v1/agents/elliot/profiles/Local", map[string]any{"name": "a"}).Expect(t, http.StatusConflict)
	if !auditHas(t, b, "agent.profile.update", "@elliot: local (opencode") {
		t.Error("profile edit not audited")
	}

	// The active profile can't be removed; another can.
	b.Do("DELETE", "/api/v1/agents/elliot/profiles/B", nil).Expect(t, http.StatusConflict)
	b.Do("DELETE", "/api/v1/agents/elliot/profiles/Local", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if len(out.Agent.Profiles) != 2 {
		t.Fatalf("after removing Local %+v", out.Agent.Profiles)
	}
	b.Do("DELETE", "/api/v1/agents/elliot/profiles/Local", nil).Expect(t, http.StatusNotFound)

	// At most store.MaxProfiles.
	for i := len(out.Agent.Profiles); i < store.MaxProfiles; i++ {
		b.Do("POST", "/api/v1/agents/elliot/profiles", map[string]any{"name": "p" + string(rune('0'+i)), "runtime": "claude"}).Expect(t, http.StatusCreated)
	}
	b.Do("POST", "/api/v1/agents/elliot/profiles", map[string]any{"name": "one-too-many", "runtime": "claude"}).Expect(t, http.StatusBadRequest)
}
