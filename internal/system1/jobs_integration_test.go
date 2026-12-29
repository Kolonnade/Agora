package system1_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
)

// Job checks against Postgres (0050): in a pipeline team, a build job
// queued longer than the limit wakes the lead, once per state, saying why it
// waits (the owner's runner doesn't take pipeline jobs, or none is online,
// or the runner stopped mid-job); a job that has not waited long, a task
// that moved on, or a team without the pipeline wakes nobody.
func TestJobCheckWakesLead(t *testing.T) {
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
	tick := func() []system1.JobResult {
		t.Helper()
		rs, err := lulls.JobTick(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return rs
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := e.Pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	var out struct {
		Task store.Task `json:"task"`
	}
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Fix the @blake upload retry", "issue": "12"}).Expect(t, http.StatusCreated).JSON(t, &out)
	task := out.Task
	// Elliot has claimed it and set it needs_build: a build job is queued
	// for brennan's runner (set up directly: the routing is the API's).
	var elliot string
	if err := e.Pool.QueryRow(ctx, `SELECT id FROM members WHERE handle = 'elliot'`).Scan(&elliot); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE tasks SET status = 'needs_build', claimed_member_id = $2, claimed_at = now() WHERE id = $1`, task.ID, elliot)
	var job string
	if err := e.Pool.QueryRow(ctx, `INSERT INTO task_jobs (task_id, team_id, kind, agent_id, owner_id) VALUES ($1, $2, 'build', $3, $4) RETURNING id`,
		task.ID, team.ID, elliot, brennan.ID).Scan(&job); err != nil {
		t.Fatal(err)
	}

	// Pipeline off: nothing, however long it waited.
	exec(`UPDATE task_jobs SET created_at = now() - interval '20 minutes'`)
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("pipeline off: %+v", rs)
	}
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"pipeline": true}).Expect(t, http.StatusOK)
	// Queued for 5 minutes: not yet.
	exec(`UPDATE task_jobs SET created_at = now() - interval '5 minutes'`)
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("5 minutes: %+v", rs)
	}
	// 11 minutes, with brennan's runner online but not taking task jobs.
	exec(`UPDATE task_jobs SET created_at = now() - interval '11 minutes'`)
	rs := tick()
	if len(rs) != 1 || rs[0].Message == nil || len(rs[0].Runs) != 1 || rs[0].Jobs != 1 {
		t.Fatalf("job check: %+v", rs)
	}
	body := rs[0].Message.Body
	if !strings.HasPrefix(body, "@paige team "+team.Slug+"'s pipeline has 1 job waiting longer than 10m0s") ||
		!strings.Contains(body, task.ID[:8]) || !strings.Contains(body, "issue 12") || !strings.Contains(body, "build for coder elliot") ||
		!strings.Contains(body, "brennan's runner is online but was not started with --pipeline") || strings.Contains(body, "@blake") ||
		strings.Contains(body, "@elliot") || strings.Contains(body, "@brennan") {
		t.Fatalf("body: %s", body)
	}
	if m := rs[0].Message; m.Via == nil || m.Via.Label != store.JobLabel {
		t.Fatalf("via %+v", m.Via)
	}
	c := openClaim(t, runner)
	if c == nil || c.Run.Agent.Handle != "paige" {
		t.Fatalf("Lead run: %+v", c)
	}
	finish(runner, c)
	// The same state: not again.
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("repeat: %+v", rs)
	}

	// The job was queued again (a new job) while the runner is offline:
	// the lead's runner (the same) is offline too, so nothing is posted and
	// it is tried again later.
	exec(`UPDATE task_jobs SET status = 'cancelled' WHERE id = $1`, job)
	exec(`INSERT INTO task_jobs (task_id, team_id, kind, agent_id, owner_id, created_at) VALUES ($1, $2, 'build', $3, $4, now() - interval '30 minutes')`,
		task.ID, team.ID, elliot, brennan.ID)
	exec(`UPDATE runners SET seen_at = now() - interval '10 minutes'`)
	if rs := tick(); len(rs) != 1 || rs[0].Message != nil || rs[0].Why != "the lead's runner is offline" {
		t.Fatalf("Lead offline: %+v", rs)
	}
	heartbeat(t, runner, "claude")
	exec(`UPDATE runners SET kinds = '{task_job,task_review}'`)
	// Online and taking task jobs, but it hasn't taken this one.
	rs = tick()
	if len(rs) != 1 || rs[0].Message == nil || !strings.Contains(rs[0].Message.Body, "brennan's runner takes pipeline jobs but has not taken it (busy)") {
		t.Fatalf("busy runner: %+v", rs)
	}
	finish(runner, openClaim(t, runner))

	// A job running past its lease: its runner stopped.
	exec(`UPDATE task_jobs SET status = 'running', attempt = 1, claimed_at = now() - interval '70 minutes' WHERE status = 'queued'`)
	rs = tick()
	if len(rs) != 1 || rs[0].Message == nil || !strings.Contains(rs[0].Message.Body, "the runner that took it stopped reporting it (attempt 1)") {
		t.Fatalf("stopped runner: %+v", rs)
	}
	finish(runner, openClaim(t, runner))

	// The task moved on (a person set it back to claimed): its job no
	// longer counts, and a new waiting state with nothing in it wakes
	// nobody.
	exec(`UPDATE tasks SET status = 'claimed' WHERE id = $1`, task.ID)
	exec(`UPDATE teams SET job_state = ''`)
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("task moved on: %+v", rs)
	}
}

// JobWhy names the reason a job waits.
func TestJobWhy(t *testing.T) {
	j := func(status, kind string, online, pipeline bool) store.WaitingJob {
		return store.WaitingJob{TaskJob: store.TaskJob{Status: status, Kind: kind, Attempt: 2}, Owner: "mina", Online: online, Pipeline: pipeline}
	}
	home := func(w store.WaitingJob, online, pipeline bool) store.WaitingJob {
		w.Home = &store.HomeRunner{Name: "studio", Online: online, Pipeline: pipeline}
		return w
	}
	for _, c := range []struct {
		j    store.WaitingJob
		want string
	}{
		{j("queued", "build", false, false), "no runner of mina is online"},
		{j("queued", "build", true, false), "mina's runner is online but was not started with --pipeline, or has an older kolo"},
		{j("queued", "build", true, true), "mina's runner takes pipeline jobs but has not taken it (busy)"},
		{j("queued", "merge", true, true), "mina's runner takes pipeline jobs but has not taken it (busy, or another merge of the team is running)"},
		{j("running", "merge", true, true), "the runner that took it stopped reporting it (attempt 2)"},
		// The task's home runner (0055), when the owner has others.
		{home(j("queued", "build", true, true), false, false), "waiting for studio, which holds the task's worktree (offline; or move the task: kolo task move-worktree)"},
		{home(j("queued", "merge", true, true), true, false), "waiting for studio, which holds the task's worktree (not started with --pipeline, or has an older kolo)"},
		{home(j("queued", "build", true, true), true, true), "mina's runner takes pipeline jobs but has not taken it (busy)"},
	} {
		if got := system1.JobWhy(c.j); got != c.want {
			t.Errorf("%+v: %q, want %q", c.j, got, c.want)
		}
	}
}
