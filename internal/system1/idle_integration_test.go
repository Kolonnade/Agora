package system1_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// Idle checks against Postgres (0023): a claimed task whose agent has
// stopped wakes the lead once, naming the task.
func TestIdleWakesLead(t *testing.T) {
	laya := guardLaya(t)
	defer laya.Close()
	e, svc, brennan, rm, runner := lullSetup(t, laya.URL)
	b := e.As(brennan)
	ctx := context.Background()
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "paige", "runtime": "claude", "role": "Team lead: hands out tasks."}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "paige"}).Expect(t, http.StatusOK)
	team := e.Team(brennan, rm)
	e.GrantLead("paige")
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"lead": "paige", "lull_minutes": 0, "idle_minutes": 30}).Expect(t, http.StatusOK)
	var out struct {
		Task store.Task `json:"task"`
	}
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Fix the upload retry"}).Expect(t, http.StatusCreated).JSON(t, &out)
	task := out.Task
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Mine, by hand"}).Expect(t, http.StatusCreated).JSON(t, &out)
	mine := out.Task
	dropLeadWakes(t, e) // the lead's wake for the new tasks (0177) isn't what this test is about

	lulls := &system1.Lulls{Store: e.Store, Guard: svc.GuardPost}
	// pass moves everything that marks activity back by d, as if d had
	// passed with nobody doing anything.
	pass := func(d time.Duration) {
		t.Helper()
		for _, q := range []string{
			`UPDATE messages SET created_at = created_at - make_interval(secs => $1)`,
			`UPDATE agent_runs SET created_at = created_at - make_interval(secs => $1), started_at = started_at - make_interval(secs => $1),
				finished_at = finished_at - make_interval(secs => $1)`,
			`UPDATE tasks SET claimed_at = claimed_at - make_interval(secs => $1), status_note_at = status_note_at - make_interval(secs => $1)`,
		} {
			if _, err := e.Pool.Exec(ctx, q, d.Seconds()); err != nil {
				t.Fatal(err)
			}
		}
	}
	tick := func() []system1.IdleResult {
		t.Helper()
		rs, err := lulls.IdleTick(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return rs
	}

	// Elliot is woken in the task's thread and claims it with his run's
	// token; a person claims the other task.
	b.Post(rm.Slug, "@elliot please claim and do this", map[string]any{"thread_id": task.MessageID})
	c := openClaim(t, runner)
	if c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("elliot: %+v", c)
	}
	el := e.Bearer(c.Run.Token)
	el.Do("POST", "/api/v1/tasks/"+task.ID+"/claim", nil).Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/tasks/"+mine.ID+"/claim", nil).Expect(t, http.StatusOK)

	// Claimed with a running run: not idle, however long it runs.
	pass(45 * time.Minute)
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("idle while running: %+v", rs)
	}
	var got struct {
		Task store.Task `json:"task"`
	}
	b.Do("GET", "/api/v1/tasks/"+task.ID, nil).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Task.WorkingSince == nil || got.Task.ClaimedAt == nil {
		t.Fatalf("working task %+v", got.Task)
	}
	// A recent status note: not idle, even with the run finished.
	// The run ends waiting, so its end wakes nobody (0060).
	el.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status_note": "Retry loop done; tests next.", "waits_on": []string{mine.ID}}).Expect(t, http.StatusOK)
	finish(runner, c)
	b.Do("GET", "/api/v1/tasks/"+task.ID, nil).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Task.WorkingSince != nil {
		t.Fatalf("still working after the run %+v", got.Task)
	}
	pass(10 * time.Minute)
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("idle after a recent note: %+v", rs)
	}
	// A recent message in its thread (a person's): not idle either. It
	// wakes elliot, who is in the thread; he answers at once (claim
	// finishes the run).
	pass(25 * time.Minute)
	b.Post(rm.Slug, "How is it going?", map[string]any{"thread_id": task.MessageID})
	if c := openClaim(t, runner); c == nil || c.Run.Agent.Handle != "elliot" || c.Run.Reason != "reply" {
		t.Fatalf("thread reply: %+v", c)
	} else {
		e.Bearer(c.Run.Token).Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"waits_on": []string{mine.ID}}).Expect(t, http.StatusOK)
		finish(runner, c)
	}
	pass(10 * time.Minute)
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("idle after a thread message: %+v", rs)
	}

	// Claimed, no run, nothing for 30 minutes: the lead is woken once, by a
	// message in the room naming the task, its agent and its note. The
	// task a person claimed is never checked.
	pass(25 * time.Minute)
	rs := tick()
	if len(rs) != 1 || rs[0].Message == nil || len(rs[0].Runs) != 1 || len(rs[0].Tasks) != 1 || rs[0].Tasks[0].ID != task.ID {
		t.Fatalf("idle: %+v", rs)
	}
	m := rs[0].Message
	if m.Author.ID != brennan.ID || m.Via == nil || m.Via.Label != store.IdleLabel || !strings.HasPrefix(m.Body, "@paige ") ||
		!strings.Contains(m.Body, "Fix the upload retry") || !strings.Contains(m.Body, task.ID[:8]) || !strings.Contains(m.Body, "claimed by elliot") || strings.Contains(m.Body, "@elliot") ||
		!strings.Contains(m.Body, "Retry loop done") || strings.Contains(m.Body, "Mine, by hand") || m.NeedsHuman {
		t.Fatalf("check message %+v", m)
	}
	if r := rs[0].Runs[0]; r.AgentHandle != "paige" || r.Reason != "check" {
		t.Fatalf("run %+v", r)
	}
	pc := openClaim(t, runner)
	if pc == nil || pc.Run.Agent.Handle != "paige" || pc.Run.Reason != "check" || pc.Run.Trigger == nil || pc.Run.Trigger.ID != m.ID {
		t.Fatalf("claimed %+v", pc)
	}
	// While the lead's check runs, and after: no second wake while nothing
	// changes. The lead's own message in the task's thread is not a change.
	pm := e.Bearer(pc.Run.Token)
	pm.Post(rm.Slug, "Noted; looking into it.", map[string]any{"thread_id": task.MessageID})
	finish(runner, pc)
	for i := 0; i < 3; i++ {
		pass(45 * time.Minute)
		if rs := tick(); len(rs) != 0 {
			t.Fatalf("woken again with nothing changed (%d): %+v", i, rs)
		}
	}

	// Something changes (a new status note); once that goes idle too, the
	// Lead is woken again.
	b.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status_note": "Blocked on the S3 credentials."}).Expect(t, http.StatusOK)
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("idle right after a note: %+v", rs)
	}
	pass(45 * time.Minute)
	rs = tick()
	if len(rs) != 1 || rs[0].Message == nil || !strings.Contains(rs[0].Message.Body, "Blocked on the S3 credentials") {
		t.Fatalf("after a change: %+v", rs)
	}
	finish(runner, openClaim(t, runner))

	// Same limits as any agent wake: the lead out of runs today → not woken,
	// and tried again later (not marked).
	b.Do("PATCH", "/api/v1/agents/paige", map[string]any{"max_runs_per_day": 1}).Expect(t, http.StatusOK)
	b.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status_note": "Still blocked."}).Expect(t, http.StatusOK)
	pass(45 * time.Minute)
	rs = tick()
	if len(rs) != 1 || rs[0].Message != nil || !strings.Contains(rs[0].Why, "used its runs") {
		t.Fatalf("spent: %+v", rs)
	}
	b.Do("PATCH", "/api/v1/agents/paige", map[string]any{"max_runs_per_day": 0}).Expect(t, http.StatusOK)
	// The room's budget for agents waking agents is used up: the check is
	// posted but held for a person.
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_budget": 0}).Expect(t, http.StatusOK)
	rs = tick()
	if len(rs) != 1 || rs[0].Message == nil || !rs[0].Message.NeedsHuman || len(rs[0].Runs) != 0 {
		t.Fatalf("held: %+v", rs)
	}
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_budget": nil}).Expect(t, http.StatusOK)

	// Idle checks off; a released task is not claimed, so not checked.
	b.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status_note": "Gave up for today."}).Expect(t, http.StatusOK)
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"idle_minutes": 0}).Expect(t, http.StatusOK)
	pass(45 * time.Minute)
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("idle checks off: %+v", rs)
	}
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"idle_minutes": 30}).Expect(t, http.StatusOK)
	b.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status": "open"}).Expect(t, http.StatusOK)
	pass(45 * time.Minute)
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("open task checked: %+v", rs)
	}
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"idle_minutes": 2000}).Expect(t, http.StatusBadRequest)
}

