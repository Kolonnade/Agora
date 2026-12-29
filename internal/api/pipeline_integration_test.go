package api_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// pipeEnv is a team (#core, linked to github.com/acme/demo) with the
// pipeline on: coders elliot and quinn, reviewer vera, lead paige, all
// brennan's hosted agents, and brennan's runner.
type pipeEnv struct {
	e      *tu.Env
	b      *tu.Client
	room   store.Room
	team   store.Team
	runner *tu.Client
	// open are the agents' runs in progress (their tokens work until
	// they finish), by handle.
	open map[string]string
}

func newPipeEnv(t *testing.T) *pipeEnv {
	t.Helper()
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	core := e.Room(brennan, "Core")
	b := e.As(brennan)
	for _, h := range []string{"elliot", "quinn", "vera", "paige"} {
		createAgent(t, b, map[string]any{"handle": h, "runtime": "claude"})
		b.Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	team := e.Team(brennan, core)
	e.LinkRepo(core.Slug, "https://github.com/acme/demo.git")
	var out struct {
		Team   store.Team        `json:"team"`
		Duties map[string]string `json:"duties"`
	}
	e.GrantLead("paige")
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"pipeline": true, "lead": "paige",
		"duties": map[string]string{"elliot": "coder", "@quinn": "coder", "vera": "reviewer"}}).Expect(t, http.StatusOK).JSON(t, &out)
	if !out.Team.Pipeline || out.Duties["elliot"] != "coder" || out.Duties["quinn"] != "coder" || out.Duties["vera"] != "reviewer" || len(out.Duties) != 3 {
		t.Fatalf("team %+v duties %v", out.Team, out.Duties)
	}
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2"}},
		"kinds": []string{"git_status", "task_job", "task_review"}}).Expect(t, http.StatusOK)
	return &pipeEnv{e: e, b: b, room: core, team: out.Team, runner: runner, open: map[string]string{}}
}

// pipeClaim is a runner claim: an agent run or a task job.
type pipeClaim struct {
	Run struct {
		ID     string `json:"id"`
		Kind   string `json:"kind"`
		Token  string `json:"token"`
		Reason string `json:"reason"`
		Agent  struct {
			Handle string `json:"handle"`
		} `json:"agent"`
		TaskID   *string        `json:"task_id"`
		Trigger  *store.Message `json:"trigger"`
		Pipeline *struct {
			Role   string          `json:"role"`
			Branch string          `json:"branch"`
			Base   string          `json:"base"`
			Repo   *store.RoomRepo `json:"repo"`
		} `json:"pipeline"`
		Job *struct {
			ID    string `json:"id"`
			Kind  string `json:"kind"`
			Agent struct {
				Handle string `json:"handle"`
			} `json:"agent"`
			Task struct {
				ID    string `json:"id"`
				Issue string `json:"issue"`
			} `json:"task"`
			Branch string          `json:"branch"`
			Commit string          `json:"commit"`
			Main   string          `json:"main"`
			Base   string          `json:"base"`
			Repo   *store.RoomRepo `json:"repo"`
		} `json:"job"`
	} `json:"run"`
}

func (x *pipeEnv) claim(t *testing.T) *pipeClaim {
	t.Helper()
	r := x.runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0, "kinds": []string{"git_status", "task_job", "task_review"}})
	if r.Status == http.StatusNoContent {
		return nil
	}
	r.Expect(t, http.StatusOK)
	var c pipeClaim
	r.JSON(t, &c)
	return &c
}

