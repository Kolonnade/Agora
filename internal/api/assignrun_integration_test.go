package api_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// assignClaim is a claimed run with what the assignment tests check.
type assignClaim struct {
	taskClaim
	Run struct {
		Reason string `json:"reason"`
		Agent  struct {
			Handle string `json:"handle"`
		} `json:"agent"`
		Room struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"room"`
	} `json:"run"`
}

// assignEnv is newTaskRunEnv's room (#core: brennan, elliot, paige, a pin,
// chatter, a runner) with its team, and the guard given (nil for none).
type assignEnv struct {
	*taskRunEnv
	team store.Team
}

func newAssignEnv(t *testing.T, guard func(context.Context, store.Post) store.Post) *assignEnv {
	t.Helper()
	e := tu.NewEnv(t, tu.Options{Guard: guard})
	brennan := e.Member("brennan")
	core := e.Room(brennan, "Core")
	b := e.As(brennan)
	for _, h := range []string{"elliot", "paige"} {
		createAgent(t, b, map[string]any{"handle": h, "runtime": "claude"})
		b.Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	team := e.Team(brennan, core)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}}).
		Expect(t, http.StatusOK)
	b.Post(core.Slug, "unrelated chatter about the billing launch")
	picked := 0
	return &assignEnv{taskRunEnv: &taskRunEnv{e: e, b: b, room: core, runner: runner, picked: &picked}, team: team}
}

// claimRun claims the next run, or nil when none is queued.
func (x *assignEnv) claimRun(t *testing.T) *assignClaim {
	t.Helper()
	r := x.runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0})
	if r.Status == http.StatusNoContent {
		return nil
	}
	r.Expect(t, http.StatusOK)
	var c assignClaim
	r.JSON(t, &c)
	r.JSON(t, &c.taskClaim)
	return &c
}

// noRun fails when a run is queued.
func (x *assignEnv) noRun(t *testing.T, what string) {
	t.Helper()
	if c := x.claimRun(t); c != nil {
		t.Fatalf("%s queued a run for @%s (%s)", what, c.Run.Agent.Handle, c.Run.Reason)
	}
}

// runRow is what agent_runs holds for a run.
func (x *assignEnv) runRow(t *testing.T, id string) (thread, task, reason, status string) {
	t.Helper()
	if err := x.e.Pool.QueryRow(context.Background(), `SELECT COALESCE(thread_id::text, ''), COALESCE(task_id::text, ''), reason, status
		FROM agent_runs WHERE id = $1`, id).Scan(&thread, &task, &reason, &status); err != nil {
		t.Fatal(err)
	}
	return
}

// assignmentRun checks that c is handle's assignment run for task, in the
// task's thread, with only the task as context.
func (x *assignEnv) assignmentRun(t *testing.T, c *assignClaim, handle string, task store.Task) {
	t.Helper()
	if c == nil {
		t.Fatalf("no run for @%s", handle)
	}
	if c.Run.Agent.Handle != handle || c.Run.Reason != "assignment" {
		t.Fatalf("run for @%s (%s), want @%s's assignment", c.Run.Agent.Handle, c.Run.Reason, handle)
	}
	cl := c.taskClaim.Run
	if cl.TaskID == nil || *cl.TaskID != task.ID || cl.Task == nil || cl.Task.ID != task.ID ||
		cl.ThreadID == nil || *cl.ThreadID != task.MessageID || cl.Selection.Method != "task" {
		t.Fatalf("task %v thread %v selection %+v", cl.TaskID, cl.ThreadID, cl.Selection)
	}
	thread, taskID, reason, _ := x.runRow(t, cl.ID)
	if thread != task.MessageID || taskID != task.ID || reason != "assignment" {
		t.Fatalf("agent_runs: thread %q task %q reason %q", thread, taskID, reason)
	}
	noChatter(t, &c.taskClaim)
}

// Assigning a task to a hosted agent, at creation or by changing the
// assignee, queues one run for it with the task, in the task's thread; a
// re-save or other change queues none, and a key gets its inbox item only
// (0045).
func TestAssignmentQueuesTaskRun(t *testing.T) {
	x := newAssignEnv(t, nil)
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Write the launch notes", "assignee": "@paige"})
	c := x.claimRun(t)
	x.assignmentRun(t, c, "paige", task)
	if tr := c.taskClaim.Run.Trigger; tr == nil || tr.ID != task.MessageID {
		t.Fatalf("trigger %+v", tr)
	}
	x.finish(t, &c.taskClaim)
	x.noRun(t, "the announcement")

	// Saving without changing the assignee, or the same one again.
	path := "/api/v1/tasks/" + task.ID
	x.b.Do("PATCH", path, map[string]any{"assignee": "paige"}).Expect(t, http.StatusOK)
	x.b.Do("PATCH", path, map[string]any{"assignee": "@paige", "title": "Write the launch notes (v2)", "status_note": "Not started."}).Expect(t, http.StatusOK)
	x.b.Do("PATCH", path, map[string]any{"status": "blocked"}).Expect(t, http.StatusOK)
	x.noRun(t, "a re-save")

	// Reassigning to elliot wakes elliot, on a notice in the thread.
	var out struct {
		Task store.Task `json:"task"`
	}
	x.b.Do("PATCH", path, map[string]any{"assignee": "@elliot"}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Task.Assignee == nil || *out.Task.Assignee != "elliot" {
		t.Fatalf("assignee %v", out.Task.Assignee)
	}
	c = x.claimRun(t)
	x.assignmentRun(t, c, "elliot", task)
	tr := c.taskClaim.Run.Trigger
	if tr == nil || tr.Body != store.AssignedPrefix+"@elliot." || tr.ThreadID == nil || *tr.ThreadID != task.MessageID || tr.Author.Handle != "brennan" {
		t.Fatalf("trigger %+v", tr)
	}
	x.finish(t, &c.taskClaim)
	x.b.Do("PATCH", path, map[string]any{"assignee": "elliot"}).Expect(t, http.StatusOK)
	x.noRun(t, "reassigning to the same agent")
	var n int
	if err := x.e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM agent_runs WHERE task_id = $1`, task.ID).Scan(&n); err != nil || n != 2 {
		t.Fatalf("%d runs for the task (%v)", n, err)
	}

	// A local key gets the inbox item only; clearing wakes nobody.
	_, ks := x.e.Key(x.e.Member("brennan"), api.KeyRequest{Label: "laptop", Preset: "agent"})
	x.b.Do("PATCH", path, map[string]any{"assignee": "@brennan/laptop"}).Expect(t, http.StatusOK)
	x.noRun(t, "assigning a key")
	var inbox struct {
		Items []struct {
			Reason string  `json:"reason"`
			TaskID *string `json:"task_id"`
		} `json:"items"`
	}
	x.e.Bearer(ks).Do("GET", "/api/v1/inbox", nil).Expect(t, http.StatusOK).JSON(t, &inbox)
	if !slices.ContainsFunc(inbox.Items, func(i struct {
		Reason string  `json:"reason"`
		TaskID *string `json:"task_id"`
	}) bool {
		return i.Reason == "assignment" && i.TaskID != nil && *i.TaskID == task.ID
	}) {
		t.Fatalf("key inbox %+v", inbox.Items)
	}
	x.b.Do("PATCH", path, map[string]any{"assignee": ""}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Task.Assignee != nil {
		t.Fatalf("assignee not cleared: %v", *out.Task.Assignee)
	}
	x.noRun(t, "clearing the assignee")
	if r := x.b.Do("PATCH", path, map[string]any{"assignee": "@nobody"}); r.Status != http.StatusBadRequest {
		t.Fatalf("unknown assignee: %d %s", r.Status, r.Body)
	}
}

// An assignment goes through the limits a mention does: System 1's guard
// (and Continue), the room's budget for agents waking agents, the agent's
// daily runs, and a disabled agent can't be assigned (0045).
func TestAssignmentLimits(t *testing.T) {
	hold := false
	x := newAssignEnv(t, func(_ context.Context, p store.Post) store.Post {
		if hold && p.Assign != "" {
			p.Hold, p.HoldReason = map[string]bool{p.Assign: true}, "going in circles"
		}
		return p
	})

	// The guard holds the assignee: no run, the announcement waits for a
	// person, and Continue starts the assignment run.
	hold = true
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Fix the upload retry", "assignee": "paige"})
	x.noRun(t, "a held assignment")
	var m struct {
		Message store.Message `json:"message"`
	}
	x.b.Do("GET", "/api/v1/messages/"+task.MessageID, nil).Expect(t, http.StatusOK).JSON(t, &m)
	if !m.Message.NeedsHuman || !slices.Contains(m.Message.Held, "paige") {
		t.Fatalf("announcement %+v", m.Message)
	}
	x.b.Do("POST", "/api/v1/messages/"+task.MessageID+"/continue", nil).Expect(t, http.StatusOK)
	c := x.claimRun(t)
	x.assignmentRun(t, c, "paige", task)
	x.finish(t, &c.taskClaim)
	// So is a reassignment's notice.
	x.b.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"assignee": "elliot"}).Expect(t, http.StatusOK)
	x.noRun(t, "a held reassignment")
	hold = false

	// An agent (elliot, through a run token) assigning work is a key
	// delivery: the room's budget applies.
	x.b.Post(x.room.Slug, "@elliot please plan the launch")
	c = x.claimRun(t)
	if c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("elliot's run %+v", c)
	}
	elliot := x.e.Bearer(c.taskClaim.Run.Token)
	x.b.Do("PATCH", "/api/v1/rooms/"+x.room.Slug, map[string]any{"agent_budget": 0}).Expect(t, http.StatusOK)
	held := newTask(t, elliot, map[string]any{"room": x.room.Slug, "title": "Book the band", "assignee": "paige"})
	x.noRun(t, "an assignment over the room's budget")
	x.b.Do("GET", "/api/v1/messages/"+held.MessageID, nil).Expect(t, http.StatusOK).JSON(t, &m)
	if !m.Message.NeedsHuman || !slices.Contains(m.Message.Held, "paige") || !strings.Contains(m.Message.HeldReason, "budget") {
		t.Fatalf("announcement %+v", m.Message)
	}
	x.b.Do("PATCH", "/api/v1/rooms/"+x.room.Slug, map[string]any{"agent_budget": nil}).Expect(t, http.StatusOK)
	other := newTask(t, elliot, map[string]any{"room": x.room.Slug, "title": "Pick a date", "assignee": "paige"})
	x.finish(t, &c.taskClaim)
	c = x.claimRun(t)
	x.assignmentRun(t, c, "paige", other)
	x.finish(t, &c.taskClaim)

	// The agent's daily runs: past them the run fails at once.
	x.b.Do("PATCH", "/api/v1/agents/paige", map[string]any{"max_runs_per_day": 1}).Expect(t, http.StatusOK)
	over := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Order the shirts", "assignee": "paige"})
	x.noRun(t, "an assignment past the daily runs")
	var status, errText string
	if err := x.e.Pool.QueryRow(context.Background(), `SELECT status, error FROM agent_runs WHERE task_id = $1`, over.ID).Scan(&status, &errText); err != nil ||
		status != "failed" || !strings.Contains(errText, "runs a day") {
		t.Fatalf("run %q %q (%v)", status, errText, err)
	}

	// A disabled agent can't be assigned, as before.
	x.b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"status": "disabled"}).Expect(t, http.StatusOK)
	if r := x.b.Do("PATCH", "/api/v1/tasks/"+over.ID, map[string]any{"assignee": "elliot"}); r.Status != http.StatusBadRequest {
		t.Fatalf("disabled agent: %d %s", r.Status, r.Body)
	}
	x.noRun(t, "a disabled agent")
}

