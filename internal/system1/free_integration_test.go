package system1_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
)

// Free checks against Postgres (0018): in a pipeline team, a coder with
// nothing to do while open tasks wait unassigned wakes the lead, once per
// state; a busy coder, an assigned task or a team without the pipeline
// wakes nobody.
func TestFreeCoderWakesLead(t *testing.T) {
	laya := guardLaya(t)
	defer laya.Close()
	e, svc, brennan, rm, runner := lullSetup(t, laya.URL)
	b := e.As(brennan)
	ctx := context.Background()
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "paige", "runtime": "claude", "role": "Team lead: hands out tasks."}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "paige"}).Expect(t, http.StatusOK)
	team := e.Team(brennan, rm)
	e.GrantLead("paige")
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"lead": "paige", "lull_minutes": 0, "idle_minutes": 0,
		"duties": map[string]string{"elliot": "coder"}}).Expect(t, http.StatusOK)
	lulls := &system1.Lulls{Store: e.Store, Guard: svc.GuardPost}
	tick := func() []system1.FreeResult {
		t.Helper()
		rs, err := lulls.FreeTick(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return rs
	}
	var out struct {
		Task store.Task `json:"task"`
	}
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Fix the @blake upload retry", "issue": "12"}).Expect(t, http.StatusCreated).JSON(t, &out)
	first := out.Task

	// Pipeline off: nothing.
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("pipeline off: %+v", rs)
	}
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"pipeline": true}).Expect(t, http.StatusOK)
	rs := tick()
	if len(rs) != 1 || rs[0].Message == nil || len(rs[0].Runs) != 1 || rs[0].Free[0] != "elliot" {
		t.Fatalf("free check: %+v", rs)
	}
	body := rs[0].Message.Body
	if !strings.HasPrefix(body, "@paige coder elliot is free and team "+team.Slug+" has 1 open task nobody is assigned") ||
		!strings.Contains(body, first.ID[:8]) || !strings.Contains(body, "issue 12") || strings.Contains(body, "@blake") {
		t.Fatalf("body: %s", body)
	}
	// 0049: the lead assigns without an extra @mention or summary, and
	// sends an unplanned task to the planner when the team has one.
	for _, want := range []string{"update_task with the task's id and assignee", "do not also @mention it", "post no summary", "when you only assigned tasks, answer exactly NO_REPLY", "planner"} {
		if !strings.Contains(body, want) {
			t.Errorf("free check body lacks %q: %s", want, body)
		}
	}
	c := openClaim(t, runner)
	if c == nil || c.Run.Agent.Handle != "paige" {
		t.Fatalf("Lead run: %+v", c)
	}
	finish(runner, c)
	// The same state: not again, though the lead answered nothing.
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("repeat: %+v", rs)
	}
	// A new open task changes the state: woken again.
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Second"}).Expect(t, http.StatusCreated).JSON(t, &out)
	second := out.Task
	if rs := tick(); len(rs) != 1 || !strings.Contains(rs[0].Message.Body, "2 open tasks") {
		t.Fatalf("new task: %+v", rs)
	}
	finish(runner, openClaim(t, runner))
	// Assigning both: no open unassigned tasks, nothing.
	for _, id := range []string{first.ID, second.ID} {
		b.Do("PATCH", "/api/v1/tasks/"+id, map[string]any{"assignee": "@elliot"}).Expect(t, http.StatusOK)
	}
	// Elliot is busy now (two assignment runs queued): even a new open task
	// wakes nobody while elliot has a run.
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Third"}).Expect(t, http.StatusCreated).JSON(t, &out)
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("busy coder: %+v", rs)
	}
}
