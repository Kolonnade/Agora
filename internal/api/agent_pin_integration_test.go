package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// pinAgent pins handle to runner (a name, or "" / "any") as brennan.
func (x *homeEnv) pinAgent(t *testing.T, handle, runner string, want int) (store.Agent, *tu.Resp) {
	t.Helper()
	var out struct {
		Agent store.Agent `json:"agent"`
	}
	r := x.b.Do("PATCH", "/api/v1/agents/"+handle, map[string]any{"runner": runner}).Expect(t, want)
	if want == http.StatusOK {
		r.JSON(t, &out)
	}
	return out.Agent, r
}

func (x *homeEnv) agent(t *testing.T, handle string) store.Agent {
	t.Helper()
	var out struct {
		Agent store.Agent `json:"agent"`
	}
	x.b.Do("GET", "/api/v1/agents/"+handle, nil).Expect(t, http.StatusOK).JSON(t, &out)
	return out.Agent
}

// say posts a top-level message in the room as brennan.
func (x *homeEnv) say(t *testing.T, body string) {
	t.Helper()
	x.b.Do("POST", "/api/v1/rooms/"+x.room.Slug+"/messages", map[string]any{"body": body}).Expect(t, http.StatusCreated)
}

// claimAgent claims on rc, which must get a plain run of handle; it is
// finished at once.
func (x *homeEnv) claimAgent(t *testing.T, rc *tu.Client, handle string) {
	t.Helper()
	c := x.claimOn(t, rc)
	if c == nil || c.Run.Kind != "agent" || c.Run.Agent.Handle != handle {
		t.Fatalf("want a run of @%s, got %+v", handle, c)
	}
	rc.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
}

// An agent pinned to a runner (0067) is run only by that runner; unpinned,
// by any of its owner's runners with its runtime.
func TestAgentPinClaims(t *testing.T) {
	x := newHomeEnv(t)
	ag, _ := x.pinAgent(t, "vera", "Studio", http.StatusOK)
	if !ag.Runner.Pinned || ag.Runner.Name != "studio" || !ag.Runner.Online || ag.Runner.KeyID == "" || ag.Runner.MissingRuntime {
		t.Fatalf("pinned runner %+v", ag.Runner)
	}
	// Pinned to studio: mac never gets vera's run, studio does.
	x.say(t, "@vera please look at this")
	x.none(t, x.runner, "mac and vera pinned to studio")
	var hb struct {
		Agents []struct {
			Handle string `json:"handle"`
		} `json:"agents"`
		OwnerAgents []string           `json:"owner_agents"`
		Pinned      []store.PinnedWork `json:"pinned_elsewhere"`
	}
	x.beat(t, x.runner, "mac").JSON(t, &hb)
	for _, a := range hb.Agents {
		if a.Handle == "vera" {
			t.Fatalf("mac's heartbeat serves vera: %+v", hb.Agents)
		}
	}
	if len(hb.OwnerAgents) != 4 || len(hb.Agents) != 3 {
		t.Fatalf("mac serves %+v of owner agents %v", hb.Agents, hb.OwnerAgents)
	}
	if len(hb.Pinned) != 1 || hb.Pinned[0].Kind != "agent" || hb.Pinned[0].Agent != "vera" || hb.Pinned[0].Runner != "studio" || !hb.Pinned[0].Online {
		t.Fatalf("pinned elsewhere %+v", hb.Pinned)
	}
	x.claimAgent(t, x.studio, "vera")
	var shb struct {
		Agents []struct {
			Handle string `json:"handle"`
		} `json:"agents"`
	}
	x.beat(t, x.studio, "studio").JSON(t, &shb)
	if len(shb.Agents) != 4 {
		t.Fatalf("studio serves %+v", shb.Agents)
	}

	// The Runners API lists vera under studio.
	var rt struct {
		Runners []store.Runner `json:"runners"`
	}
	x.b.Do("GET", "/api/v1/agents/runtimes", nil).Expect(t, http.StatusOK).JSON(t, &rt)
	for _, u := range rt.Runners {
		if want := u.Name == "studio"; (len(u.Agents) == 1 && u.Agents[0] == "vera") != want {
			t.Fatalf("runner %s agents %v", u.Name, u.Agents)
		}
	}

	// Unpinned (any): either runner may take it; mac asks first.
	ag, _ = x.pinAgent(t, "vera", "any", http.StatusOK)
	if ag.Runner.Pinned || !ag.Runner.Online {
		t.Fatalf("unpinned runner %+v", ag.Runner)
	}
	x.say(t, "@vera and this")
	x.claimAgent(t, x.runner, "vera")
	x.say(t, "@vera one more")
	x.claimAgent(t, x.studio, "vera")

	// Pinned on create.
	var created struct {
		Agent store.Agent `json:"agent"`
	}
	x.b.Do("POST", "/api/v1/agents", map[string]any{"handle": "otto", "runtime": "claude", "runner": "mac"}).Expect(t, http.StatusCreated).JSON(t, &created)
	if !created.Agent.Runner.Pinned || created.Agent.Runner.Name != "mac" {
		t.Fatalf("created %+v", created.Agent.Runner)
	}
	x.b.Do("POST", "/api/v1/agents", map[string]any{"handle": "otto2", "runtime": "codex", "runner": "mac"}).Expect(t, http.StatusBadRequest)
}