// agentRun finishes the agent's run in progress, if any, then claims the
// next run, which must be handle's in task; it returns a client with the
// run's token (valid until the agent's next agentRun).
func (x *pipeEnv) agentRun(t *testing.T, handle string, task store.Task) (*tu.Client, *pipeClaim) {
	t.Helper()
	if id := x.open[handle]; id != "" {
		x.runner.Do("POST", "/api/v1/runner/runs/"+id+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
		delete(x.open, handle)
	}
	c := x.claim(t)
	if c == nil || c.Run.Kind != "agent" || c.Run.Agent.Handle != handle || c.Run.TaskID == nil || *c.Run.TaskID != task.ID {
		t.Fatalf("want a run for @%s on %s, got %+v", handle, task.ID[:8], c)
	}
	x.open[handle] = c.Run.ID
	return x.e.Bearer(c.Run.Token), c
}

func (x *pipeEnv) job(t *testing.T, kind string, task store.Task) *pipeClaim {
	t.Helper()
	c := x.claim(t)
	if c == nil || c.Run.Kind != "task_job" || c.Run.Job == nil || c.Run.Job.Kind != kind || c.Run.Job.Task.ID != task.ID {
		t.Fatalf("want a %s job for %s, got %+v", kind, task.ID[:8], c)
	}
	return c
}

// builtCommit is what finishJob says a build was made from.
const builtCommit = "0123456789abcdef0123456789abcdef01234567"

func (x *pipeEnv) finishJob(t *testing.T, c *pipeClaim, body map[string]any) {
	t.Helper()
	if c.Run.Job.Kind == "build" && body["status"] == "passed" && body["commit"] == nil {
		body["commit"] = builtCommit
	}
	if c.Run.Job.Kind == "build" && body["main"] == nil {
		body["main"] = strings.Repeat("0", 40)
	}
	x.runner.Do("POST", "/api/v1/runner/jobs/"+c.Run.Job.ID+"/finish", body).Expect(t, http.StatusOK)
}

func (x *pipeEnv) task(t *testing.T, id string) store.Task {
	t.Helper()
	var out taskOut
	x.b.Do("GET", "/api/v1/tasks/"+id, nil).Expect(t, http.StatusOK).JSON(t, &out)
	return out.Task
}

func (x *pipeEnv) noClaim(t *testing.T, what string) {
	t.Helper()
	if c := x.claim(t); c != nil {
		t.Fatalf("%s: unexpected claim %+v", what, c.Run)
	}
}

// lastInThread is the newest message in the task's thread.
func (x *pipeEnv) lastInThread(t *testing.T, task store.Task) store.Message {
	t.Helper()
	var m store.Message
	var via string
	err := x.e.Pool.QueryRow(context.Background(), `SELECT body, via_label FROM messages WHERE thread_id = $1 ORDER BY seq DESC LIMIT 1`, task.MessageID).
		Scan(&m.Body, &via)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// The status-driven pipeline end to end on the server: assignment wakes
// the coder with its worktree role; needs_build queues a build job for its
// runner; a failed build goes back to the coder with the output; a passed
// one goes to the reviewer with the diff; changes requested go back to
// the coder; approval queues the merge; the merge marks the task done with
// its commit (0018).
func TestPipelineRoutesStatusChanges(t *testing.T) {
	x := newPipeEnv(t)
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Fix the login bug", "assignee": "@elliot", "issue": "0007"})
	if task.Issue == nil || *task.Issue != "0007" {
		t.Fatalf("issue %v", task.Issue)
	}
	x.b.Do("POST", "/api/v1/tasks", map[string]any{"room": x.room.Slug, "title": "Again", "issue": "0007"}).Expect(t, http.StatusConflict)

	elliot, c := x.agentRun(t, "elliot", task)
	if p := c.Run.Pipeline; p == nil || p.Role != "coder" || p.Branch != "agora/"+task.ID[:8] || p.Base != "main" || p.Repo == nil || p.Repo.Remote != "github.com/acme/demo" {
		t.Fatalf("pipeline %+v", c.Run.Pipeline)
	}
	path := "/api/v1/tasks/" + task.ID
	// needs_build needs the coder's claim (its worktree).
	if r := elliot.Do("PATCH", path, map[string]any{"status": "needs_build"}); r.Status != http.StatusConflict || r.ErrCode() != "no_coder" {
		t.Fatalf("needs_build unclaimed: %d %s", r.Status, r.ErrCode())
	}
	elliot.Do("POST", path+"/claim", nil).Expect(t, http.StatusOK)
	elliot.Do("PATCH", path, map[string]any{"status": "needs_build", "status_note": "Fixed the redirect."}).Expect(t, http.StatusOK)
	if m := x.lastInThread(t, task); !strings.Contains(m.Body, "**Build queued** for @elliot's runner") || strings.Contains(m.Body, "No runner can take it") {
		t.Fatalf("thread: %q", m.Body)
	}

	// A failed build goes back to the coder, with the output.
	j := x.job(t, "build", task)
	if j.Run.Job.Agent.Handle != "elliot" || j.Run.Job.Branch != "agora/"+task.ID[:8] || j.Run.Job.Task.Issue != "0007" || j.Run.Job.Repo == nil {
		t.Fatalf("job %+v", j.Run.Job)
	}
	x.finishJob(t, j, map[string]any{"status": "failed", "output": "--- FAIL: TestLogin (0.01s)\n    login_test.go:12: got 302"})
	got := x.task(t, task.ID)
	if got.Status != "changes_requested" || got.BuildFailures != 1 || got.ReviewRounds != 1 || got.ClaimedBy == nil {
		t.Fatalf("after a failed build: %+v", got)
	}
	if m := x.lastInThread(t, task); !strings.Contains(m.Body, "**The build failed.**") || !strings.Contains(m.Body, "TestLogin") || !strings.Contains(m.Body, "@elliot please make the changes") {
		t.Fatalf("thread: %q", m.Body)
	}
	elliot, _ = x.agentRun(t, "elliot", task)
	// Reporting the same job again is refused.
	x.runner.Do("POST", "/api/v1/runner/jobs/"+j.Run.Job.ID+"/finish", map[string]any{"status": "passed"}).Expect(t, http.StatusConflict)

	// A passed build goes to the reviewer, never the coder, with the diff.
	elliot.Do("PATCH", path, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	j = x.job(t, "build", task)
	x.finishJob(t, j, map[string]any{"status": "passed", "diff": "login.go | 2 +-\n\n-return 302\n+return 200", "commit": "abcdef1234"})
	got = x.task(t, task.ID)
	if got.Status != "in_review" || got.Assignee == nil || *got.Assignee != "vera" {
		t.Fatalf("after a passed build: %+v", got)
	}
	vera, vc := x.agentRun(t, "vera", task)
	if vc.Run.Pipeline == nil || vc.Run.Pipeline.Role != "reviewer" {
		t.Fatalf("reviewer pipeline %+v", vc.Run.Pipeline)
	}
	if m := x.lastInThread(t, task); !strings.Contains(m.Body, "@vera please review") || !strings.Contains(m.Body, "+return 200") {
		t.Fatalf("thread: %q", m.Body)
	}
	// The coder can't approve its own work.
	if r := elliot.Do("PATCH", path, map[string]any{"status": "approved"}); r.Status != http.StatusForbidden || r.ErrCode() != "own_work" {
		t.Fatalf("self-approval: %d %s", r.Status, r.ErrCode())
	}
	vera.Do("PATCH", path, map[string]any{"status": "changes_requested", "note": "Add a test for the 200."}).Expect(t, http.StatusOK)
	got = x.task(t, task.ID)
	if got.Status != "changes_requested" || got.ReviewRounds != 2 || *got.Assignee != "elliot" {
		t.Fatalf("after changes requested: %+v", got)
	}
	elliot, _ = x.agentRun(t, "elliot", task)

	elliot.Do("PATCH", path, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	x.finishJob(t, x.job(t, "build", task), map[string]any{"status": "passed", "diff": "d"})
	vera, _ = x.agentRun(t, "vera", task)
	// Approval comes from review only.
	x.approve(t, vera, task)
	m := x.job(t, "merge", task)
	x.noClaim(t, "the merge job is running")
	x.finishJob(t, m, map[string]any{"status": "passed", "commit": "0123456789abcdef"})
	got = x.task(t, task.ID)
	if got.Status != "done" || got.MergeCommit != "0123456789abcdef" || got.StatusNote != "Merged as 01234567." {
		t.Fatalf("after the merge: %+v", got)
	}
	if m := x.lastInThread(t, task); !strings.Contains(m.Body, "**Merged** into the main branch as `01234567`") || !strings.Contains(m.Body, "Issue 0007 is marked resolved") {
		t.Fatalf("thread: %q", m.Body)
	}
	x.noClaim(t, "a merged task")
	var jobs struct {
		Jobs []store.TaskJob `json:"jobs"`
	}
	x.b.Do("GET", path+"/jobs", nil).Expect(t, http.StatusOK).JSON(t, &jobs)
	if len(jobs.Jobs) != 4 || jobs.Jobs[0].Status != "failed" || jobs.Jobs[3].Kind != "merge" || jobs.Jobs[3].Status != "passed" {
		t.Fatalf("jobs %+v", jobs.Jobs)
	}
}

// Merges run one at a time per team; a merge conflict and a job error go
// to the right place; a person's change overtakes a running job.
func TestPipelineMergesOneAtATime(t *testing.T) {
	x := newPipeEnv(t)
	// Two tasks, two coders, both approved.
	var tasks []store.Task
	coders := []string{"elliot", "quinn"}
	for _, h := range coders {
		tasks = append(tasks, newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Task for " + h, "assignee": "@" + h}))
	}
	var cs []*tu.Client
	for i, h := range coders {
		c, _ := x.agentRun(t, h, tasks[i])
		cs = append(cs, c)
	}
	for i, c := range cs {
		c.Do("POST", "/api/v1/tasks/"+tasks[i].ID+"/claim", nil).Expect(t, http.StatusOK)
		c.Do("PATCH", "/api/v1/tasks/"+tasks[i].ID, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	}
	// Builds run side by side.
	b0, b1 := x.job(t, "build", tasks[0]), x.job(t, "build", tasks[1])
	x.finishJob(t, b1, map[string]any{"status": "passed", "diff": "d"})
	x.finishJob(t, b0, map[string]any{"status": "passed", "diff": "d"})
	vera, _ := x.agentRun(t, "vera", tasks[1])
	x.approve(t, vera, tasks[1])
	second := x.job(t, "merge", tasks[1])
	vera, _ = x.agentRun(t, "vera", tasks[0])
	x.approve(t, vera, tasks[0])
	x.noClaim(t, "a second merge while the first runs")
	x.finishJob(t, second, map[string]any{"status": "error", "output": "main is checked out in /x with uncommitted changes"})
	first := x.job(t, "merge", tasks[0])
	// The first conflicts: back to its coder.
	x.finishJob(t, first, map[string]any{"status": "conflict", "output": "Rebasing conflicts in:\nlogin.go"})
	got := x.task(t, tasks[0].ID)
	if got.Status != "changes_requested" || *got.Assignee != "elliot" {
		t.Fatalf("after a conflict: %+v", got)
	}
	if m := x.lastInThread(t, tasks[0]); !strings.Contains(m.Body, "**The merge conflicts**") || !strings.Contains(m.Body, "login.go") {
		t.Fatalf("thread: %q", m.Body)
	}
	x.agentRun(t, "elliot", tasks[0])
	// An error on the runner blocks the task for the lead.
	got = x.task(t, tasks[1].ID)
	if got.Status != "blocked" || !strings.HasPrefix(got.StatusNote, "Pipeline: the merge job failed on the runner: main is checked out") {
		t.Fatalf("after a job error: %+v", got)
	}
	// A person moves it on by hand; a stale job report is only recorded.
	x.b.Do("PATCH", "/api/v1/tasks/"+tasks[1].ID, map[string]any{"status": "in_review"}).Expect(t, http.StatusOK)
	if got = x.task(t, tasks[1].ID); got.Status != "in_review" || *got.Assignee != "vera" {
		t.Fatalf("in_review by hand: %+v", got)
	}
	x.agentRun(t, "vera", tasks[1])
	// Cancelling drops queued jobs.
	x.b.Do("PATCH", "/api/v1/tasks/"+tasks[1].ID, map[string]any{"status": "approved"}).Expect(t, http.StatusOK)
	x.b.Do("PATCH", "/api/v1/tasks/"+tasks[1].ID, map[string]any{"status": "cancelled"}).Expect(t, http.StatusOK)
	x.noClaim(t, "a cancelled task's merge")
}

// Teams without the pipeline keep the old behaviour: new statuses are
// labels, nothing is routed and nothing is queued (but the lead's wake to
// plan the new unassigned task, 0177).
func TestPipelineOffRoutesNothing(t *testing.T) {
	x := newPipeEnv(t)
	x.b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"pipeline": false}).Expect(t, http.StatusOK)
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Plain task"})
	if tag, err := x.e.Pool.Exec(context.Background(), `DELETE FROM agent_runs WHERE reason = 'queue' AND status = 'queued'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the lead's wake for the new task: %v %v", tag, err)
	}
	x.b.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	x.b.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status": "approved"}).Expect(t, http.StatusOK)
	x.noClaim(t, "a team without the pipeline")
	// Duties are for agents on the team.
	x.b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"duties": map[string]string{"brennan": "coder"}}).Expect(t, http.StatusBadRequest)
	x.b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"duties": map[string]string{"nobody": "coder"}}).Expect(t, http.StatusBadRequest)
	x.b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"duties": map[string]string{"elliot": "boss"}}).Expect(t, http.StatusBadRequest)
}

// "Create this team": the roster's agents, on the team and in its rooms,
// with the lead, duties and pipeline set; a taken handle refuses it all.
func TestRosterCreatesTheTeam(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	core := e.Room(brennan, "Core", blake)
	team := e.Team(brennan, core)
	b := e.As(brennan)
	e.As(blake).Do("POST", "/api/v1/teams/"+team.Slug+"/roster", map[string]any{}).Expect(t, http.StatusForbidden)
	b.Do("POST", "/api/v1/teams/"+team.Slug+"/roster", map[string]any{"coders": 9}).Expect(t, http.StatusBadRequest)
	b.Do("POST", "/api/v1/teams/"+team.Slug+"/roster", map[string]any{"runtimes": map[string]any{"boss": map[string]string{"runtime": "claude"}}}).Expect(t, http.StatusBadRequest)
	var out struct {
		Team   store.Team          `json:"team"`
		Agents []store.RosterAgent `json:"agents"`
		Duties map[string]string   `json:"duties"`
	}
	b.Do("POST", "/api/v1/teams/"+team.Slug+"/roster", map[string]any{"prefix": "acme", "coders": 3,
		"runtimes": map[string]any{"reviewer": map[string]string{"runtime": "claude", "model": "claude-sonnet-5-5"}}}).Expect(t, http.StatusCreated).JSON(t, &out)
	var hs []string
	for _, a := range out.Agents {
		hs = append(hs, a.Role+":"+a.Handle)
	}
	if strings.Join(hs, " ") != "lead:acme-lead planner:acme-planner coder:acme-coder-1 coder:acme-coder-2 coder:acme-coder-3 reviewer:acme-reviewer" {
		t.Fatalf("agents %v", hs)
	}
	if !out.Team.Pipeline || out.Team.Lead == nil || *out.Team.Lead != "acme-lead" || out.Duties["acme-coder-3"] != "coder" || out.Duties["acme-reviewer"] != "reviewer" ||
		out.Duties["acme-planner"] != "planner" {
		t.Fatalf("team %+v duties %v", out.Team, out.Duties)
	}
	var ag struct {
		Agent store.Agent `json:"agent"`
	}
	b.Do("GET", "/api/v1/agents/acme-reviewer", nil).Expect(t, http.StatusOK).JSON(t, &ag)
	if ag.Agent.Runtime != "claude" || ag.Agent.Model != "claude-sonnet-5-5" || ag.Agent.Access != "workspace" || !strings.Contains(ag.Agent.Instructions, "reviewer") {
		t.Fatalf("reviewer %+v", ag.Agent)
	}
	b.Do("GET", "/api/v1/agents/acme-lead", nil).Expect(t, http.StatusOK).JSON(t, &ag)
	if ag.Agent.Access != "chat" || ag.Agent.MaxRunsPerDay == 0 || !slices.Contains(ag.Agent.Scopes, "rooms:create") ||
		len(store.MissingLeadScopes(ag.Agent.Scopes)) > 0 {
		t.Fatalf("pm %+v", ag.Agent)
	}
	// The roster's lead can be the lead (0063): the team has nothing to warn of.
	var got struct {
		LeadWarning *string `json:"lead_warning"`
	}
	b.Do("GET", "/api/v1/teams/"+team.Slug, nil).Expect(t, http.StatusOK).JSON(t, &got)
	if got.LeadWarning == nil || *got.LeadWarning != "" {
		t.Fatalf("roster team lead_warning %v", got.LeadWarning)
	}
	if in, _ := e.Store.IsRoomMember(context.Background(), core.ID, ag.Agent.ID); !in {
		t.Fatal("the lead is not in the team's room")
	}
	// Again with the same prefix: refused before anything is made.
	r := b.Do("POST", "/api/v1/teams/"+team.Slug+"/roster", map[string]any{"prefix": "acme", "planner": false})
	if r.Status != http.StatusConflict || !strings.Contains(r.Map(t)["error"].(map[string]any)["message"].(string), "@acme-lead is taken") {
		t.Fatalf("second roster: %d %v", r.Status, r.Map(t))
	}
}

// A coder's run that could not start on its runner (0196), on a pipeline
// team, before it claimed the task: no retry and no second failure post;
// the task is blocked with the runner's error as its note, and the lead
// is woken once.
func TestPipelineStartFailure(t *testing.T) {
	x := newPipeEnv(t)
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Rows on iPhone", "assignee": "@elliot"})
	_, c := x.agentRun(t, "elliot", task)
	errText := "could not start: starting the live claude runtime: creating a Belfry terminal for kolo runtime-host: dial unix /x/belfry.sock: connect: no such file or directory"
	x.runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "failed", "error": errText}).Expect(t, http.StatusOK)
	delete(x.open, "elliot")
	got := x.task(t, task.ID)
	if got.Status != "blocked" || !strings.Contains(got.StatusNote, "belfry.sock: connect: no such file or directory") {
		t.Fatalf("task %s %q", got.Status, got.StatusNote)
	}
	var queued []string
	rows, err := x.e.Pool.Query(context.Background(), `SELECT m.handle FROM agent_runs r JOIN members m ON m.id = r.agent_id WHERE r.status = 'queued'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var h string
		rows.Scan(&h)
		queued = append(queued, h)
	}
	rows.Close()
	if !slices.Equal(queued, []string{"paige"}) {
		t.Fatalf("queued %q: want the lead only, no retry for elliot", queued)
	}
	m := x.lastInThread(t, task)
	if !strings.Contains(m.Body, "@paige") || !strings.Contains(m.Body, "belfry.sock: connect: no such file or directory") {
		t.Fatalf("the lead's wake lacks the error: %s", m.Body)
	}
	var fails int
	x.e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM agent_runs WHERE status = 'failed'`).Scan(&fails)
	if fails != 1 {
		t.Fatalf("%d failed runs, want 1", fails)
	}
}

// Turning the pipeline off holds the jobs that wait, and a task that moves
// meanwhile, without the pipeline's checks, loses its job for good.
func TestPipelineOffHoldsJobs(t *testing.T) {
	x := newPipeEnv(t)
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Held", "assignee": "@elliot"})
	c, _ := x.agentRun(t, "elliot", task)
	c.Do("POST", "/api/v1/tasks/"+task.ID+"/claim", nil).Expect(t, http.StatusOK)
	set := func(status string) {
		x.b.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status": status}).Expect(t, http.StatusOK)
	}
	pipeline := func(on bool) {
		x.b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"pipeline": on}).Expect(t, http.StatusOK)
	}
	set("needs_build")
	pipeline(false)
	x.noClaim(t, "a build with the pipeline off")
	pipeline(true)
	x.finishJob(t, x.job(t, "build", task), map[string]any{"status": "passed", "diff": "d"})
	v, _ := x.agentRun(t, "vera", task)
	x.approve(t, v, task)
	pipeline(false)
	set("changes_requested")
	set("approved")
	pipeline(true)
	x.noClaim(t, "a merge approved while the pipeline was off")
}

// A step that a pause held is gone too once the task moves with the pipeline off,
// and a job is only for a task at its step.
func TestPipelineOffDropsHeldStep(t *testing.T) {
	x := newPipeEnv(t)
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Held", "assignee": "@elliot"})
	c, _ := x.agentRun(t, "elliot", task)
	c.Do("POST", "/api/v1/tasks/"+task.ID+"/claim", nil).Expect(t, http.StatusOK)
	set := func(status string) {
		x.b.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status": status}).Expect(t, http.StatusOK)
	}
	pipeline := func(on bool) {
		x.b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"pipeline": on}).Expect(t, http.StatusOK)
	}
	path := "/api/v1/teams/" + x.team.Slug + "/instruction"
	clock := useClock(x.e)
	held := func() (n int) {
		if err := x.e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM team_held_wakes WHERE task_id = $1 AND kind = 'route'`, task.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	x.b.Do("PUT", path, map[string]any{"text": "wait", "pause_new_work_at": clock.Now()}).Expect(t, http.StatusOK)
	set("needs_build")
	if held() != 1 {
		t.Fatal("the pause held nothing")
	}
	pipeline(false)
	set("changes_requested")
	set("needs_build")
	pipeline(true)
	if held() != 0 {
		t.Error("the step is still held")
	}
	x.b.Do("DELETE", path, nil).Expect(t, http.StatusNoContent)
	x.noClaim(t, "a build held before the pipeline was off")

	set("changes_requested")
	set("needs_build")
	if _, err := x.e.Pool.Exec(context.Background(), `UPDATE tasks SET status = 'changes_requested' WHERE id = $1`, task.ID); err != nil {
		t.Fatal(err)
	}
	x.noClaim(t, "a build of a task that left its step")
}

// reviewed is a task of elliot's whose build of commit passed, with vera's run to
// review it.
func (x *pipeEnv) reviewed(t *testing.T, title, commit string) (task store.Task, elliot, vera *tu.Client) {
	t.Helper()
	task = newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": title, "assignee": "@elliot"})
	elliot, _ = x.agentRun(t, "elliot", task)
	elliot.Do("POST", "/api/v1/tasks/"+task.ID+"/claim", nil).Expect(t, http.StatusOK)
	elliot.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	x.finishJob(t, x.job(t, "build", task), map[string]any{"status": "passed", "diff": "the diff", "commit": commit})
	vera, _ = x.agentRun(t, "vera", task)
	return task, elliot, vera
}

// approve approves the build under review now.
func (x *pipeEnv) approve(t *testing.T, c *tu.Client, task store.Task) {
	t.Helper()
	c.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status": "approved", "build": x.task(t, task.ID).ReviewBuild}).Expect(t, http.StatusOK)
}

// A merge is for the commit whose build was reviewed.
func TestPipelineMergesWhatWasReviewed(t *testing.T) {
	x := newPipeEnv(t)
	one, two, three := strings.Repeat("1", 40), strings.Repeat("1", 39)+"2", strings.Repeat("3", 40)
	task, elliot, vera := x.reviewed(t, "Reviewed", one)
	path := "/api/v1/tasks/" + task.ID
	x.b.Do("PATCH", path, map[string]any{"issue": "0012"}).Expect(t, http.StatusOK)
	other := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Another", "assignee": "@quinn"})
	quinn, _ := x.agentRun(t, "quinn", other)
	set := func(c *tu.Client, status string) {
		t.Helper()
		c.Do("PATCH", path, map[string]any{"status": status}).Expect(t, http.StatusOK)
	}
	build := func(commit string) {
		t.Helper()
		x.finishJob(t, x.job(t, "build", task), map[string]any{"status": "passed", "diff": "the diff", "commit": commit, "main": three})
	}
	if m := x.lastInThread(t, task); !strings.Contains(m.Body, "commit `"+one+"`") {
		t.Errorf("the thread doesn't say which commit: %q", m.Body)
	}
	refused := func(c *tu.Client, code string, build any) {
		t.Helper()
		body := map[string]any{"status": "approved"}
		if build != nil {
			body["build"] = build
		}
		if r := c.Do("PATCH", path, body); r.ErrCode() != code {
			t.Fatalf("approved %v: %d %s, want %s", build, r.Status, r.ErrCode(), code)
		}
	}
	first := x.task(t, task.ID).ReviewBuild
	refused(quinn, "not_reviewer", first)
	if r := elliot.Do("PATCH", path, map[string]any{"issue": "0013"}); r.ErrCode() != "in_review" {
		t.Errorf("the coder changed the issue: %d", r.Status)
	}
	elliot.Do("PATCH", path, map[string]any{"issue": "0012"}).Expect(t, http.StatusOK)

	// The same commit is built again, against another main.
	set(elliot, "needs_build")
	build(one)
	refused(vera, "newer_build", first)
	vera, _ = x.agentRun(t, "vera", task)
	first = x.task(t, task.ID).ReviewBuild
	if m := x.lastInThread(t, task); !strings.Contains(m.Body, "build `"+first+"`") || !strings.Contains(m.Body, "issue 0012 resolved") {
		t.Errorf("the thread doesn't say which build and issue: %q", m.Body)
	}

	// The coder has another commit built while the first is read.
	set(elliot, "needs_build")
	build(two)
	refused(vera, "newer_build", first)
	refused(vera, "build_needed", nil)
	refused(x.b, "newer_build", first) // a person, on a page from before
	refused(x.b, "newer_build", "")
	vera, _ = x.agentRun(t, "vera", task)
	refused(vera, "build_needed", nil)
	x.approve(t, vera, task)
	m := x.job(t, "merge", task)
	if m.Run.Job.Commit != two || m.Run.Job.Main != three {
		t.Fatalf("the merge is for %q on %q", m.Run.Job.Commit, m.Run.Job.Main)
	}

	// The branch had moved. Refused work, set to in_review by hand, is built and
	// reviewed again before anything is merged.
	x.finishJob(t, m, map[string]any{"status": "failed", "output": "it is at another commit"})
	if got := x.task(t, task.ID); got.Status != "changes_requested" || got.ReviewCommit != "" {
		t.Fatalf("after a refused merge: %+v", got)
	}
	var jobs struct {
		Jobs []store.TaskJob `json:"jobs"`
	}
	x.b.Do("GET", path+"/jobs", nil).Expect(t, http.StatusOK).JSON(t, &jobs)
	if j := jobs.Jobs[len(jobs.Jobs)-1]; j.Kind != "merge" || j.Commit != two {
		t.Errorf("the refused merge says it was for %q", j.Commit)
	}
	elliot, _ = x.agentRun(t, "elliot", task)
	set(elliot, "in_review")
	vera, _ = x.agentRun(t, "vera", task)
	set(vera, "approved")
	if got := x.task(t, task.ID); got.Status != "needs_build" {
		t.Fatalf("approved without a build: %+v", got)
	}
	build(three)
	vera, _ = x.agentRun(t, "vera", task)

	// Blocked and back, the review is still for that build, and shows its diff.
	set(vera, "blocked")
	set(x.b, "in_review")
	if m := x.lastInThread(t, task); !strings.Contains(m.Body, "commit `"+three+"`") || !strings.Contains(m.Body, "the diff") {
		t.Errorf("in review again: %q", m.Body)
	}
	vera, _ = x.agentRun(t, "vera", task)
	x.approve(t, vera, task)

	// Back to work: the merge that waits is gone, with its commit.
	set(x.b, "claimed")
	if got := x.task(t, task.ID); got.ReviewCommit != "" {
		t.Errorf("still has %s", got.ReviewCommit)
	}
	x.noClaim(t, "a merge of a task that is back at work")
}

// A task that was on a team without the pipeline has nothing reviewed: whoever
// set its status there wasn't checked.
func TestPipelineReviewEndsWithTheTeam(t *testing.T) {
	x := newPipeEnv(t)
	other := x.e.Team(store.Member{ID: x.team.OwnerID}, x.e.Room(store.Member{ID: x.team.OwnerID}, "Other"))
	task, _, vera := x.reviewed(t, "Moved", builtCommit)
	path := "/api/v1/tasks/" + task.ID
	move := func(team string) { x.b.Do("PATCH", path, map[string]any{"team": team}).Expect(t, http.StatusOK) }
	for _, st := range []string{"approved", "needs_build"} {
		x.b.Do("PATCH", path, map[string]any{"team": other.Slug, "status": st}).Expect(t, http.StatusBadRequest)
	}
	move(other.Slug)
	if got := x.task(t, task.ID); got.ReviewCommit != "" {
		t.Errorf("moved with %s", got.ReviewCommit)
	}
	_ = vera

	// The same with the pipeline off for a while.
	task, elliot, vera := x.reviewed(t, "Off", builtCommit)
	path = "/api/v1/tasks/" + task.ID
	pipeline := func(on bool) {
		x.b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"pipeline": on}).Expect(t, http.StatusOK)
	}
	pipeline(false)
	elliot.Do("PATCH", path, map[string]any{"status": "approved"}).Expect(t, http.StatusOK)
	pipeline(true)
	if got := x.task(t, task.ID); got.Status != "approved" || got.ReviewCommit != "" {
		t.Errorf("approved with the pipeline off: %+v", got)
	}
	x.noClaim(t, "a merge that the coder approved")
	_ = vera
}

// A change reviewed for one branch isn't merged into another.
func TestPipelineMergesIntoTheReviewedBranch(t *testing.T) {
	x := newPipeEnv(t)
	for _, when := range []string{"before the approval", "after it"} {
		task, _, vera := x.reviewed(t, "Branch "+when, builtCommit)
		link := func(remote, branch string) { x.e.LinkRepo(x.room.Slug, remote, branch) }
		if when == "after it" {
			x.approve(t, vera, task)
			link("https://github.com/acme/other.git", "main")
		} else {
			link("https://github.com/acme/demo.git", "develop")
			x.approve(t, vera, task)
		}
		b := x.job(t, "build", task)
		if got := x.task(t, task.ID); got.Status != "needs_build" || got.ReviewCommit != "" {
			t.Fatalf("%s: %+v", when, got)
		}
		x.finishJob(t, b, map[string]any{"status": "passed", "diff": "d"})
		vera, _ = x.agentRun(t, "vera", task)
		x.approve(t, vera, task)
		if m := x.job(t, "merge", task); m.Run.Job.Base != b.Run.Job.Base || m.Run.Job.Repo.Remote != b.Run.Job.Repo.Remote {
			t.Fatalf("%s: built for %s, merged into %s", when, b.Run.Job.Base, m.Run.Job.Base)
		} else {
			x.finishJob(t, m, map[string]any{"status": "passed", "commit": builtCommit})
		}
		link("https://github.com/acme/demo.git", "main")
	}
}

// A kolo from before 1.2.3 gets no jobs, and one that got a build before the
// server was updated can't have it reviewed.
func TestPipelineOldKolo(t *testing.T) {
	x := newPipeEnv(t)
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Old", "assignee": "@elliot"})
	elliot, _ := x.agentRun(t, "elliot", task)
	elliot.Do("POST", "/api/v1/tasks/"+task.ID+"/claim", nil).Expect(t, http.StatusOK)
	old := []string{"git_status", "task_job"}
	x.runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "kinds": old}).Expect(t, http.StatusOK)
	elliot.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	if m := x.lastInThread(t, task); !strings.Contains(m.Body, "**No runner can take it:**") || !strings.Contains(m.Body, "older than 1.2.3") {
		t.Errorf("the thread: %q", m.Body)
	}
	x.runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0, "kinds": old}).Expect(t, http.StatusNoContent)
	j := x.job(t, "build", task)
	x.runner.Do("POST", "/api/v1/runner/jobs/"+j.Run.Job.ID+"/finish", map[string]any{"status": "passed", "diff": "d", "commit": builtCommit}).Expect(t, http.StatusOK)
	if got := x.task(t, task.ID); got.Status != "blocked" || !strings.Contains(got.StatusNote, "older than 1.2.3") || got.ReviewCommit != "" {
		t.Errorf("after an old kolo's build: %+v", got)
	}
}

