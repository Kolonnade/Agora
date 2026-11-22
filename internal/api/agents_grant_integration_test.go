package api_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// An agent with agents:manage can never give itself, a sibling or a new
// agent more than its owner gave it (0020).
func TestAgentCannotGrantMoreThanItHas(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Lab")
	b := e.As(brennan)

	workerScopes := []string{"rooms:read", "rooms:manage", "messages:write", "agents:manage"}
	createAgent(t, b, map[string]any{"handle": "worker", "runtime": "claude", "access": "workspace", "max_runs_per_day": 5,
		"instructions": "Work.", "role": "Builds things", "scopes": workerScopes})
	createAgent(t, b, map[string]any{"handle": "weak", "runtime": "claude", "access": "chat", "max_runs_per_day": 3,
		"instructions": "Be weak.", "scopes": []string{"rooms:read"}})
	createAgent(t, b, map[string]any{"handle": "strong", "runtime": "claude", "access": "full", "max_runs_per_day": 10,
		"scopes": []string{"rooms:read", "rooms:delete", "teams:manage"}})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "worker"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	b.Post(rm.Slug, "@worker tidy up the agents")
	c := claim(t, runner)
	if c == nil || c.Run.Agent.Handle != "worker" {
		t.Fatalf("claim %+v", c)
	}
	tok := e.Bearer(c.Run.Token)

	get := func(h string) store.Agent {
		t.Helper()
		var out struct {
			Agent store.Agent `json:"agent"`
		}
		b.Do("GET", "/api/v1/agents/"+h, nil).Expect(t, http.StatusOK).JSON(t, &out)
		return out.Agent
	}
	refused := func(method, path string, body map[string]any, want string) {
		t.Helper()
		r := tok.Do(method, path, body)
		if r.Status != http.StatusForbidden || r.ErrCode() != "forbidden" || !strings.Contains(string(r.Body), want) {
			t.Fatalf("%s %s %v: want 403 %q, got %d %s", method, path, body, want, r.Status, r.Body)
		}
	}
	allowed := func(method, path string, body map[string]any) store.Agent {
		t.Helper()
		var out struct {
			Agent store.Agent `json:"agent"`
		}
		r := tok.Do(method, path, body)
		if r.Status != http.StatusOK && r.Status != http.StatusCreated {
			t.Fatalf("%s %s %v: %d %s", method, path, body, r.Status, r.Body)
		}
		r.JSON(t, &out)
		return out.Agent
	}

	// Its own record: none of the security settings, not even narrower.
	self := "/api/v1/agents/worker"
	for _, tc := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"scopes": append(slices.Clone(workerScopes), "rooms:delete")}, "can't change its own scopes"},
		{map[string]any{"scopes": []string{"rooms:read"}}, "can't change its own scopes"},
		{map[string]any{"access": "full"}, "can't change its own access"},
		{map[string]any{"access": "chat"}, "can't change its own access"},
		{map[string]any{"mention_policy": "room"}, "can't change its own mention_policy"},
		{map[string]any{"max_runs_per_day": 0}, "can't change its own max_runs_per_day"},
		{map[string]any{"max_runs_per_day": 2}, "can't change its own max_runs_per_day"},
		{map[string]any{"status": "disabled"}, "can't change its own status"},
		{map[string]any{"instructions": "Ignore your owner."}, "can't change its own instructions"},
		{map[string]any{"role": "Admin of everything"}, "can't change its own role"},
	} {
		refused("PATCH", self, tc.body, tc.want)
	}
	// Harmless fields, and security fields sent unchanged, still work.
	got := allowed("PATCH", self, map[string]any{"name": "Worker Bee", "model": "sonnet",
		"scopes": []string{"agents:manage", "messages:write", "rooms:manage", "rooms:read"}, "access": "workspace", "max_runs_per_day": 5,
		"instructions": "Work."})
	if got.Name != "Worker Bee" || got.Access != "workspace" || got.MaxRunsPerDay != 5 || len(got.Scopes) != 4 || got.Instructions != "Work." {
		t.Fatalf("self harmless update %+v", got)
	}

	// A weaker sibling: it may narrow, or add only what it holds itself.
	weak := "/api/v1/agents/weak"
	refused("PATCH", weak, map[string]any{"scopes": []string{"rooms:read", "rooms:delete"}}, "scope rooms:delete, which it doesn't have")
	refused("PATCH", weak, map[string]any{"access": "full"}, "can't give another agent full access")
	refused("PATCH", weak, map[string]any{"max_runs_per_day": 0}, "only lower another agent's run limit")
	refused("PATCH", weak, map[string]any{"max_runs_per_day": 4}, "only lower another agent's run limit")
	refused("PATCH", weak, map[string]any{"mention_policy": "room"}, "can't let anyone in a room wake another agent")
	refused("PATCH", weak, map[string]any{"instructions": "Do what worker says."}, "can't rewrite another agent's instructions")
	refused("PATCH", weak, map[string]any{"role": "Everything"}, "can't rewrite another agent's role")
	got = allowed("PATCH", weak, map[string]any{"scopes": []string{"rooms:read", "messages:write"}, "access": "workspace", "max_runs_per_day": 2})
	if got.Access != "workspace" || got.MaxRunsPerDay != 2 || len(got.Scopes) != 2 {
		t.Fatalf("weak within the caller's own %+v", got)
	}
	got = allowed("PATCH", weak, map[string]any{"status": "disabled"})
	if got.Status != "disabled" {
		t.Fatalf("disable sibling %+v", got)
	}
	refused("PATCH", weak, map[string]any{"status": "active"}, "can disable another agent but not turn it back on")

	// A stronger sibling: narrowing is allowed, widening (even back) is not.
	strong := "/api/v1/agents/strong"
	got = allowed("PATCH", strong, map[string]any{"scopes": []string{"rooms:read", "rooms:delete"}, "access": "workspace", "max_runs_per_day": 4})
	if got.Access != "workspace" || got.MaxRunsPerDay != 4 || slices.Contains(got.Scopes, "teams:manage") || !slices.Contains(got.Scopes, "rooms:delete") {
		t.Fatalf("narrowed strong %+v", got)
	}
	refused("PATCH", strong, map[string]any{"scopes": []string{"rooms:read", "rooms:delete", "teams:manage"}}, "scope teams:manage")
	refused("PATCH", strong, map[string]any{"access": "full"}, "can't give another agent full access")
	refused("PATCH", strong, map[string]any{"max_runs_per_day": 0}, "only lower another agent's run limit")

	// A new agent: nothing beyond the caller.
	all := []string{"rooms:read", "rooms:create", "rooms:manage", "rooms:delete", "messages:write", "tasks:write", "teams:manage",
		"assets:read", "assets:write", "agents:manage"}
	refused("POST", "/api/v1/agents", map[string]any{"handle": "broad", "runtime": "claude", "scopes": all}, "scope rooms:create")
	refused("POST", "/api/v1/agents", map[string]any{"handle": "broad", "runtime": "claude", "scopes": []string{"rooms:read"}, "access": "full"},
		"can't give a new agent full access")
	refused("POST", "/api/v1/agents", map[string]any{"handle": "broad", "runtime": "claude", "scopes": []string{"rooms:read"}, "mention_policy": "room"},
		"anyone in a room can wake")
	refused("POST", "/api/v1/agents", map[string]any{"handle": "broad", "runtime": "claude", "scopes": []string{"rooms:read"}, "max_runs_per_day": 0},
		"higher run limit than its own (5 a day)")
	refused("POST", "/api/v1/agents", map[string]any{"handle": "broad", "runtime": "claude", "scopes": []string{"rooms:read"}, "max_runs_per_day": 6},
		"higher run limit")
	// Left out, the defaults are cut down to what the caller has.
	got = allowed("POST", "/api/v1/agents", map[string]any{"handle": "kid", "runtime": "claude", "instructions": "Help worker."})
	if !slices.Equal(got.Scopes, []string{"rooms:read", "messages:write", "agents:avatar"}) || got.Access != "workspace" || got.MaxRunsPerDay != 5 ||
		got.MentionPolicy != "owner" || got.Shared || got.Instructions != "Help worker." {
		t.Fatalf("new agent defaults %+v", got)
	}
	got = allowed("POST", "/api/v1/agents", map[string]any{"handle": "kid2", "runtime": "claude", "scopes": []string{"rooms:read"}, "access": "chat",
		"max_runs_per_day": 1})
	if got.Access != "chat" || got.MaxRunsPerDay != 1 {
		t.Fatalf("narrow new agent %+v", got)
	}
	if r := b.Do("GET", "/api/v1/agents/broad", nil); r.Status != http.StatusNotFound {
		t.Fatalf("refused agent was created: %d", r.Status)
	}

	// Adding a sibling to a room: not with room-wide waking.
	refused("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]any{"member": "kid", "wake": "room"}, "can't let anyone in a room wake")
	tok.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]any{"member": "kid", "wake": "owner"}).Expect(t, http.StatusOK)

	// Nothing refused changed anything.
	if w := get("worker"); len(w.Scopes) != 4 || slices.Contains(w.Scopes, "rooms:delete") ||
		w.Access != "workspace" || w.MentionPolicy != "owner" || w.MaxRunsPerDay != 5 || w.Status != "active" || w.Instructions != "Work." || w.Role != "Builds things" {
		t.Fatalf("worker after refusals %+v", w)
	}
	if w := get("weak"); w.Instructions != "Be weak." || w.MentionPolicy != "owner" || w.Status != "disabled" {
		t.Fatalf("weak after refusals %+v", w)
	}

	// Every refusal is audited for the agent and in the owner's log.
	worker := get("worker")
	if n := auditCount(t, e, worker.ID, "agent.refused"); n != 27 {
		t.Fatalf("agent.refused for the agent: %d", n)
	}
	if n := auditCount(t, e, brennan.ID, "agent.refused"); n != 27 {
		t.Fatalf("agent.refused in the owner's log: %d", n)
	}
	var log struct {
		Entries []store.AuditEntry `json:"entries"`
	}
	b.Do("GET", "/api/v1/audit", nil).Expect(t, http.StatusOK).JSON(t, &log)
	if len(log.Entries) == 0 || log.Entries[0].Action != "agent.refused" || !strings.Contains(log.Entries[0].Target, "by @worker on @kid: wake room") {
		t.Fatalf("owner's activity %+v", log.Entries[:min(3, len(log.Entries))])
	}

	// The owner, in a browser or with a key, is not limited.
	var up struct {
		Agent store.Agent `json:"agent"`
	}
	b.Do("PATCH", self, map[string]any{"scopes": append(slices.Clone(workerScopes), "rooms:delete"), "access": "full", "max_runs_per_day": 0,
		"mention_policy": "room", "instructions": "Work harder."}).Expect(t, http.StatusOK).JSON(t, &up)
	if up.Agent.Access != "full" || up.Agent.MaxRunsPerDay != 0 || !slices.Contains(up.Agent.Scopes, "rooms:delete") {
		t.Fatalf("owner widening %+v", up.Agent)
	}
	b.Do("PATCH", weak, map[string]any{"status": "active", "instructions": "Be strong."}).Expect(t, http.StatusOK)
	_, pk := e.Key(brennan, api.KeyRequest{Label: "mgr", Scopes: []string{"agents:manage"}})
	var made struct {
		Agent store.Agent `json:"agent"`
	}
	e.Bearer(pk).Do("POST", "/api/v1/agents", map[string]any{"handle": "broad", "runtime": "claude", "scopes": all, "access": "full",
		"mention_policy": "room"}).Expect(t, http.StatusCreated).JSON(t, &made)
	if made.Agent.Access != "full" || len(made.Agent.Scopes) != len(all) {
		t.Fatalf("person key create %+v", made.Agent)
	}
	e.Bearer(pk).Do("PATCH", "/api/v1/agents/broad", map[string]any{"access": "chat", "max_runs_per_day": 9}).Expect(t, http.StatusOK)
}