// While the pinned runner is offline the agent's runs wait, and the agent,
// the activity API and the claim say so.
func TestAgentPinOffline(t *testing.T) {
	x := newHomeEnv(t)
	x.pinAgent(t, "vera", "studio", http.StatusOK)
	if _, err := x.e.Pool.Exec(context.Background(), `UPDATE runners SET seen_at = now() - interval '10 minutes' WHERE name = 'studio'`); err != nil {
		t.Fatal(err)
	}
	ag := x.agent(t, "vera")
	if !ag.Runner.Pinned || ag.Runner.Online || ag.Runner.Name != "studio" {
		t.Fatalf("offline pinned runner %+v", ag.Runner)
	}
	var act store.Activity
	x.b.Do("GET", "/api/v1/agents/activity", nil).Expect(t, http.StatusOK).JSON(t, &act)
	found := false
	for _, a := range act.Agents {
		if a.Handle == "vera" {
			found = true
			if a.State != store.ActivityOffline || a.Runner == nil || !a.Runner.Pinned || a.Runner.Name != "studio" {
				t.Fatalf("vera's activity %+v runner %+v", a, a.Runner)
			}
		}
	}
	if !found {
		t.Fatal("vera not in activity")
	}
	x.say(t, "@vera are you there?")
	x.none(t, x.runner, "mac while vera's runner is offline")
	x.b.Do("GET", "/api/v1/agents/activity", nil).Expect(t, http.StatusOK).JSON(t, &act)
	for _, a := range act.Agents {
		if a.Handle == "vera" && (a.State != store.ActivityQueued || len(a.Queued) != 1 || a.Queued[0].Waiting != store.WaitNoRunner) {
			t.Fatalf("vera queued %+v", a)
		}
	}
	// Expired, the run says why.
	n, err := x.e.Store.ExpireQueuedRuns(context.Background(), 0)
	if err != nil || n != 1 {
		t.Fatalf("expired %d %v", n, err)
	}
	var runs struct {
		Runs []store.Run `json:"runs"`
	}
	x.b.Do("GET", "/api/v1/agents/vera/runs", nil).Expect(t, http.StatusOK).JSON(t, &runs)
	if len(runs.Runs) == 0 || !strings.Contains(runs.Runs[0].Error, "pinned to runner studio, which was offline") {
		t.Fatalf("runs %+v", runs.Runs)
	}
	// Back online: studio takes the next one.
	x.beat(t, x.studio, "studio")
	x.say(t, "@vera now?")
	x.none(t, x.runner, "mac with studio back")
	x.claimAgent(t, x.studio, "vera")
}