// A top-level hand-off in the team's room that names a task announced in
// a work room of the team moves the run into the task's thread there, when
// the author can post in it and the agent is in it (0045).
func TestHandoffIntoWorkRoom(t *testing.T) {
	x := newAssignEnv(t, nil)
	work := x.e.Room(x.e.Member("brennan"), "Batch")
	x.b.Do("PATCH", "/api/v1/rooms/"+work.Slug, map[string]any{"team": x.team.Slug}).Expect(t, http.StatusOK)
	x.b.Do("POST", "/api/v1/rooms/"+work.Slug+"/members", map[string]string{"member": "paige"}).Expect(t, http.StatusOK)
	task := newTask(t, x.b, map[string]any{"room": work.Slug, "title": "Fix the upload retry"})
	x.b.Post(work.Slug, "the retry fires twice", map[string]any{"thread_id": task.MessageID})
	short := task.ID[:8]

	top := x.b.Post(x.room.Slug, "@paige please take task "+short)
	c := x.claimRun(t)
	if c == nil || c.Run.Agent.Handle != "paige" || c.Run.Room.ID != work.ID {
		t.Fatalf("paige's run %+v", c)
	}
	cl := c.taskClaim.Run
	if cl.TaskID == nil || *cl.TaskID != task.ID || cl.ThreadID == nil || *cl.ThreadID != task.MessageID || cl.Selection.Method != "task" {
		t.Fatalf("task %v thread %v selection %+v", cl.TaskID, cl.ThreadID, cl.Selection)
	}
	tr := cl.Trigger
	if tr == nil || tr.ID == top.ID || tr.RoomID != work.ID || !strings.HasPrefix(tr.Body, store.HandoffPrefix) ||
		!strings.Contains(tr.Body, "_Posted in #"+x.room.Slug+"._") || tr.Author.Handle != "brennan" {
		t.Fatalf("trigger %+v", tr)
	}
	if got := bodies(cl.Context); !slices.Contains(got, "the retry fires twice") {
		t.Fatalf("context %q", got)
	}
	noChatter(t, &c.taskClaim)
	x.finish(t, &c.taskClaim)

	// elliot is not in the work room: its run stays where it was mentioned.
	x.b.Post(x.room.Slug, "@elliot please take task "+short)
	c = x.claimRun(t)
	if c == nil || c.Run.Agent.Handle != "elliot" || c.Run.Room.ID != x.room.ID || c.taskClaim.Run.TaskID != nil || c.taskClaim.Run.ThreadID != nil {
		t.Fatalf("elliot's run %+v", c)
	}
	// Nor can elliot (through its run) post in the work room, so its
	// hand-off to paige is not moved.
	elliot := x.e.Bearer(c.taskClaim.Run.Token)
	elliot.Post(x.room.Slug, "@paige please take task "+short)
	x.finish(t, &c.taskClaim)
	c = x.claimRun(t)
	if c == nil || c.Run.Agent.Handle != "paige" || c.Run.Room.ID != x.room.ID || c.taskClaim.Run.TaskID != nil {
		t.Fatalf("paige's run from elliot %+v", c)
	}
	x.finish(t, &c.taskClaim)
}