// Two servers on the same pass send one idle check between them: each
// claims the tasks before posting, and a claim that loses names nothing.
// A check that could not be posted is unclaimed, so it is tried again.
func TestIdleCheckOnce(t *testing.T) {
	laya := guardLaya(t)
	defer laya.Close()
	e, svc, brennan, rm, runner := lullSetup(t, laya.URL)
	b := e.As(brennan)
	ctx := context.Background()
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "paige", "runtime": "claude", "role": "Team lead: hands out tasks."}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "paige"}).Expect(t, http.StatusOK)
	team := e.Team(brennan, rm)
	e.GrantLead("paige")
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"lead": "paige", "lull_minutes": 0, "idle_minutes": 30}).Expect(t, http.StatusOK)
	var out struct {
		Task store.Task `json:"task"`
	}
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Fix the upload retry"}).Expect(t, http.StatusCreated).JSON(t, &out)
	task := out.Task
	// It waits on another task (0156), so its run end leaves it resting.
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Set up CI"}).Expect(t, http.StatusCreated).JSON(t, &out)
	ci := out.Task
	dropLeadWakes(t, e) // the lead's wake for the new tasks (0177) isn't what this test is about
	b.Post(rm.Slug, "@elliot please claim and do this", map[string]any{"thread_id": task.MessageID})
	c := openClaim(t, runner)
	if c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("elliot: %+v", c)
	}
	e.Bearer(c.Run.Token).Do("POST", "/api/v1/tasks/"+task.ID+"/claim", nil).Expect(t, http.StatusOK)
	e.Bearer(c.Run.Token).Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"waits_on": []string{ci.ID}}).Expect(t, http.StatusOK)
	finish(runner, c)
	for _, q := range []string{
		`UPDATE messages SET created_at = created_at - interval '40 minutes'`,
		`UPDATE agent_runs SET created_at = created_at - interval '40 minutes', started_at = started_at - interval '40 minutes',
			finished_at = finished_at - interval '40 minutes'`,
		`UPDATE tasks SET claimed_at = claimed_at - interval '40 minutes'`,
	} {
		if _, err := e.Pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	// Both servers read the task as idle; only the first claim wins.
	now := time.Now()
	one, err := e.Store.IdleTeams(ctx, now)
	if err != nil || len(one) != 1 || len(one[0].Tasks) != 1 {
		t.Fatalf("server 1 read: %+v %v", one, err)
	}
	two, err := e.Store.IdleTeams(ctx, now)
	if err != nil || len(two) != 1 || len(two[0].Tasks) != 1 {
		t.Fatalf("server 2 read: %+v %v", two, err)
	}
	if got, err := e.Store.ClaimIdle(ctx, one[0].Tasks, now); err != nil || len(got) != 1 {
		t.Fatalf("server 1 claim: %+v %v", got, err)
	}
	if got, err := e.Store.ClaimIdle(ctx, two[0].Tasks, now); err != nil || len(got) != 0 {
		t.Fatalf("server 2 claimed too: %+v %v", got, err)
	}
	// Server 1 could not post: it unclaims, and the task is idle again.
	if err := e.Store.UnclaimIdle(ctx, one[0].Tasks); err != nil {
		t.Fatal(err)
	}
	if again, err := e.Store.IdleTeams(ctx, now); err != nil || len(again) != 1 {
		t.Fatalf("after unclaim: %+v %v", again, err)
	}

	// Two ticks at once: one check, one lead run.
	lulls := []*system1.Lulls{{Store: e.Store, Guard: svc.GuardPost}, {Store: e.Store, Guard: svc.GuardPost}}
	results := make(chan []system1.IdleResult, 2)
	start := make(chan struct{})
	for _, l := range lulls {
		go func(l *system1.Lulls) {
			<-start
			rs, err := l.IdleTick(ctx)
			if err != nil {
				t.Error(err)
			}
			results <- rs
		}(l)
	}
	close(start)
	posted := 0
	for range lulls {
		for _, r := range <-results {
			if r.Message != nil {
				posted++
			}
		}
	}
	var checks, runs int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM messages WHERE via_label = $1`, store.IdleLabel).Scan(&checks); err != nil {
		t.Fatal(err)
	}
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM agent_runs x JOIN members m ON m.id = x.agent_id WHERE m.handle = 'paige' AND x.reason = 'check'`).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if posted != 1 || checks != 1 || runs != 1 {
		t.Fatalf("posted %d, checks %d, lead check runs %d; want 1 each", posted, checks, runs)
	}
}

// dropLeadWakes drops the lead's queued wakes (reason queue): creating
// unassigned tasks wakes the lead to plan them (0177), which the checks
// tested here don't involve.
func dropLeadWakes(t *testing.T, e *tu.Env) {
	t.Helper()
	tag, err := e.Pool.Exec(context.Background(), `DELETE FROM agent_runs WHERE reason = 'queue' AND status = 'queued'`)
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("%d lead wakes queued for the new tasks, want 1", tag.RowsAffected())
	}
}