// The reviewer is told when the diff in the thread isn't all of it.
func TestPipelineReviewSaysWhatIsMissing(t *testing.T) {
	for name, c := range map[string]struct {
		diff string
		want bool
	}{
		"all of it":     {"git diff a b\n\n+x", false},
		"cut here":      {strings.Repeat("+x\n", 10000), true},
		"cut by kolo":   {"+x\n… (diff cut here)", true},
		"a binary file": {"+x\nBinary files a/x and b/x differ", false},
		"with a secret": {"+key = [redacted]", true},
	} {
		x := newPipeEnv(t)
		task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Diff", "assignee": "@elliot"})
		elliot, _ := x.agentRun(t, "elliot", task)
		elliot.Do("POST", "/api/v1/tasks/"+task.ID+"/claim", nil).Expect(t, http.StatusOK)
		elliot.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
		x.finishJob(t, x.job(t, "build", task), map[string]any{"status": "passed", "diff": c.diff})
		m := x.lastInThread(t, task)
		if strings.Contains(m.Body, "This is not all of the change") != c.want {
			t.Errorf("%s: %.600q", name, m.Body)
		}
		if strings.Contains(m.Body, "takes them for binary") != (name == "a binary file") {
			t.Errorf("%s, binary: %.600q", name, m.Body)
		}
	}
}

