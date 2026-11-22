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

type taskClaim struct {
	Run struct {
		ID        string          `json:"id"`
		Token     string          `json:"token"`
		ThreadID  *string         `json:"thread_id"`
		TaskID    *string         `json:"task_id"`
		Task      *store.Task     `json:"task"`
		Trigger   *store.Message  `json:"trigger"`
		Context   []store.Message `json:"context"`
		Selection struct {
			Method  string `json:"method"`
			Window  int    `json:"window"`
			Kept    int    `json:"kept"`
			Handoff int    `json:"handoff"`
		} `json:"context_selection"`
		Pins  []store.Pin         `json:"pins"`
		Tasks []store.ContextTask `json:"tasks"`
	} `json:"run"`
}

// taskRunEnv is a team room with two hosted agents (elliot, paige), a pin,
// unrelated chatter and a runner; System 1's selection is on, so a test
// can see that task runs skip it.
type taskRunEnv struct {
	e      *tu.Env
	b      *tu.Client
	room   store.Room
	runner *tu.Client
	picked *int
}

func newTaskRunEnv(t *testing.T) *taskRunEnv {
	picked := 0
	e := tu.NewEnv(t, tu.Options{SelectContext: func(_ context.Context, _ store.Message, before []store.Message, _ bool) ([]bool, error) {
		picked++
		keep := make([]bool, len(before))
		for i := range keep {
			keep[i] = true
		}
		return keep, nil
	}})
	brennan := e.Member("brennan")
	core := e.Room(brennan, "Core")
	b := e.As(brennan)
	for _, h := range []string{"elliot", "paige"} {
		createAgent(t, b, map[string]any{"handle": h, "runtime": "claude"})
		b.Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	e.Team(brennan, core)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}}).
		Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/rooms/"+core.Slug+"/pins", map[string]any{"body": "Deploys happen on Tuesdays."}).Expect(t, http.StatusCreated)
	b.Post(core.Slug, "unrelated chatter about the billing launch")
	b.Post(core.Slug, "more chatter: the venue is booked")
	return &taskRunEnv{e: e, b: b, room: core, runner: runner, picked: &picked}
}

func (x *taskRunEnv) claim(t *testing.T) *taskClaim {
	t.Helper()
	var c taskClaim
	x.runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c)
	return &c
}

func (x *taskRunEnv) finish(t *testing.T, c *taskClaim) {
	t.Helper()
	x.runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
}

// noChatter fails when a task run's context holds anything from the
// room's top level.
func noChatter(t *testing.T, c *taskClaim) {
	t.Helper()
	for _, m := range c.Run.Context {
		if strings.Contains(m.Body, "chatter") {
			t.Fatalf("room history in a task run: %q", bodies(c.Run.Context))
		}
	}
	if len(c.Run.Tasks) != 0 {
		t.Fatalf("the team's other tasks in a task run: %+v", c.Run.Tasks)
	}
}

// A run triggered in a task's thread gets only the task, its thread, the
// trigger and the pins (0043).
func TestTaskRunContextThread(t *testing.T) {
	x := newTaskRunEnv(t)
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Write the launch notes", "body": "Two paragraphs, plain words."})
	other := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Pick a date"})
	x.b.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status_note": "Outline done."}).Expect(t, http.StatusOK)
	x.b.Post(x.room.Slug, "a reply in the other task's thread", map[string]any{"thread_id": other.MessageID})
	x.b.Post(x.room.Slug, "first reply on the notes", map[string]any{"thread_id": task.MessageID})
	x.b.Post(x.room.Slug, "@elliot please take this one", map[string]any{"thread_id": task.MessageID})

	c := x.claim(t)
	if c.Run.TaskID == nil || *c.Run.TaskID != task.ID || c.Run.Task == nil || c.Run.Task.Title != "Write the launch notes" ||
		c.Run.Task.Body != "Two paragraphs, plain words." || c.Run.Task.StatusNote != "Outline done." {
		t.Fatalf("task %v %+v", c.Run.TaskID, c.Run.Task)
	}
	if c.Run.ThreadID == nil || *c.Run.ThreadID != task.MessageID {
		t.Fatalf("thread %v", c.Run.ThreadID)
	}
	if c.Run.Selection.Method != "task" || *x.picked != 0 {
		t.Fatalf("selection %+v (System 1 asked %d times)", c.Run.Selection, *x.picked)
	}
	got := bodies(c.Run.Context)
	want := []string{"**Task:** Write the launch notes\n\nTwo paragraphs, plain words.", "first reply on the notes", "@elliot please take this one"}
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Fatalf("context lacks %q: %q", w, got)
		}
	}
	for _, m := range got {
		if strings.Contains(m, "other task") {
			t.Fatalf("context %q", got)
		}
	}
	noChatter(t, c)
	if len(c.Run.Pins) != 1 || c.Run.Pins[0].Body != "Deploys happen on Tuesdays." {
		t.Fatalf("pins %+v", c.Run.Pins)
	}
	// The status-note notice repeats the task's note and is left out (0045).
	if c.Run.Selection.Kept != 2 || c.Run.Selection.Window != 2 || c.Run.Selection.Handoff != 0 {
		t.Fatalf("selection %+v", c.Run.Selection)
	}
	x.finish(t, c)

	// A task announced with a mention: the announcement is the trigger and
	// the run is the task's, replying in its thread.
	ann := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Book the band", "body": "@paige can you do this?"})
	c = x.claim(t)
	if c.Run.TaskID == nil || *c.Run.TaskID != ann.ID || c.Run.ThreadID == nil || *c.Run.ThreadID != ann.MessageID ||
		c.Run.Trigger == nil || c.Run.Trigger.ID != ann.MessageID || c.Run.Selection.Method != "task" {
		t.Fatalf("announcement run: task %v thread %v trigger %+v selection %+v", c.Run.TaskID, c.Run.ThreadID, c.Run.Trigger, c.Run.Selection)
	}
	noChatter(t, c)
	x.finish(t, c)
}

