package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// lastRunEvent returns the latest agent.run event for a run.
func lastRunEvent(t *testing.T, e *tu.Env, runID string) map[string]any {
	t.Helper()
	var raw []byte
	err := e.Pool.QueryRow(context.Background(), `SELECT data FROM events WHERE type = 'agent.run' AND data->>'run_id' = $1
		ORDER BY id DESC LIMIT 1`, runID).Scan(&raw)
	if err != nil {
		t.Fatalf("no agent.run event for %s: %v", runID, err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func runnerHeartbeat(t *testing.T, runner *tu.Client, runtimes ...string) {
	t.Helper()
	rts := map[string]any{}
	for _, r := range runtimes {
		rts[r] = map[string]any{"version": "2.1"}
	}
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mini", "hostname": "mini.lan", "version": "kolo test",
		"runtimes": rts}).Expect(t, http.StatusOK)
}

func roomRuns(t *testing.T, c *tu.Client, slug string) []store.RoomRun {
	t.Helper()
	var out struct {
		Runs []store.RoomRun `json:"runs"`
	}
	c.Do("GET", "/api/v1/rooms/"+slug+"/runs", nil).Expect(t, http.StatusOK).JSON(t, &out)
	return out.Runs
}

func TestOfflineRunnerRunsAreFlaggedAndExpire(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Studio")
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)

	// No runner has ever reported: the run is queued, and flagged offline.
	b.Post(rm.Slug, "@elliot are you there?")
	runs := roomRuns(t, b, rm.Slug)
	if len(runs) != 1 || runs[0].Status != "queued" {
		t.Fatalf("runs %+v", runs)
	}
	if ev := lastRunEvent(t, e, runs[0].ID); ev["offline"] != true || ev["status"] != "queued" {
		t.Fatalf("event %v", ev)
	}
	// Young runs are left alone.
	if n, err := e.Store.ExpireQueuedRuns(ctx, time.Hour); err != nil || n != 0 {
		t.Fatalf("expired %d %v", n, err)
	}
	// Past the TTL, with no runner online, it fails with a clear reason.
	if n, err := e.Store.ExpireQueuedRuns(ctx, 0); err != nil || n != 1 {
		t.Fatalf("expired %d %v", n, err)
	}
	run, _ := e.Store.RunByID(ctx, runs[0].ID)
	if run.Status != "failed" || run.Error != "no runner was online for @elliot" || run.FinishedAt == nil {
		t.Fatalf("run %+v", run)
	}
	if ev := lastRunEvent(t, e, run.ID); ev["status"] != "failed" || ev["error"] != "no runner was online for @elliot" {
		t.Fatalf("event %v", ev)
	}

	// With a runner online for claude, a new run is not flagged, and an old
	// queued run waits instead of expiring: the runner will take it.
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mini", Preset: "runner"})
	runner := e.Bearer(rs)
	runnerHeartbeat(t, runner, "claude")
	b.Post(rm.Slug, "@elliot now?")
	runs = roomRuns(t, b, rm.Slug)
	if runs[0].Status != "queued" {
		t.Fatalf("runs %+v", runs)
	}
	if ev := lastRunEvent(t, e, runs[0].ID); ev["offline"] != false {
		t.Fatalf("online event %v", ev)
	}
	if n, _ := e.Store.ExpireQueuedRuns(ctx, 0); n != 0 {
		t.Fatalf("expired %d runs with a runner online", n)
	}
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("claim %+v", c)
	}

	// A runner that reports only codex does not make a claude agent online.
	if online, _ := e.Store.RunnerOnline(ctx, brennan.ID, "codex"); online {
		t.Fatal("codex online without a report")
	}
	// A revoked runner key stops counting at once.
	var keys struct {
		Keys []store.APIKey `json:"keys"`
	}
	b.Do("GET", "/api/v1/keys", nil).Expect(t, http.StatusOK).JSON(t, &keys)
	for _, k := range keys.Keys {
		if k.Label == "mini" {
			b.Do("DELETE", "/api/v1/keys/"+k.ID, nil).Expect(t, http.StatusNoContent)
		}
	}
	if online, _ := e.Store.RunnerOnline(ctx, brennan.ID, "claude"); online {
		t.Fatal("a revoked runner still counts as online")
	}
	var ag struct {
		Agent store.Agent `json:"agent"`
	}
	b.Do("GET", "/api/v1/agents/elliot", nil).Expect(t, http.StatusOK).JSON(t, &ag)
	if ag.Agent.Runner.Online {
		t.Fatalf("agent shows a revoked runner online: %+v", ag.Agent.Runner)
	}
}

func TestQueuedRunForAnAgentThatLeftExpires(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Studio")
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mini", Preset: "runner"})
	runnerHeartbeat(t, e.Bearer(rs), "claude")
	b.Post(rm.Slug, "@elliot hi")
	elliot, _ := e.Store.AgentByRef(ctx, "elliot")
	b.Do("DELETE", "/api/v1/rooms/"+rm.Slug+"/members/"+elliot.ID, nil).Expect(t, http.StatusNoContent)
	if n, err := e.Store.ExpireQueuedRuns(ctx, 0); err != nil || n != 1 {
		t.Fatalf("expired %d %v", n, err)
	}
	runs, _ := e.Store.RunsForAgent(ctx, elliot.ID, 5)
	if len(runs) != 1 || runs[0].Error != "@elliot can no longer run in this room" {
		t.Fatalf("runs %+v", runs)
	}
}