// A run started from a task's announcement records the task's thread, so
// the room's running indicator shows there (0045).
func TestAnnouncementRunThread(t *testing.T) {
	x := newAssignEnv(t, nil)
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Book the band", "body": "@elliot can you do this?"})
	c := x.claimRun(t)
	if c == nil || c.Run.Agent.Handle != "elliot" || c.Run.Reason != "mention" {
		t.Fatalf("run %+v", c)
	}
	thread, taskID, _, _ := x.runRow(t, c.taskClaim.Run.ID)
	if thread != task.MessageID || taskID != task.ID {
		t.Fatalf("agent_runs: thread %q task %q", thread, taskID)
	}
	var runs struct {
		Runs []struct {
			ThreadID *string `json:"thread_id"`
		} `json:"runs"`
	}
	x.b.Do("GET", "/api/v1/agents/elliot/runs", nil).Expect(t, http.StatusOK).JSON(t, &runs)
	if len(runs.Runs) == 0 || runs.Runs[0].ThreadID == nil || *runs.Runs[0].ThreadID != task.MessageID {
		t.Fatalf("runs %+v", runs.Runs)
	}
	x.finish(t, &c.taskClaim)
	// The same task announced in another thread: the run is in that thread.
	parent := x.b.Post(x.room.Slug, "planning the gig")
	sub := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Hire the sound", "assignee": "paige", "thread_id": parent.ID})
	c = x.claimRun(t)
	if c == nil {
		t.Fatal("no run")
	}
	if thread, taskID, _, _ := x.runRow(t, c.taskClaim.Run.ID); thread != parent.ID || taskID != sub.ID {
		t.Fatalf("agent_runs: thread %q task %q", thread, taskID)
	}
	x.finish(t, &c.taskClaim)
}