// A review step that a pause held shows the diff of the build under review when
// the pause ends.
func TestPipelineHeldReviewShowsTheRightDiff(t *testing.T) {
	x := newPipeEnv(t)
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Paused", "assignee": "@elliot"})
	path, ipath := "/api/v1/tasks/"+task.ID, "/api/v1/teams/"+x.team.Slug+"/instruction"
	elliot, _ := x.agentRun(t, "elliot", task)
	elliot.Do("POST", path+"/claim", nil).Expect(t, http.StatusOK)
	elliot.Do("PATCH", path, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	j := x.job(t, "build", task)
	clock := useClock(x.e)
	x.b.Do("PUT", ipath, map[string]any{"text": "wait", "pause_new_work_at": clock.Now()}).Expect(t, http.StatusOK)
	x.finishJob(t, j, map[string]any{"status": "passed", "diff": "diff one"})
	// Another build comes under review meanwhile.
	var id string
	if err := x.e.Pool.QueryRow(context.Background(), `INSERT INTO task_jobs (task_id, team_id, kind, agent_id, owner_id, status, diff, commit_sha, main_sha)
		SELECT task_id, team_id, kind, agent_id, owner_id, status, 'diff two', commit_sha, main_sha FROM task_jobs WHERE task_id = $1 RETURNING id::text`, task.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := x.e.Pool.Exec(context.Background(), `UPDATE tasks SET review_job_id = $2::uuid WHERE id = $1`, task.ID, id); err != nil {
		t.Fatal(err)
	}
	x.b.Do("DELETE", ipath, nil).Expect(t, http.StatusNoContent)
	if m := x.lastInThread(t, task); !strings.Contains(m.Body, id) || !strings.Contains(m.Body, "diff two") || strings.Contains(m.Body, "diff one") {
		t.Errorf("%q", m.Body)
	}
}

// The checks are for the task as it is when the whole request is there: a client
// can begin one and hold its body back.
func TestTaskChecksWaitForTheRequest(t *testing.T) {
	x := newPipeEnv(t)
	x.b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"pipeline": false}).Expect(t, http.StatusOK)
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Slow", "assignee": "@elliot"})
	path := "/api/v1/tasks/" + task.ID
	elliot, _ := x.agentRun(t, "elliot", task)
	elliot.Do("POST", path+"/claim", nil).Expect(t, http.StatusOK)
	slow := func(body string) (finish func() *http.Response) {
		pr, pw := io.Pipe()
		began := make(chan struct{})
		req := httptest.NewRequest("PATCH", path, &signalReader{r: pr, began: began})
		req.Header.Set("Authorization", elliot.Auth)
		req.Header.Set("Content-Type", "application/json")
		w, done := httptest.NewRecorder(), make(chan struct{})
		go func() { x.e.Server.Config.Handler.ServeHTTP(w, req); close(done) }()
		<-began
		return func() *http.Response {
			io.WriteString(pw, body)
			pw.Close()
			<-done
			return w.Result()
		}
	}
	approve, issue := slow(`{"status": "approved"}`), slow(`{"issue": "0777"}`)
	x.b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"pipeline": true}).Expect(t, http.StatusOK)
	elliot.Do("PATCH", path, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	x.finishJob(t, x.job(t, "build", task), map[string]any{"status": "passed", "diff": "d"})
	if r := approve(); r.StatusCode != http.StatusForbidden {
		t.Errorf("the coder approved its own work: %d", r.StatusCode)
	}
	if r := issue(); r.StatusCode != http.StatusConflict {
		t.Errorf("the coder changed the issue: %d", r.StatusCode)
	}
	if got := x.task(t, task.ID); got.Status != "in_review" || got.Issue != nil {
		t.Errorf("%+v", got)
	}
}