// Non-task runs still get the room's context (0043 leaves them as 0025
// made them).
func TestTaskRunNonTaskKeepsRoomContext(t *testing.T) {
	x := newTaskRunEnv(t)
	newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Write the launch notes"})
	x.b.Post(x.room.Slug, "@elliot what did we decide about the venue? (see commit deadbeef12)")
	c := x.claim(t)
	if c.Run.TaskID != nil || c.Run.Task != nil || c.Run.ThreadID != nil {
		t.Fatalf("not a task run: task %v %+v thread %v", c.Run.TaskID, c.Run.Task, c.Run.ThreadID)
	}
	if c.Run.Selection.Method != "system1" {
		t.Fatalf("selection %+v", c.Run.Selection)
	}
	got := bodies(c.Run.Context)
	if !slices.Contains(got, "more chatter: the venue is booked") {
		t.Fatalf("room context missing: %q", got)
	}
	if len(c.Run.Tasks) != 1 {
		t.Fatalf("the team's tasks: %+v", c.Run.Tasks)
	}
	x.finish(t, c)
}

// A top-level hand-off naming a task runs in the task's thread with task
// context; the hand-off is copied there (0043).
func TestTaskRunHandoff(t *testing.T) {
	x := newTaskRunEnv(t)
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Write the launch notes"})
	other := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Pick a date"})
	x.b.Post(x.room.Slug, "a reply on the notes", map[string]any{"thread_id": task.MessageID})

	// An agent (here elliot, through its run) hands the task to paige.
	x.b.Post(x.room.Slug, "@elliot please plan the launch")
	c := x.claim(t)
	if c.Run.TaskID != nil {
		t.Fatalf("elliot's planning run is not a task run: %v", c.Run.TaskID)
	}
	short := task.ID[:8]
	top := x.e.Bearer(c.Run.Token).Post(x.room.Slug, "@paige please take task "+short+" and keep the status note current")
	x.finish(t, c)
	if top.ThreadID != nil {
		t.Fatalf("the hand-off itself stays at the top level: %+v", top)
	}

	p := x.claim(t)
	if p.Run.TaskID == nil || *p.Run.TaskID != task.ID || p.Run.ThreadID == nil || *p.Run.ThreadID != task.MessageID {
		t.Fatalf("paige's run: task %v thread %v", p.Run.TaskID, p.Run.ThreadID)
	}
	tr := p.Run.Trigger
	if tr == nil || tr.ID == top.ID || tr.ThreadID == nil || *tr.ThreadID != task.MessageID ||
		!strings.HasPrefix(tr.Body, store.HandoffPrefix) || !strings.Contains(tr.Body, "> @paige please take task "+short) ||
		tr.Author.Handle != "elliot" {
		t.Fatalf("trigger %+v", tr)
	}
	if p.Run.Selection.Method != "task" || p.Run.Task == nil || p.Run.Task.Title != "Write the launch notes" {
		t.Fatalf("selection %+v task %+v", p.Run.Selection, p.Run.Task)
	}
	got := bodies(p.Run.Context)
	if !slices.Contains(got, "a reply on the notes") || !slices.Contains(got, tr.Body) {
		t.Fatalf("context %q", got)
	}
	noChatter(t, p)
	for _, m := range got {
		if strings.Contains(m, "plan the launch") {
			t.Fatalf("hand-off chain from the room's top level in a task run: %q", got)
		}
	}
	// The copy is in the thread, where the room sees it.
	var th struct {
		Messages []store.Message `json:"messages"`
	}
	x.b.Do("GET", "/api/v1/rooms/"+x.room.Slug+"/messages?thread="+task.MessageID, nil).Expect(t, http.StatusOK).JSON(t, &th)
	if n := len(th.Messages); n == 0 || th.Messages[n-1].ID != tr.ID {
		t.Fatalf("thread %q", bodies(th.Messages))
	}
	x.finish(t, p)

	// Naming two tasks is ambiguous: the run stays at the top level.
	x.b.Post(x.room.Slug, "@paige take task "+task.ID[:8]+" or task "+other.ID[:8])
	p = x.claim(t)
	if p.Run.TaskID != nil || p.Run.ThreadID != nil || p.Run.Selection.Method == "task" {
		t.Fatalf("two tasks named: task %v thread %v", p.Run.TaskID, p.Run.ThreadID)
	}
	x.finish(t, p)
	// A short id without the word "task" is not a hand-off; a link to the
	// task's thread (its full announcement id) is.
	x.b.Post(x.room.Slug, "@paige see "+task.ID[:8])
	p = x.claim(t)
	if p.Run.TaskID != nil {
		t.Fatalf("bare hex moved the run: %v", p.Run.TaskID)
	}
	x.finish(t, p)
	x.b.Post(x.room.Slug, "@paige over to you: /r/"+x.room.Slug+"/t/"+other.MessageID)
	p = x.claim(t)
	if p.Run.TaskID == nil || *p.Run.TaskID != other.ID || p.Run.ThreadID == nil || *p.Run.ThreadID != other.MessageID {
		t.Fatalf("thread link: task %v thread %v", p.Run.TaskID, p.Run.ThreadID)
	}
	x.finish(t, p)
}