// A task run's thread leaves out the status-note notice that repeats the
// current note (it is in "Your task"); earlier notes stay (0045).
func TestTaskRunOmitsCurrentNoteNotice(t *testing.T) {
	x := newAssignEnv(t, nil)
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Write the launch notes"})
	path := "/api/v1/tasks/" + task.ID
	x.b.Do("PATCH", path, map[string]any{"status_note": "Outline done."}).Expect(t, http.StatusOK)
	x.b.Do("PATCH", path, map[string]any{"status": "blocked", "status_note": "Waiting on legal."}).Expect(t, http.StatusOK)
	x.b.Post(x.room.Slug, "@elliot can you chase legal?", map[string]any{"thread_id": task.MessageID})
	c := x.claimRun(t)
	if c == nil || c.taskClaim.Run.Task == nil || c.taskClaim.Run.Task.StatusNote != "Waiting on legal." {
		t.Fatalf("run %+v", c)
	}
	got := bodies(c.taskClaim.Run.Context)
	if !slices.Contains(got, store.StatusNotePrefix+"Outline done.") {
		t.Fatalf("the earlier note is history and stays: %q", got)
	}
	for _, b := range got {
		if strings.Contains(b, "Waiting on legal.") {
			t.Fatalf("the current note repeated in the thread: %q", got)
		}
	}
	if c.taskClaim.Run.Selection.Window != 2 {
		t.Fatalf("selection %+v", c.taskClaim.Run.Selection)
	}
	x.finish(t, &c.taskClaim)
}