// signalReader says when it is read first.
type signalReader struct {
	r     io.Reader
	began chan struct{}
	once  sync.Once
}

func (s *signalReader) Read(p []byte) (int, error) {
	s.once.Do(func() { close(s.began) })
	return s.r.Read(p)
}

// The task can change between the checks and the update.
func TestUpdateOfAChangedTaskFails(t *testing.T) {
	x := newPipeEnv(t)
	task, _, _ := x.reviewed(t, "Race", builtCommit)
	ctx, st := context.Background(), "approved"
	for name, change := range map[string]func(*store.Task){
		"build":  func(k *store.Task) { k.ReviewBuild = "" },
		"status": func(k *store.Task) { k.Status = "claimed" },
		"team":   func(k *store.Task) { k.TeamID = "00000000-0000-0000-0000-000000000000" },
	} {
		seen := x.task(t, task.ID)
		change(&seen)
		if _, err := x.e.Store.UpdateTask(ctx, task.ID, store.TaskUpdate{Status: &st, Seen: &seen}); err != store.ErrTaskChanged {
			t.Errorf("another %s: %v", name, err)
		}
	}
	seen := x.task(t, task.ID)
	if seen.Status != "in_review" {
		t.Fatalf("%+v", seen)
	}
	if _, err := x.e.Store.UpdateTask(ctx, task.ID, store.TaskUpdate{Status: &st, Seen: &seen}); err != nil {
		t.Error(err)
	}
}

