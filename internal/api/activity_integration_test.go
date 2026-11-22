package api_test

import (
	"net/http"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

func activity(t *testing.T, c *tu.Client) store.Activity {
	t.Helper()
	var act store.Activity
	c.Do("GET", "/api/v1/agents/activity", nil).Expect(t, http.StatusOK).JSON(t, &act)
	return act
}

func agentIn(t *testing.T, act store.Activity, handle string) store.AgentActivity {
	t.Helper()
	for _, a := range act.Agents {
		if a.Handle == handle {
			return a
		}
	}
	t.Fatalf("@%s not in the activity: %+v", handle, act.Agents)
	return store.AgentActivity{}
}

func beat(t *testing.T, runner *tu.Client, concurrency int, workers ...map[string]any) {
	t.Helper()
	body := map[string]any{"name": "studio-mac", "hostname": "studio.lan", "version": "v1.2.3",
		"runtimes": map[string]any{"claude": map[string]any{"version": "2.1"}}, "concurrency": concurrency}
	if workers != nil {
		body["workers"] = workers
	}
	runner.Do("POST", "/api/v1/runner/heartbeat", body).Expect(t, http.StatusOK)
}

// The agents activity page's data (0038): each state, each reason a run
// waits, a draining worker's runs, privacy for shared agents, and cancelling.
func TestAgentActivity(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{AllowSharedAgents: true})
	brennan, mina := e.Member("brennan"), e.Member("mina")
	studio := e.Room(brennan, "Studio", mina)
	lab := e.Room(brennan, "Lab")
	b, m := e.As(brennan), e.As(mina)
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude", "shared": true})
	createAgent(t, b, map[string]any{"handle": "fizz", "runtime": "claude"})
	createAgent(t, b, map[string]any{"handle": "dennis", "runtime": "claude"})
	createAgent(t, b, map[string]any{"handle": "tyrell", "runtime": "codex"})
	for _, rm := range []string{studio.Slug, lab.Slug} {
		for _, h := range []string{"elliot", "fizz", "dennis", "tyrell"} {
			b.Do("POST", "/api/v1/rooms/"+rm+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
		}
	}

	// No runner yet: everyone is offline, and a mention waits for one.
	b.Post(studio.Slug, "@elliot are you there?")
	act := activity(t, b)
	if el := agentIn(t, act, "elliot"); el.State != store.ActivityQueued || len(el.Queued) != 1 || el.Queued[0].Waiting != store.WaitNoRunner ||
		el.Queued[0].Reason != "mention" || el.Queued[0].Room.Slug != studio.Slug {
		t.Fatalf("elliot with no runner %+v", el)
	}
	if f := agentIn(t, act, "fizz"); f.State != store.ActivityOffline {
		t.Errorf("fizz with no runner: %s", f.State)
	}
	if len(act.Runners) != 0 || act.Counts.Queued != 1 || act.Counts.Offline != 3 {
		t.Errorf("runners %+v counts %+v", act.Runners, act.Counts)
	}

	// A runner with one slot reports in and takes Elliot's run.
	_, secret := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(secret)
	beat(t, runner, 1)
	first := claim(t, runner)
	if first == nil || first.Run.Agent.Handle != "elliot" {
		t.Fatalf("claimed %+v", first)
	}
	// Elliot again elsewhere (one run at a time), and Fizz (no free slot).
	b.Post(lab.Slug, "@elliot and here")
	b.Post(lab.Slug, "@fizz hello")
	act = activity(t, b)
	el := agentIn(t, act, "elliot")
	if el.State != store.ActivityRunning || el.Running == nil || el.Running.ID != first.Run.ID || el.Running.Room.Slug != studio.Slug ||
		el.Running.Reason != "mention" || el.Running.StartedAt == nil || el.Running.Runner != "studio-mac" || el.Running.MessageID == nil {
		t.Fatalf("elliot running %+v", el.Running)
	}
	if len(el.Queued) != 1 || el.Queued[0].Waiting != store.WaitAgentBusy {
		t.Errorf("elliot's second run %+v", el.Queued)
	}
	if f := agentIn(t, act, "fizz"); f.State != store.ActivityQueued || len(f.Queued) != 1 || f.Queued[0].Waiting != store.WaitNoSlot {
		t.Errorf("fizz waiting for a slot %+v", f)
	}
	if d := agentIn(t, act, "dennis"); d.State != store.ActivityIdle || d.Last != nil {
		t.Errorf("dennis idle %+v", d)
	}
	// Tyrell's runtime (codex) has no runner.
	if ty := agentIn(t, act, "tyrell"); ty.State != store.ActivityOffline {
		t.Errorf("tyrell %s", ty.State)
	}
	if len(act.Runners) != 1 || act.Runners[0].Name != "studio-mac" || act.Runners[0].Concurrency != 1 || act.Runners[0].Running != 1 || !act.Runners[0].Online {
		t.Fatalf("runner %+v", act.Runners)
	}
	if c := act.Counts; c.Running != 1 || c.Queued != 1 || c.Idle != 1 || c.Offline != 1 {
		t.Errorf("counts %+v", c)
	}

	// With a higher cap, Fizz's run is about to be claimed.
	beat(t, runner, 3)
	if f := agentIn(t, activity(t, b), "fizz"); f.Queued[0].Waiting != store.WaitClaiming {
		t.Errorf("fizz with a free slot: %s", f.Queued[0].Waiting)
	}

	// A reload: the old worker (draining) still has Elliot's run, the new
	// one is active. The run counts against the cap and names its worker.
	beat(t, runner, 3,
		map[string]any{"pid": 4812, "version": "v1.2.4", "state": "active", "concurrency": 3, "runs": []string{}},
		map[string]any{"pid": 4410, "version": "v1.2.3", "state": "draining", "concurrency": 1, "drain_started": "2026-11-21T10:00:00Z", "runs": []string{first.Run.ID}})
	act = activity(t, b)
	el = agentIn(t, act, "elliot")
	if el.Running == nil || el.Running.Worker == nil || el.Running.Worker.Pid != 4410 || el.Running.Worker.State != "draining" {
		t.Errorf("elliot's run on the draining worker %+v", el.Running)
	}
	if u := act.Runners[0]; len(u.Workers) != 2 || u.Workers[1].State != "draining" || u.Workers[1].DrainStarted == nil || u.Running != 1 || u.Concurrency != 3 {
		t.Errorf("runner workers %+v", u)
	}
	// A bad report is refused.
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "x", "workers": []map[string]any{{"pid": 1, "state": "sleeping"}}}).Expect(t, http.StatusBadRequest)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "x", "concurrency": -1}).Expect(t, http.StatusBadRequest)

	// Mina sees the shared Elliot only as busy, in a room she is in; not
	// Brennan's other agents, runs or runners.
	ma := activity(t, m)
	if len(ma.Agents) != 1 || len(ma.Runners) != 0 {
		t.Fatalf("mina sees %+v, runners %+v", ma.Agents, ma.Runners)
	}
	if me := ma.Agents[0]; me.Handle != "elliot" || me.Mine || me.State != store.ActivityBusy || me.Running != nil || me.Queued != nil ||
		me.Last != nil || me.Runner != nil || me.BusyIn == nil || me.BusyIn.Slug != studio.Slug {
		t.Fatalf("mina's view of elliot %+v", me)
	}
	if ma.Counts != (store.ActivityCounts{}) {
		t.Errorf("mina's counts %+v", ma.Counts)
	}
	// Mina may not cancel it.
	m.Do("POST", "/api/v1/runs/"+first.Run.ID+"/cancel", nil).Expect(t, http.StatusNotFound)

	// Elliot finishes with no reply (NO_REPLY), moves on to the Lab run,
	// which Mina is not in: busy, but no room for her.
	runner.Do("POST", "/api/v1/runner/runs/"+first.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	second := claim(t, runner) // the oldest queued run: Elliot's in the Lab
	if second == nil || second.Run.Agent.Handle != "elliot" {
		t.Fatalf("second claim %+v", second)
	}
	if me := activity(t, m).Agents[0]; me.State != store.ActivityBusy || me.BusyIn != nil {
		t.Errorf("mina's view of elliot in a room she is not in %+v", me)
	}

	// The owner cancels the running run; the runner is told at its next
	// run heartbeat. A second cancel is a conflict.
	b.Do("POST", "/api/v1/runs/"+second.Run.ID+"/cancel", nil).Expect(t, http.StatusOK)
	runner.Do("POST", "/api/v1/runner/runs/"+second.Run.ID+"/heartbeat", map[string]any{}).Expect(t, http.StatusConflict)
	b.Do("POST", "/api/v1/runs/"+second.Run.ID+"/cancel", nil).Expect(t, http.StatusConflict)
	b.Do("POST", "/api/v1/runs/not-a-run/cancel", nil).Expect(t, http.StatusNotFound)

	act = activity(t, b)
	el = agentIn(t, act, "elliot")
	if el.State != store.ActivityIdle || el.Last == nil || el.Last.Result != "cancelled" || el.Last.FinishedAt == nil || el.Last.Room.Slug != lab.Slug {
		t.Errorf("elliot after cancel %+v last %+v", el, el.Last)
	}
	// Fizz's queued run can be cancelled too, and never starts.
	f := agentIn(t, act, "fizz")
	if len(f.Queued) != 1 {
		t.Fatalf("fizz %+v", f)
	}
	b.Do("POST", "/api/v1/runs/"+f.Queued[0].ID+"/cancel", nil).Expect(t, http.StatusOK)
	if again := claim(t, runner); again != nil {
		t.Errorf("claimed a cancelled run: %+v", again.Run)
	}
	if f := agentIn(t, activity(t, b), "fizz"); f.State != store.ActivityIdle || f.Last == nil || f.Last.Result != "cancelled" {
		t.Errorf("fizz after cancel %+v", f)
	}

	// A disabled agent is disabled.
	b.Do("PATCH", "/api/v1/agents/dennis", map[string]any{"status": "disabled"}).Expect(t, http.StatusOK)
	act = activity(t, b)
	if d := agentIn(t, act, "dennis"); d.State != store.ActivityDisabled {
		t.Errorf("dennis disabled: %s", d.State)
	}
	if c := act.Counts; c.Running != 0 || c.Queued != 0 || c.Disabled != 1 {
		t.Errorf("counts at the end %+v", c)
	}
}

// A run done without a reply is reported as NO_REPLY.
func TestAgentActivityNoReply(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	studio := e.Room(brennan, "Studio")
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+studio.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	_, secret := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(secret)
	beat(t, runner, 3)
	b.Post(studio.Slug, "@elliot nothing to say")
	c := claim(t, runner)
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	act := activity(t, b)
	el := agentIn(t, act, "elliot")
	if el.State != store.ActivityIdle || el.Last == nil || el.Last.Result != "NO_REPLY" || el.Last.Room.Slug != studio.Slug {
		t.Fatalf("elliot %+v last %+v", el, el.Last)
	}
	if act.Counts.Running != 0 || act.Counts.Queued != 0 || act.Counts.Idle != 1 {
		t.Errorf("counts %+v", act.Counts)
	}
}
