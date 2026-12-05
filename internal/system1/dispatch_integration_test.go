package system1_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
)

// Dispatch checks against Postgres (0142): in a team without the pipeline,
// a task change while an agent is free wakes the lead with the queue, once
// per state; a blocked task is listed as not to be waited on.
func TestDispatchWakesLead(t *testing.T) {
	laya := guardLaya(t)
	defer laya.Close()
	e, svc, brennan, rm, runner := lullSetup(t, laya.URL)
	b := e.As(brennan)
	ctx := context.Background()
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "paige", "runtime": "claude", "role": "Team lead: hands out tasks."}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "paige"}).Expect(t, http.StatusOK)
	team := e.Team(brennan, rm)
	e.GrantLead("paige")
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"lead": "paige", "lull_minutes": 0, "idle_minutes": 0}).Expect(t, http.StatusOK)
	lulls := &system1.Lulls{Store: e.Store, Guard: svc.GuardPost}
	tick := func() []system1.DispatchResult {
		t.Helper()
		rs, err := lulls.DispatchTick(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var woke []system1.DispatchResult
		for _, r := range rs {
			if r.Message != nil {
				woke = append(woke, r)
			}
		}
		return woke
	}
	var out struct {
		Task store.Task `json:"task"`
	}
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Add the store", "issue": "7"}).Expect(t, http.StatusCreated).JSON(t, &out)
	task := out.Task

	rs := tick()
	if len(rs) != 1 || len(rs[0].Runs) != 1 || rs[0].Free[0] != "elliot" {
		t.Fatalf("dispatch: %+v", rs)
	}
	body := rs[0].Message.Body
	for _, want := range []string{"@paige elliot is free", "Open:", "Add the store", "issue 7", "one unblocked task", "Never wait on a blocked task"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q: %s", want, body)
		}
	}
	c := openClaim(t, runner)
	if c == nil || c.Run.Agent.Handle != "paige" || c.Run.Reason != "check" {
		t.Fatalf("lead run: %+v", c)
	}
	finish(runner, c)
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("same state woke again: %+v", rs)
	}
	// The task goes blocked: the lead is woken to move other work.
	b.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status": "blocked", "status_note": "needs tart"}).Expect(t, http.StatusOK)
	rs = tick()
	if len(rs) != 1 || !strings.Contains(rs[0].Message.Body, "Blocked (their people were already notified") || !strings.Contains(rs[0].Message.Body, "needs tart") {
		t.Fatalf("after block: %+v", rs)
	}
	finish(runner, openClaim(t, runner))

	// The pipeline has its own free check: no dispatch there.
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"pipeline": true}).Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Another"}).Expect(t, http.StatusCreated)
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("pipeline team: %+v", rs)
	}
}