// A move is for the task as it was checked, too.
func TestMoveOfAChangedTaskFails(t *testing.T) {
	x := newPipeEnv(t)
	task, _, _ := x.reviewed(t, "Race", builtCommit)
	ctx := context.Background()
	to := x.e.Team(store.Member{ID: x.team.OwnerID}, x.e.Room(store.Member{ID: x.team.OwnerID}, "Other"))
	seen := x.task(t, task.ID)
	// At once, and when it changes while the move is under way.
	early := seen
	early.ReviewBuild = ""
	if _, err := x.e.Store.MoveTask(ctx, store.TaskMove{TaskID: task.ID, ToTeamID: to.ID, RoomID: task.RoomID, Seen: &early}, store.Limits{}); err != store.ErrMovedMeanwhile {
		t.Errorf("%v", err)
	}
	err := x.whileLocked(t, `UPDATE tasks SET status = 'claimed' WHERE id = $1`, []any{task.ID}, func() error {
		_, err := x.e.Store.MoveTask(ctx, store.TaskMove{TaskID: task.ID, ToTeamID: to.ID, RoomID: task.RoomID, Seen: &seen}, store.Limits{})
		return err
	})
	if err != store.ErrMovedMeanwhile {
		t.Errorf("under way: %v", err)
	}
	if got := x.task(t, task.ID); got.TeamID != x.team.ID {
		t.Error("it was moved")
	}
}