// Only the owner pins, only to their own runners, only to one with the
// agent's runtime.
func TestAgentPinValidation(t *testing.T) {
	x := newHomeEnv(t)
	// Unknown runner.
	_, r := x.pinAgent(t, "vera", "nope", http.StatusBadRequest)
	if r.ErrCode() != "no_runner" || !strings.Contains(string(r.Body), "mac") || !strings.Contains(string(r.Body), "studio") {
		t.Fatalf("unknown: %s", r.Body)
	}
	// Another person's runner, by name or key id.
	dana := x.e.Member("dana")
	danaKey, ds := x.e.Key(dana, api.KeyRequest{Label: "danabox", Preset: "runner"})
	x.e.Bearer(ds).Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "danabox", "runtimes": map[string]any{"claude": map[string]any{}}}).Expect(t, http.StatusOK)
	if _, r := x.pinAgent(t, "vera", "danabox", http.StatusBadRequest); r.ErrCode() != "no_runner" {
		t.Fatalf("dana's runner: %s", r.Body)
	}
	if _, r := x.pinAgent(t, "vera", danaKey, http.StatusBadRequest); r.ErrCode() != "no_runner" {
		t.Fatalf("dana's runner by key: %s", r.Body)
	}
	// A runner without the agent's runtime.
	_, ps := x.e.Key(x.e.Member("brennan"), api.KeyRequest{Label: "pi", Preset: "runner"})
	x.e.Bearer(ps).Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "yoyo", "runtimes": map[string]any{"opencode": map[string]any{"version": "1"}}}).Expect(t, http.StatusOK)
	if _, r := x.pinAgent(t, "vera", "yoyo", http.StatusBadRequest); r.ErrCode() != "runtime_missing" || !strings.Contains(string(r.Body), "yoyo doesn't report claude") {
		t.Fatalf("runtime missing: %s", r.Body)
	}
	// Someone else can't pin brennan's agent, even to their own runner.
	x.e.As(dana).Do("PATCH", "/api/v1/agents/vera", map[string]any{"runner": "danabox"}).Expect(t, http.StatusNotFound)
	// An agent can't pin itself or a sibling, even with agents:manage.
	createAgent(t, x.b, map[string]any{"handle": "ada", "runtime": "claude", "scopes": []string{"rooms:read", "agents:manage"}})
	x.b.Do("POST", "/api/v1/rooms/"+x.room.Slug+"/members", map[string]string{"member": "ada"}).Expect(t, http.StatusOK)
	x.say(t, "@ada hello")
	c := x.claimOn(t, x.runner)
	if c == nil || c.Run.Agent.Handle != "ada" {
		t.Fatalf("ada's run %+v", c)
	}
	r = x.e.Bearer(c.Run.Token).Do("PATCH", "/api/v1/agents/vera", map[string]any{"runner": "studio"}).Expect(t, http.StatusForbidden)
	if !strings.Contains(string(r.Body), "only the agent's owner") {
		t.Fatalf("agent pins: %s", r.Body)
	}
	// The owner's own key (kolo, MCP) can.
	_, ks := x.e.Key(x.e.Member("brennan"), api.KeyRequest{Label: "cli", Scopes: []string{"agents:manage", "rooms:read"}})
	var out struct {
		Agent store.Agent `json:"agent"`
	}
	x.e.Bearer(ks).Do("PATCH", "/api/v1/agents/vera", map[string]any{"runner": "studio"}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Agent.Runner.Name != "studio" || !out.Agent.Runner.Pinned {
		t.Fatalf("pinned with a key %+v", out.Agent.Runner)
	}
	// Switching to a runtime the pinned runner lacks is allowed, and shown.
	x.b.Do("POST", "/api/v1/agents/vera/profiles", map[string]any{"name": "B", "runtime": "codex"}).Expect(t, http.StatusCreated)
	x.b.Do("PATCH", "/api/v1/agents/vera", map[string]any{"active_profile": "B"}).Expect(t, http.StatusOK)
	ag := x.agent(t, "vera")
	if !ag.Runner.MissingRuntime || ag.Runner.Online || !ag.Runner.Pinned {
		t.Fatalf("pinned runner without codex %+v", ag.Runner)
	}
	// Pinning to it again now checks codex.
	if _, r := x.pinAgent(t, "vera", "mac", http.StatusBadRequest); r.ErrCode() != "runtime_missing" {
		t.Fatalf("mac without codex: %s", r.Body)
	}
}

// A pinned coder's task gets the pinned runner as its home (0055), and a
// pin that conflicts with a task's home is refused until it is moved.
func TestAgentPinPipelineHome(t *testing.T) {
	x := newHomeEnv(t)
	x.pinAgent(t, "elliot", "studio", http.StatusOK)
	a := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Fix the login bug", "assignee": "@elliot"})
	x.none(t, x.runner, "mac and pinned elliot's task")
	x.runOn(t, x.studio, "elliot", a)
	if got := x.task(t, a.ID); homeName(got) != "studio" {
		t.Fatalf("A's home %+v", got.PipelineRunner)
	}

	// quinn's task lives on mac; pinning quinn to studio is refused.
	b := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Tidy the CSS", "assignee": "@quinn"})
	x.runOn(t, x.runner, "quinn", b)
	if got := x.task(t, b.ID); homeName(got) != "mac" {
		t.Fatalf("B's home %+v", got.PipelineRunner)
	}
	_, r := x.pinAgent(t, "quinn", "studio", http.StatusConflict)
	body := string(r.Body)
	if r.ErrCode() != "pin_conflict" || !strings.Contains(body, "whose worktree is on mac") || !strings.Contains(body, "kolo task move-worktree "+b.ID[:8]+" --to studio") {
		t.Fatalf("conflict: %s", body)
	}
	// Pinning it to mac, where B lives, is fine, and so is any.
	x.pinAgent(t, "quinn", "mac", http.StatusOK)
	x.pinAgent(t, "quinn", "any", http.StatusOK)
	// Once B is moved to studio, quinn can be pinned there.
	x.finishRun(t, "quinn")
	x.b.Do("POST", "/api/v1/tasks/"+b.ID+"/move-worktree", map[string]any{"runner": "studio", "from_main": true}).Expect(t, http.StatusOK)
	x.pinAgent(t, "quinn", "studio", http.StatusOK)
}
