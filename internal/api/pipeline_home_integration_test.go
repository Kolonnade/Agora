package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// homeEnv is a pipeline team (pipeEnv) whose owner runs two runners: mac
// (pipeEnv's) and studio, both started with --pipeline.
type homeEnv struct {
	*pipeEnv
	studio *tu.Client
	// runs are the agents' runs in progress, with the runner that has them.
	runs map[string]homeRun
}

type homeRun struct {
	id string
	on *tu.Client
}

// homeClaim is a runner claim, with the move a task's run or job carries.
type homeClaim struct {
	Run struct {
		ID     string  `json:"id"`
		Kind   string  `json:"kind"`
		Token  string  `json:"token"`
		TaskID *string `json:"task_id"`
		Agent  struct {
			Handle string `json:"handle"`
		} `json:"agent"`
		Pipeline *struct {
			Role string              `json:"role"`
			Move *store.WorktreeMove `json:"move"`
		} `json:"pipeline"`
		Job *struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
			Task struct {
				ID string `json:"id"`
			} `json:"task"`
			Move *store.WorktreeMove `json:"move"`
		} `json:"job"`
	} `json:"run"`
}

func newHomeEnv(t *testing.T) *homeEnv {
	t.Helper()
	x := newPipeEnv(t)
	_, secret := x.e.Key(x.e.Member("brennan"), api.KeyRequest{Label: "studio", Preset: "runner"})
	h := &homeEnv{pipeEnv: x, studio: x.e.Bearer(secret), runs: map[string]homeRun{}}
	h.beat(t, h.studio, "studio")
	return h
}

func (x *homeEnv) beat(t *testing.T, rc *tu.Client, name string) *tu.Resp {
	t.Helper()
	return rc.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": name, "runtimes": map[string]any{"claude": map[string]any{"version": "2"}},
		"kinds": []string{"git_status", "task_job", "task_review"}}).Expect(t, http.StatusOK)
}

func (x *homeEnv) claimOn(t *testing.T, rc *tu.Client) *homeClaim {
	t.Helper()
	r := rc.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0, "kinds": []string{"git_status", "task_job", "task_review"}})
	if r.Status == http.StatusNoContent {
		return nil
	}
	r.Expect(t, http.StatusOK)
	var c homeClaim
	r.JSON(t, &c)
	return &c
}

// runOn finishes handle's run in progress, then claims on rc, which must
// get handle's run in task.
func (x *homeEnv) runOn(t *testing.T, rc *tu.Client, handle string, task store.Task) (*tu.Client, *homeClaim) {
	t.Helper()
	x.finishRun(t, handle)
	c := x.claimOn(t, rc)
	if c == nil || c.Run.Kind != "agent" || c.Run.Agent.Handle != handle || c.Run.TaskID == nil || *c.Run.TaskID != task.ID {
		t.Fatalf("want a run for @%s on %s, got %+v", handle, task.ID[:8], c)
	}
	x.runs[handle] = homeRun{id: c.Run.ID, on: rc}
	return x.e.Bearer(c.Run.Token), c
}