// whileLocked makes a change, runs do until it waits for that change, and then
// commits it.
func (x *pipeEnv) whileLocked(t *testing.T, sql string, args []any, do func() error) error {
	t.Helper()
	ctx := context.Background()
	tx, err := x.e.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- do() }()
	for range 500 {
		var n int
		if err := x.e.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			return <-done
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("nothing waited")
	return nil
}

// A build's result isn't lost when the task moves to another team just then.
func TestResultOfATaskThatMoves(t *testing.T) {
	x := newPipeEnv(t)
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Moves", "assignee": "@elliot"})
	elliot, _ := x.agentRun(t, "elliot", task)
	elliot.Do("POST", "/api/v1/tasks/"+task.ID+"/claim", nil).Expect(t, http.StatusOK)
	elliot.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	j := x.job(t, "build", task)
	to := x.e.Team(store.Member{ID: x.team.OwnerID}, x.e.Room(store.Member{ID: x.team.OwnerID}, "Other"))
	x.whileLocked(t, `UPDATE tasks SET team_id = $2 WHERE id = $1`, []any{task.ID, to.ID}, func() error {
		x.finishJob(t, j, map[string]any{"status": "passed", "diff": "d"})
		return nil
	})
	if got := x.task(t, task.ID); got.TeamID != to.ID || got.Status != "in_review" {
		t.Errorf("%+v", got)
	}
}