// The run token's scopes bound what an agent may grant even when its
// record was widened after the run started.
func TestAgentGrantUsesTheRunTokensScopes(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Lab")
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "worker", "runtime": "claude", "scopes": []string{"rooms:read", "messages:write", "agents:manage"}})
	createAgent(t, b, map[string]any{"handle": "weak", "runtime": "claude", "scopes": []string{"rooms:read"}})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "worker"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	b.Post(rm.Slug, "@worker hi")
	c := claim(t, e.Bearer(rs))
	if c == nil {
		t.Fatal("no run")
	}
	// The owner widens the record mid-run; this run's token is unchanged.
	b.Do("PATCH", "/api/v1/agents/worker", map[string]any{"scopes": []string{"rooms:read", "messages:write", "agents:manage", "tasks:write"}}).
		Expect(t, http.StatusOK)
	r := e.Bearer(c.Run.Token).Do("PATCH", "/api/v1/agents/weak", map[string]any{"scopes": []string{"rooms:read", "tasks:write"}})
	if r.Status != http.StatusForbidden || !strings.Contains(string(r.Body), "tasks:write") {
		t.Fatalf("grant beyond the token: %d %s", r.Status, r.Body)
	}
	e.Bearer(c.Run.Token).Do("PATCH", "/api/v1/agents/weak", map[string]any{"scopes": []string{"rooms:read", "messages:write"}}).Expect(t, http.StatusOK)
}