func (x *homeEnv) finishRun(t *testing.T, handle string) {
	t.Helper()
	if r, ok := x.runs[handle]; ok {
		r.on.Do("POST", "/api/v1/runner/runs/"+r.id+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
		delete(x.runs, handle)
	}
}

func (x *homeEnv) jobOn(t *testing.T, rc *tu.Client, kind string, task store.Task) *homeClaim {
	t.Helper()
	c := x.claimOn(t, rc)
	if c == nil || c.Run.Kind != "task_job" || c.Run.Job == nil || c.Run.Job.Kind != kind || c.Run.Job.Task.ID != task.ID {
		t.Fatalf("want a %s job for %s, got %+v", kind, task.ID[:8], c)
	}
	return c
}

func (x *homeEnv) none(t *testing.T, rc *tu.Client, what string) {
	t.Helper()
	if c := x.claimOn(t, rc); c != nil {
		t.Fatalf("%s: unexpected claim %+v", what, c.Run)
	}
}

// mention posts body in the task's thread as brennan.
func (x *homeEnv) mention(t *testing.T, task store.Task, body string) {
	t.Helper()
	x.b.Do("POST", "/api/v1/rooms/"+x.room.Slug+"/messages", map[string]any{"body": body, "thread_id": task.MessageID}).Expect(t, http.StatusCreated)
}

func homeName(t store.Task) string {
	if t.PipelineRunner == nil {
		return ""
	}
	return t.PipelineRunner.Name
}

// With two runners of one owner (0055), the runner that claims a task's
// first coder run becomes its home runner; its build, merge and later
// coder runs go only there, while another task, and other agents' runs in
// the thread, can go to the other runner.
func TestPipelineHomeRunner(t *testing.T) {
	x := newHomeEnv(t)
	a := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Fix the login bug", "assignee": "@elliot"})
	b := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Tidy the CSS", "assignee": "@quinn"})
	if got := x.task(t, a.ID); got.PipelineRunner != nil {
		t.Fatalf("pinned before any run: %+v", got.PipelineRunner)
	}

	// elliot's first run for A is claimed on studio: A lives there.
	elliot, c := x.runOn(t, x.studio, "elliot", a)
	if c.Run.Pipeline == nil || c.Run.Pipeline.Role != "coder" || c.Run.Pipeline.Move != nil {
		t.Fatalf("pipeline %+v", c.Run.Pipeline)
	}
	got := x.task(t, a.ID)
	if homeName(got) != "studio" || !got.PipelineRunner.Online || got.PipelineRunner.Moving {
		t.Fatalf("home %+v", got.PipelineRunner)
	}
	// quinn's run for B goes to mac: B lives there.
	x.runOn(t, x.runner, "quinn", b)
	if got := x.task(t, b.ID); homeName(got) != "mac" {
		t.Fatalf("B's home %+v", got.PipelineRunner)
	}

	// The build goes only to studio.
	path := "/api/v1/tasks/" + a.ID
	elliot.Do("POST", path+"/claim", nil).Expect(t, http.StatusOK)
	elliot.Do("PATCH", path, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	if m := x.lastInThread(t, a); !strings.Contains(m.Body, "**Build queued**") || strings.Contains(m.Body, "No runner can take it") {
		t.Fatalf("thread: %q", m.Body)
	}
	x.none(t, x.runner, "mac and A's build")
	j := x.jobOn(t, x.studio, "build", a)
	if j.Run.Job.Move != nil {
		t.Fatalf("move %+v", j.Run.Job.Move)
	}
	x.studio.Do("POST", "/api/v1/runner/jobs/"+j.Run.Job.ID+"/finish", map[string]any{"status": "failed", "output": "FAIL"}).Expect(t, http.StatusOK)
	var jobs struct {
		Jobs []store.TaskJob `json:"jobs"`
	}
	x.b.Do("GET", path+"/jobs", nil).Expect(t, http.StatusOK).JSON(t, &jobs)
	if len(jobs.Jobs) != 1 || jobs.Jobs[0].Runner != "studio" {
		t.Fatalf("jobs %+v", jobs.Jobs)
	}

	// Back to the coder: elliot's next run for A goes only to studio.
	x.finishRun(t, "elliot")
	x.none(t, x.runner, "mac and elliot's run for A")
	elliot, _ = x.runOn(t, x.studio, "elliot", a)

	// A passed build goes to vera: a reviewer's run goes to any runner.
	elliot.Do("PATCH", path, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	j = x.jobOn(t, x.studio, "build", a)
	x.studio.Do("POST", "/api/v1/runner/jobs/"+j.Run.Job.ID+"/finish", map[string]any{"status": "passed", "diff": "d", "commit": builtCommit, "main": builtCommit}).Expect(t, http.StatusOK)
	vera, _ := x.runOn(t, x.runner, "vera", a)
	vera.Do("PATCH", path, map[string]any{"status": "approved", "build": x.task(t, a.ID).ReviewBuild}).Expect(t, http.StatusOK)
	// The merge goes only to studio.
	x.none(t, x.runner, "mac and A's merge")
	m := x.jobOn(t, x.studio, "merge", a)
	x.studio.Do("POST", "/api/v1/runner/jobs/"+m.Run.Job.ID+"/finish", map[string]any{"status": "passed", "commit": "0123456789abcdef"}).Expect(t, http.StatusOK)
	if got := x.task(t, a.ID); got.Status != "done" {
		t.Fatalf("after the merge %+v", got)
	}

	// The Runners API lists each runner's tasks: B on mac (A is done).
	var rt struct {
		Runners []store.Runner `json:"runners"`
	}
	x.b.Do("GET", "/api/v1/agents/runtimes", nil).Expect(t, http.StatusOK).JSON(t, &rt)
	for _, u := range rt.Runners {
		want := 0
		if u.Name == "mac" {
			want = 1
		}
		if len(u.Tasks) != want || (want == 1 && u.Tasks[0].ID != b.ID) {
			t.Fatalf("runner %s tasks %+v", u.Name, u.Tasks)
		}
	}
	// A done task's runs are not pinned: a mention of elliot in A's
	// thread can go to mac.
	x.finishRun(t, "elliot")
	x.mention(t, a, "@elliot thanks")
	if c := x.claimOn(t, x.runner); c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("elliot's run after A is done: %+v", c)
	}
}

// With the home runner offline (0055), the work waits for it: the queued
// notice and the status note say so, mac does not take it and its
// heartbeat says why, a coder's run waits with a notice too, and the job
// check names the home runner. With one runner, the notices are 0050's.
func TestPipelineHomeRunnerOffline(t *testing.T) {
	x := newHomeEnv(t)
	ctx := context.Background()
	a := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Fix the login bug", "assignee": "@elliot"})
	elliot, _ := x.runOn(t, x.studio, "elliot", a)
	path := "/api/v1/tasks/" + a.ID
	elliot.Do("POST", path+"/claim", nil).Expect(t, http.StatusOK)

	if _, err := x.e.Pool.Exec(ctx, `UPDATE runners SET seen_at = now() - interval '10 minutes' WHERE name = 'studio'`); err != nil {
		t.Fatal(err)
	}
	elliot.Do("PATCH", path, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	msg := x.lastInThread(t, a)
	if !strings.Contains(msg.Body, "**No runner can take it:** waiting for studio, which holds the task's worktree. studio is offline") ||
		!strings.Contains(msg.Body, "kolo task move-worktree "+a.ID[:8]) {
		t.Fatalf("thread: %q", msg.Body)
	}
	got := x.task(t, a.ID)
	if got.StatusNote != "Pipeline: Build waiting for studio, which holds the task's worktree (offline)." || got.PipelineRunner.Online {
		t.Fatalf("task: %q %+v", got.StatusNote, got.PipelineRunner)
	}
	x.none(t, x.runner, "mac and A's build")
	var hb struct {
		Pinned []store.PinnedWork `json:"pinned_elsewhere"`
	}
	x.beat(t, x.runner, "mac").JSON(t, &hb)
	if len(hb.Pinned) != 1 || hb.Pinned[0].TaskID != a.ID || hb.Pinned[0].Kind != "build" || hb.Pinned[0].Runner != "studio" || hb.Pinned[0].Online {
		t.Fatalf("pinned elsewhere %+v", hb.Pinned)
	}

	// The job check, after the usual wait, names the home runner.
	if _, err := x.e.Pool.Exec(ctx, `UPDATE task_jobs SET created_at = now() - interval '11 minutes'`); err != nil {
		t.Fatal(err)
	}
	teams, err := x.e.Store.JobTeams(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(teams) != 1 || len(teams[0].Jobs) != 1 || teams[0].Jobs[0].Home == nil ||
		!strings.Contains(system1.JobWhy(teams[0].Jobs[0]), "waiting for studio, which holds the task's worktree (offline") {
		t.Fatalf("job teams %+v", teams)
	}

	// Changes requested: elliot's run waits for studio, saying so.
	x.finishRun(t, "elliot")
	x.b.Do("PATCH", path, map[string]any{"status": "changes_requested", "note": "Add a test."}).Expect(t, http.StatusOK)
	msg = x.lastInThread(t, a)
	if !strings.Contains(msg.Body, "**Waiting for studio**, which holds the task's worktree: it is offline, so @elliot's run starts when it is back") {
		t.Fatalf("thread: %q", msg.Body)
	}
	if got := x.task(t, a.ID); !strings.Contains(got.StatusNote, "Coder run waiting for studio, which holds the task's worktree (offline).") {
		t.Fatalf("note %q", got.StatusNote)
	}
	x.none(t, x.runner, "mac and elliot's run for A")
	x.beat(t, x.runner, "mac").JSON(t, &hb)
	runs := 0
	for _, w := range hb.Pinned {
		if w.Kind == "run" && w.Agent == "elliot" && w.TaskID == a.ID && w.Runner == "studio" {
			runs++
		}
	}
	if runs != 1 {
		t.Fatalf("pinned elsewhere %+v", hb.Pinned)
	}
	// studio comes back and takes it.
	x.beat(t, x.studio, "studio")
	x.runOn(t, x.studio, "elliot", a)
}

// With one runner, a task is pinned to it and nothing else changes: the
// notices for a runner that can't take a job are 0050's.
func TestPipelineHomeOneRunner(t *testing.T) {
	x := newPipeEnv(t)
	ctx := context.Background()
	a := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Fix the login bug", "assignee": "@elliot"})
	elliot, _ := x.agentRun(t, "elliot", a)
	if got := x.task(t, a.ID); homeName(got) != "mac" {
		t.Fatalf("home %+v", got.PipelineRunner)
	}
	path := "/api/v1/tasks/" + a.ID
	elliot.Do("POST", path+"/claim", nil).Expect(t, http.StatusOK)
	if _, err := x.e.Pool.Exec(ctx, `UPDATE runners SET seen_at = now() - interval '10 minutes'`); err != nil {
		t.Fatal(err)
	}
	elliot.Do("PATCH", path, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	if m := x.lastInThread(t, a); !strings.Contains(m.Body, "**No runner can take it:** no runner of @brennan is online") || strings.Contains(m.Body, "holds the task's worktree") {
		t.Fatalf("thread: %q", m.Body)
	}
	if got := x.task(t, a.ID); got.StatusNote != "Pipeline: Build waiting: no runner of @brennan is online." {
		t.Fatalf("note %q", got.StatusNote)
	}
	x.runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "kinds": []string{"task_job", "task_review"}}).Expect(t, http.StatusOK)
	x.job(t, "build", a)
}

// Moving a task (0055): to another runner, which fetches the branch (the
// move rides on the job it claims, and its report ends the move with a
// notice); back, starting again from main (the step goes back to the
// coder, whose run carries the move); a failed fetch; and the refusals.
func TestPipelineMoveWorktree(t *testing.T) {
	x := newHomeEnv(t)
	a := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Fix the login bug", "assignee": "@elliot"})
	elliot, _ := x.runOn(t, x.studio, "elliot", a)
	path := "/api/v1/tasks/" + a.ID
	elliot.Do("POST", path+"/claim", nil).Expect(t, http.StatusOK)
	move := path + "/move-worktree"

	// Refusals.
	if r := x.b.Do("POST", move, map[string]any{"runner": "mac"}); r.Status != http.StatusConflict || r.ErrCode() != "coder_running" {
		t.Fatalf("while the coder runs: %d %s", r.Status, r.ErrCode())
	}
	elliot.Do("PATCH", path, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	x.finishRun(t, "elliot")
	if r := x.b.Do("POST", move, map[string]any{"runner": "nope"}); r.Status != http.StatusNotFound || r.ErrCode() != "no_runner" {
		t.Fatalf("unknown runner: %d %s", r.Status, r.ErrCode())
	}
	if r := x.b.Do("POST", move, map[string]any{"runner": "studio"}); r.Status != http.StatusConflict || r.ErrCode() != "same_runner" {
		t.Fatalf("same runner: %d %s", r.Status, r.ErrCode())
	}
	x.b.Do("POST", move, map[string]any{"runner": "mac", "remote": "origin", "from_main": true}).Expect(t, http.StatusBadRequest)
	x.b.Do("POST", move, map[string]any{"runner": "mac", "remote": "-x"}).Expect(t, http.StatusBadRequest)
	// Move to mac with the branch (pushed to origin): the queued build
	// goes to mac now, carrying the move.
	var out taskOut
	x.b.Do("POST", move, map[string]any{"runner": "MAC"}).Expect(t, http.StatusOK).JSON(t, &out)
	if homeName(out.Task) != "mac" || !out.Task.PipelineRunner.Moving {
		t.Fatalf("after the move %+v", out.Task.PipelineRunner)
	}
	if m := x.lastInThread(t, a); !strings.Contains(m.Body, "**Worktree moved** from studio to **mac** by @brennan") ||
		!strings.Contains(m.Body, "fetches branch `agora/"+a.ID[:8]+"` from the `origin` remote") {
		t.Fatalf("thread: %q", m.Body)
	}
	x.none(t, x.studio, "studio after the move")
	j := x.jobOn(t, x.runner, "build", a)
	if j.Run.Job.Move == nil || j.Run.Job.Move.From != "studio" || j.Run.Job.Move.Main || j.Run.Job.Move.By != "brennan" {
		t.Fatalf("job move %+v", j.Run.Job.Move)
	}
	// Only the home runner's report ends the move.
	x.studio.Do("POST", "/api/v1/runner/tasks/"+a.ID+"/worktree", map[string]any{"base": "branch", "commit": "abcdef1234"}).Expect(t, http.StatusOK)
	if got := x.task(t, a.ID); !got.PipelineRunner.Moving {
		t.Fatalf("studio's report ended the move: %+v", got.PipelineRunner)
	}
	x.runner.Do("POST", "/api/v1/runner/tasks/"+a.ID+"/worktree", map[string]any{"base": "branch", "remote": "origin", "commit": "abcdef1234"}).Expect(t, http.StatusOK)
	if got := x.task(t, a.ID); got.PipelineRunner.Moving || homeName(got) != "mac" {
		t.Fatalf("after the report %+v", got.PipelineRunner)
	}
	if m := x.lastInThread(t, a); !strings.Contains(m.Body, "**Worktree on mac:** branch `agora/"+a.ID[:8]+"` was fetched from `origin` (at `abcdef12`)") {
		t.Fatalf("thread: %q", m.Body)
	}
	x.runner.Do("POST", "/api/v1/runner/jobs/"+j.Run.Job.ID+"/finish", map[string]any{"status": "passed", "diff": "d", "commit": builtCommit, "main": builtCommit}).Expect(t, http.StatusOK)
	x.runOn(t, x.studio, "vera", a) // a reviewer's run: any runner
	x.finishRun(t, "vera")

	// Back to studio, starting again from main: the task in review goes
	// back to the coder, whose run on studio carries the move.
	x.b.Do("POST", move, map[string]any{"runner": "studio", "from_main": true}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Task.Status != "changes_requested" || homeName(out.Task) != "studio" {
		t.Fatalf("after moving from main %+v", out.Task)
	}
	if m := x.lastInThread(t, a); !strings.Contains(m.Body, "**Back to the coder**") || !strings.Contains(m.Body, "starts again from main: redo the work there") {
		t.Fatalf("thread: %q", m.Body)
	}
	x.none(t, x.runner, "mac after the move back")
	el, c := x.runOn(t, x.studio, "elliot", a)
	if c.Run.Pipeline == nil || c.Run.Pipeline.Move == nil || !c.Run.Pipeline.Move.Main || c.Run.Pipeline.Move.From != "mac" {
		t.Fatalf("run move %+v", c.Run.Pipeline)
	}
	x.studio.Do("POST", "/api/v1/runner/tasks/"+a.ID+"/worktree", map[string]any{"base": "main"}).Expect(t, http.StatusOK)
	if m := x.lastInThread(t, a); !strings.Contains(m.Body, "**Started again from main on studio**, as asked when the task was moved") {
		t.Fatalf("thread: %q", m.Body)
	}

	// A move whose branch can't be fetched starts again from main, and
	// says why. (The run ends waiting, so its end wakes nobody: 0060.)
	el.Do("PATCH", "/api/v1/tasks/"+a.ID, map[string]any{"next": "waiting: on the move"}).Expect(t, http.StatusOK)
	x.finishRun(t, "elliot")
	x.b.Do("POST", move, map[string]any{"runner": "mac", "remote": "studio-box"}).Expect(t, http.StatusOK)
	x.mention(t, a, "@elliot please go on")
	el, c = x.runOn(t, x.runner, "elliot", a)
	if c.Run.Pipeline.Move == nil || c.Run.Pipeline.Move.Remote != "studio-box" {
		t.Fatalf("run move %+v", c.Run.Pipeline.Move)
	}
	x.runner.Do("POST", "/api/v1/runner/tasks/"+a.ID+"/worktree", map[string]any{"base": "main", "remote": "studio-box",
		"error": "git fetch: exit status 128: fatal: couldn't find remote ref"}).Expect(t, http.StatusOK)
	if m := x.lastInThread(t, a); !strings.Contains(m.Body, "**Started again from main on mac:** branch `agora/"+a.ID[:8]+"` could not be fetched from `studio-box` (git fetch") ||
		!strings.Contains(m.Body, "The earlier commits stay in the worktree on studio") {
		t.Fatalf("thread: %q", m.Body)
	}
	if got := x.task(t, a.ID); got.PipelineRunner.Moving {
		t.Fatalf("still moving %+v", got.PipelineRunner)
	}

	// Only a person, the coder's owner, moves it.
	el.Do("PATCH", "/api/v1/tasks/"+a.ID, map[string]any{"next": "waiting: on a reply"}).Expect(t, http.StatusOK)
	x.finishRun(t, "elliot")
	x.mention(t, a, "@elliot one more thing")
	elliot, _ = x.runOn(t, x.runner, "elliot", a)
	if r := elliot.Do("POST", move, map[string]any{"runner": "studio"}); r.Status != http.StatusForbidden || r.ErrCode() != "people_only" {
		t.Fatalf("an agent moved it: %d %s", r.Status, r.ErrCode())
	}
	x.finishRun(t, "elliot")
	other := x.e.Member("olga")
	x.b.Do("POST", "/api/v1/rooms/"+x.room.Slug+"/members", map[string]string{"member": "olga"}).Expect(t, http.StatusOK)
	x.b.Do("POST", "/api/v1/teams/"+x.team.Slug+"/members", map[string]string{"member": "olga"}).Expect(t, http.StatusOK)
	if r := x.e.As(other).Do("POST", move, map[string]any{"runner": "studio"}); r.Status != http.StatusForbidden && r.Status != http.StatusNotFound {
		t.Fatalf("another person moved it: %d", r.Status)
	}
}