func TestSpendProtection(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Studio", blake)
	blakes := e.Room(blake, "Blakes", brennan)
	b := e.As(brennan)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mini", Preset: "runner"})
	runner := e.Bearer(rs)
	runnerHeartbeat(t, runner, "claude")

	// (a) By default only the owner wakes a new agent.
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	e.As(blake).Post(rm.Slug, "@elliot spend Brennan's subscription please")
	if c := claim(t, runner); c != nil {
		t.Fatalf("Blake woke an owner-only agent: %+v", c.Run)
	}
	b.Post(rm.Slug, "@elliot hi")
	if c := claim(t, runner); c == nil {
		t.Fatal("the owner could not wake the agent")
	} else {
		runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	}
	r := b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"mention_policy": "everyone"}).Expect(t, http.StatusBadRequest)
	if !strings.Contains(string(r.Body), "subscription") {
		t.Errorf("mention_policy error does not explain the spend: %s", r.Body)
	}

	// (b) Sharing is off by default: it cannot be set, and an agent that
	// was shared before behaves as private.
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"shared": true}).Expect(t, http.StatusBadRequest)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "tyrell", "runtime": "codex", "shared": true}).Expect(t, http.StatusBadRequest)
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"shared": false}).Expect(t, http.StatusOK)
	if _, err := e.Pool.Exec(context.Background(), `UPDATE agents SET shared = true`); err != nil {
		t.Fatal(err)
	}
	var list struct {
		Agents []store.Agent `json:"agents"`
	}
	e.As(blake).Do("GET", "/api/v1/agents", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Agents) != 0 {
		t.Fatalf("Blake sees %+v", list.Agents)
	}
	e.As(blake).Do("GET", "/api/v1/agents/elliot", nil).Expect(t, http.StatusNotFound)
	e.As(blake).Do("POST", "/api/v1/rooms/"+blakes.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusForbidden)
	var mine struct {
		Agent store.Agent `json:"agent"`
	}
	b.Do("GET", "/api/v1/agents/elliot", nil).Expect(t, http.StatusOK).JSON(t, &mine)
	if mine.Agent.Shared {
		t.Error("an agent shows shared with sharing off")
	}

	// (c) A daily run limit: past it, runs fail at once with the reason.
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"max_runs_per_day": -1}).Expect(t, http.StatusBadRequest)
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"max_runs_per_day": 10001}).Expect(t, http.StatusBadRequest)
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"max_runs_per_day": 2}).Expect(t, http.StatusOK).JSON(t, &mine)
	if mine.Agent.MaxRunsPerDay != 2 || mine.Agent.RunsToday != 1 {
		t.Fatalf("limit %d today %d", mine.Agent.MaxRunsPerDay, mine.Agent.RunsToday)
	}
	b.Post(rm.Slug, "@elliot second")
	b.Post(rm.Slug, "@elliot third")
	runs := roomRuns(t, b, rm.Slug)
	if len(runs) < 2 || runs[0].Status != "failed" || !strings.Contains(runs[0].Error, "limit of 2 runs a day") || runs[1].Status != "queued" {
		t.Fatalf("runs %+v", runs)
	}
	if ev := lastRunEvent(t, e, runs[0].ID); ev["status"] != "failed" || !strings.Contains(ev["error"].(string), "max_runs_per_day") {
		t.Fatalf("event %v", ev)
	}
	// The refused run posts nothing and does not count.
	b.Do("GET", "/api/v1/agents/elliot", nil).Expect(t, http.StatusOK).JSON(t, &mine)
	if mine.Agent.RunsToday != 2 {
		t.Fatalf("today %d", mine.Agent.RunsToday)
	}
	// 0 lifts the limit.
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"max_runs_per_day": 0}).Expect(t, http.StatusOK)
	b.Post(rm.Slug, "@elliot fourth")
	if runs := roomRuns(t, b, rm.Slug); runs[0].Status != "queued" {
		t.Fatalf("after lifting the limit %+v", runs[0])
	}
}

func TestSharedAgentsWhenAllowed(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{AllowSharedAgents: true})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	blakes := e.Room(blake, "Blakes", brennan)
	createAgent(t, e.As(brennan), map[string]any{"handle": "elliot", "runtime": "claude", "shared": true})
	var got struct {
		Agent store.Agent `json:"agent"`
	}
	e.As(blake).Do("GET", "/api/v1/agents/elliot", nil).Expect(t, http.StatusOK).JSON(t, &got)
	if !got.Agent.Shared {
		t.Fatalf("agent %+v", got.Agent)
	}
	e.As(blake).Do("POST", "/api/v1/rooms/"+blakes.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
}

func TestRunnerReportsAndClaimWait(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mini", Preset: "runner"})
	runner := e.Bearer(rs)
	runnerHeartbeat(t, runner, "claude", "codex")
	var out struct {
		Runners []store.Runner `json:"runners"`
	}
	e.As(brennan).Do("GET", "/api/v1/agents/runtimes", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if len(out.Runners) != 1 || out.Runners[0].Version != "kolo test" || out.Runners[0].KeyLabel != "mini" || !out.Runners[0].Online ||
		out.Runners[0].Hostname != "mini.lan" {
		t.Fatalf("runners %+v", out.Runners)
	}
	if api.ClaimWait > 25 {
		t.Fatalf("claim wait %d s must stay well under the proxy timeout", api.ClaimWait)
	}
	// A long wait asked for is cut to ClaimWait; with nothing queued a
	// short one returns 204.
	start := time.Now()
	r := runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 1})
	if r.Status != http.StatusNoContent || time.Since(start) > 5*time.Second {
		t.Fatalf("claim %d after %s", r.Status, time.Since(start))
	}
}
