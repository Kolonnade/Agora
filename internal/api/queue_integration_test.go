package api_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// Coders work their queue (0175, 0176; docs/status-driven-tasks.md).

// readyTasks lists the open tasks assigned to handle that nothing holds
// back (list_tasks ready=true), oldest first.
func (x *sdEnv) readyTasks(t *testing.T, c *tu.Client, handle string) []string {
	t.Helper()
	var out struct {
		Tasks []store.Task `json:"tasks"`
	}
	c.Do("GET", "/api/v1/tasks?room="+x.room.Slug+"&assignee="+handle+"&status=open&ready=true", nil).Expect(t, http.StatusOK).JSON(t, &out)
	var titles []string
	for i := len(out.Tasks) - 1; i >= 0; i-- {
		titles = append(titles, out.Tasks[i].Title)
	}
	return titles
}

// A task waiting on its own coder's task under review is ready (0176): the
// coder builds on the unreviewed commit. Another coder's task under review
// still holds a task back, changes_requested holds it again, and an
// approved task waits for what it builds on to be done before it merges.
func TestQueueReadiness(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	ctx := context.Background()
	ka := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "A schema", "assignee": "@elliot", "reviewers": []string{"@dennis"}})
	kb := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "B queries", "assignee": "@elliot", "reviewers": []string{"@dennis"}})
	kc := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "C report", "assignee": "@james", "reviewers": []string{"@dennis"}})
	x.patch(t, x.b, kb, map[string]any{"waits_on": []string{ka.ID}})
	x.patch(t, x.b, kc, map[string]any{"waits_on": []string{ka.ID}})
	if got := x.readyTasks(t, x.b, "elliot"); strings.Join(got, ",") != "A schema" {
		t.Fatalf("elliot's ready tasks %v, want only A (B waits on it)", got)
	}
	el := x.want(t, "elliot", "assignment")
	el.c.Do("POST", x.path(ka)+"/claim", nil).Expect(t, http.StatusOK)
	x.patch(t, el.c, ka, map[string]any{"status": "needs_review", "reviewer": "@dennis"})
	if got := x.readyTasks(t, el.c, "elliot"); strings.Join(got, ",") != "B queries" {
		t.Fatalf("with A under review, elliot's ready tasks %v, want B", got)
	}
	if got := x.readyTasks(t, x.b, "james"); len(got) != 0 {
		t.Fatalf("james's C waits on elliot's A under review, yet is ready: %v", got)
	}
	// While elliot's run is running in the room, B (ready, elliot's) breaks
	// no rule: the run takes it up at its next task boundary.
	if ids, _ := x.e.Store.TasksBreakingRule(ctx, x.team.ID); len(ids) != 0 {
		t.Fatalf("tasks break the resting rule while the queue run runs: %v", ids)
	}
	x.finish(t, el)
	// changes_requested holds B back again.
	x.patch(t, x.b, ka, map[string]any{"status": "changes_requested"})
	if got := x.readyTasks(t, x.b, "elliot"); len(got) != 0 {
		t.Fatalf("with changes asked on A, elliot's ready tasks %v, want none", got)
	}
	// An approved B waits for A to be done before it merges: it rests.
	x.e.Pool.Exec(ctx, `UPDATE tasks SET status = 'approved' WHERE id = $1`, kb.ID)
	x.patch(t, x.b, ka, map[string]any{"status": "approved"})
	if ids, _ := x.e.Store.TasksBreakingRule(ctx, x.team.ID); slices.Contains(ids, kb.ID) {
		t.Fatalf("approved B, waiting on A (approved, not merged), breaks the resting rule")
	}
	// A done: B (approved, elliot's) is woken to merge, and C (james's) to
	// start; not the lead (0177).
	x.e.Pool.Exec(ctx, `DELETE FROM agent_runs WHERE status = 'queued'`)
	x.patch(t, x.b, ka, map[string]any{"status": "done"})
	if got := x.queued(t); !slices.Equal(slices.Sorted(slices.Values(got)), []string{"elliot continue:B queries", "james continue:C report"}) {
		t.Fatalf("A done: queued %q", got)
	}
	c1, c2 := x.claim(t), x.claim(t)
	if c1.Run.Agent.Handle != "elliot" {
		c1 = c2
	}
	wantTaskRun(t, c1, kb, "This task is approved: merge it")
	if got := x.readyTasks(t, x.b, "james"); strings.Join(got, ",") != "C report" {
		t.Fatalf("james's ready tasks %v, want C", got)
	}
}

// A coder's run that claims its next ready task goes on with it (0175):
// the run's task, thread and progress follow, the queued assignment run
// of that task is dropped, review wakes the reviewer as before, and the
// run end is decided for the task it ended on. Ready tasks it left with
// nothing queued wake it once more; a dependency done while its queue run
// runs wakes nobody.
func TestQueueRunGoesOn(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	ctx := context.Background()
	mk := func(title string) store.Task {
		return newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": title, "assignee": "@elliot", "reviewers": []string{"@dennis"}})
	}
	ka, kb, _ := mk("A"), mk("B"), mk("C")
	x.patch(t, x.b, kb, map[string]any{"waits_on": []string{ka.ID}})
	x.wantQueued(t, "assigned", "elliot assignment:A", "elliot assignment:B", "elliot assignment:C")
	el := x.want(t, "elliot", "assignment")
	wantTaskRun := func(k store.Task) {
		t.Helper()
		var task, thread, progress string
		if err := x.e.Pool.QueryRow(ctx, `SELECT task_id::text, thread_id::text, COALESCE(progress_task_id::text, '') FROM agent_runs WHERE id = $1`, el.Run.ID).
			Scan(&task, &thread, &progress); err != nil {
			t.Fatal(err)
		}
		if task != k.ID || thread != k.MessageID || progress != k.ID {
			t.Fatalf("the run is on task %s, thread %s, progress %s; want %s (%s)", task, thread, progress, k.ID, k.Title)
		}
	}
	el.c.Do("POST", x.path(ka)+"/claim", nil).Expect(t, http.StatusOK)
	x.patch(t, el.c, ka, map[string]any{"status": "needs_review", "reviewer": "@dennis", "status_note": "A done (abc1234)."})
	x.wantQueued(t, "A to review", "elliot assignment:B", "elliot assignment:C", "dennis status:A")
	// The next ready task: B (waiting on A, elliot's, under review).
	el.c.Do("POST", x.path(kb)+"/claim", nil).Expect(t, http.StatusOK)
	wantTaskRun(kb)
	x.wantQueued(t, "B claimed in the queue run", "elliot assignment:C", "dennis status:A")
	var dropped string
	if err := x.e.Pool.QueryRow(ctx, `SELECT error FROM agent_runs WHERE task_id = $1 AND status = 'cancelled'`, kb.ID).Scan(&dropped); err != nil ||
		!strings.Contains(dropped, "works its queue") {
		t.Fatalf("B's queued assignment run: %q %v", dropped, err)
	}
	// Its next step is recorded for B, the task it works now.
	x.patch(t, el.c, kb, map[string]any{"next": "continue", "status_note": "B half done."})
	var next string
	x.e.Pool.QueryRow(ctx, `SELECT next_step FROM agent_runs WHERE id = $1`, el.Run.ID).Scan(&next)
	if next != "continue" {
		t.Fatalf("next step %q", next)
	}
	x.patch(t, el.c, kb, map[string]any{"status": "needs_review", "reviewer": "@dennis", "next": "review"})
	x.wantQueued(t, "B to review", "elliot assignment:C", "dennis status:A", "dennis status:B")
	// A dependency done while the queue run runs wakes nobody (the lead
	// only for E, a new unassigned task, 0177).
	kd := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "D", "assignee": "@elliot"})
	x.e.Pool.Exec(ctx, `DELETE FROM agent_runs WHERE status = 'queued' AND task_id = $1`, kd.ID)
	ke := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "E"})
	x.wantQueued(t, "E created", "elliot assignment:C", "dennis status:A", "dennis status:B", "gideon queue")
	x.e.Pool.Exec(ctx, `DELETE FROM agent_runs WHERE status = 'queued' AND reason = 'queue'`)
	x.patch(t, x.b, kd, map[string]any{"waits_on": []string{ke.ID}})
	x.patch(t, x.b, ke, map[string]any{"status": "done"})
	x.wantQueued(t, "E done", "elliot assignment:C", "dennis status:A", "dennis status:B")
	// The run ends on B: decided for B. C has its assignment run queued,
	// so it is left to it; D, ready with nothing queued, wakes elliot once.
	x.finish(t, el)
	action, _, why := x.decision(t, el.Run.ID)
	if !strings.Contains(why, "needs_review") {
		t.Fatalf("run end %s: %s", action, why)
	}
	x.wantQueued(t, "queue run ended", "elliot assignment:C", "dennis status:A", "dennis status:B", "elliot continue:D")
}

// TestScriptedQueue (0175, 0176) runs a lead, one coder and a reviewer
// through a chain of three tasks with no model: the coder's one run works
// the whole chain, each task waiting on the one before under review; the
// reviewer sends the first back once; the coder fixes it at a task
// boundary and merges in order. After every step no task breaks the
// resting rule.
func TestScriptedQueue(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	ctx := context.Background()
	titles := []string{"Q1 schema", "Q2 queries", "Q3 report"}
	var ks []store.Task
	sentBack := false
	codersRuns, reviews := 0, 0
	var firstRunTasks []string

	mine := func(c *tu.Client) []store.Task {
		var out struct {
			Tasks []store.Task `json:"tasks"`
		}
		c.Do("GET", "/api/v1/tasks?room="+x.room.Slug+"&assignee=elliot", nil).Expect(t, http.StatusOK).JSON(t, &out)
		slices.Reverse(out.Tasks)
		return out.Tasks
	}
	doneAll := func(c *tu.Client, ids []string) bool {
		for _, id := range ids {
			if x.task(t, id).Status != "done" {
				return false
			}
		}
		return true
	}
	// coder is one queue run: at each task boundary, fix what came back
	// and merge what is approved (in order), then take the next ready task.
	coder := func(c *sdClaim) {
		codersRuns++
		for range 10 {
			for _, k := range mine(c.c) {
				switch {
				case k.Status == "changes_requested":
					x.patch(t, c.c, k, map[string]any{"status": "needs_review", "status_note": "Fixed: added the empty-case test."})
				case k.Status == "approved" && doneAll(c.c, k.WaitsOn):
					x.patch(t, c.c, k, map[string]any{"status": "done", "status_note": "Merged."})
				}
			}
			ready := x.readyTasks(t, c.c, "elliot")
			if len(ready) == 0 {
				return
			}
			for _, k := range ks {
				if k.Title == ready[0] {
					c.c.Do("POST", x.path(k)+"/claim", nil).Expect(t, http.StatusOK)
					x.patch(t, c.c, k, map[string]any{"status": "needs_review", "reviewer": "@dennis", "status_note": k.Title + " done."})
					if codersRuns == 1 {
						firstRunTasks = append(firstRunTasks, k.Title)
					}
				}
			}
		}
		t.Fatal("the coder's queue never emptied")
	}

	x.b.Post(x.room.Slug, "@gideon please start the milestone")
	steps := 0
	for ; steps < 60; steps++ {
		c := x.claim(t)
		if c == nil {
			break
		}
		me := c.Run.Agent.Handle
		var k store.Task
		if c.Run.TaskID != nil {
			k = x.task(t, *c.Run.TaskID)
		}
		switch {
		case me == "gideon" && c.Run.Reason == "mention":
			// The lead plans once: the chain, in order, to one coder.
			for i, title := range titles {
				body := map[string]any{"room": x.room.Slug, "title": title}
				var out taskOut
				c.c.Do("POST", "/api/v1/tasks", body).Expect(t, http.StatusCreated).JSON(t, &out)
				upd := map[string]any{"assignee": "@elliot", "reviewers": []string{"@dennis"}}
				if i > 0 {
					upd["waits_on"] = []string{ks[i-1].ID}
				}
				ks = append(ks, x.patch(t, c.c, out.Task, upd))
			}
		case me == "gideon" && c.Run.Reason == "queue":
		case me == "dennis" && c.Run.Reason == "status":
			reviews++
			if k.Status != "needs_review" {
				break
			}
			x.patch(t, c.c, k, map[string]any{"status": "in_review"})
			if k.Title == titles[0] && !sentBack {
				sentBack = true
				x.patch(t, c.c, k, map[string]any{"status": "changes_requested", "note": "Please add a test for the empty case."})
			} else {
				x.patch(t, c.c, k, map[string]any{"status": "approved"})
			}
		case me == "elliot":
			coder(c)
		default:
			t.Fatalf("step %d: unexpected %s run for @%s on %q (%s)", steps, c.Run.Reason, me, k.Title, k.Status)
		}
		x.finish(t, c)
		if ids, err := x.e.Store.TasksBreakingRule(ctx, x.team.ID); err != nil || len(ids) > 0 {
			t.Fatalf("step %d (%s %s): tasks break the resting rule: %v (queued %v)", steps, me, c.Run.Reason, ids, x.queued(t))
		}
	}
	if steps >= 60 {
		t.Fatal("the team never settled")
	}
	for _, k := range ks {
		if got := x.task(t, k.ID); got.Status != "done" {
			t.Errorf("%s is %s, want done", k.Title, got.Status)
		}
	}
	if strings.Join(firstRunTasks, ",") != strings.Join(titles, ",") || !sentBack {
		t.Fatalf("the coder's first run worked %v (want the whole chain); sent back %v", firstRunTasks, sentBack)
	}
	var cancelled int
	x.e.Pool.QueryRow(ctx, `SELECT count(*) FROM agent_runs WHERE status = 'cancelled' AND error LIKE '%works its queue%'`).Scan(&cancelled)
	if cancelled != 2 {
		t.Fatalf("%d assignment runs dropped, want 2 (Q2 and Q3 were taken up by the first run)", cancelled)
	}
	t.Logf("%d runs: the coder %d (its first worked all %d tasks), the reviewer %d", steps, codersRuns, len(titles), reviews)
}

// TestScriptedQueuePlanOnce (0177): three issues arrive as unassigned
// tasks (as issue sync makes them); the lead is woken once and plans them
// as one coder's queue, in order; the coder's one run works the chain, the
// reviewer approves each, the coder merges in order. With no exception on
// the way the lead is woken exactly twice: once to plan, once to close out
// when the last task is done. Each wake's request is the board.
func TestScriptedQueuePlanOnce(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	ctx := context.Background()
	var ks []store.Task
	for _, title := range []string{"#0001 Q1 schema", "#0002 Q2 queries", "#0003 Q3 report"} {
		ks = append(ks, newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": title}))
	}
	x.wantQueued(t, "three new tasks", "gideon queue")
	var leadBodies []string
	codersRuns := 0
	mine := func(c *tu.Client) []store.Task {
		var out struct {
			Tasks []store.Task `json:"tasks"`
		}
		c.Do("GET", "/api/v1/tasks?room="+x.room.Slug+"&assignee=elliot", nil).Expect(t, http.StatusOK).JSON(t, &out)
		slices.Reverse(out.Tasks)
		return out.Tasks
	}
	doneAll := func(ids []string) bool {
		for _, id := range ids {
			if x.task(t, id).Status != "done" {
				return false
			}
		}
		return true
	}
	steps := 0
	for ; steps < 40; steps++ {
		c := x.claim(t)
		if c == nil {
			break
		}
		me := c.Run.Agent.Handle
		var k store.Task
		if c.Run.TaskID != nil {
			k = x.task(t, *c.Run.TaskID)
		}
		switch {
		case me == "gideon" && c.Run.Reason == "queue":
			leadBodies = append(leadBodies, c.Run.Trigger.Body)
			// Plan once: the chain, in order, to one coder, as one queue.
			for i, kk := range ks {
				if x.task(t, kk.ID).Assignee != nil {
					continue
				}
				upd := map[string]any{"assignee": "@elliot", "reviewers": []string{"@dennis"}}
				if i > 0 {
					upd["waits_on"] = []string{ks[i-1].ID}
				}
				x.patch(t, c.c, kk, upd)
			}
		case me == "dennis" && c.Run.Reason == "status":
			if k.Status == "needs_review" {
				x.patch(t, c.c, k, map[string]any{"status": "in_review"})
				x.patch(t, c.c, k, map[string]any{"status": "approved"})
			}
		case me == "elliot":
			codersRuns++
			for range 10 {
				for _, kk := range mine(c.c) {
					if kk.Status == "approved" && doneAll(kk.WaitsOn) {
						x.patch(t, c.c, kk, map[string]any{"status": "done", "status_note": "Merged."})
					}
				}
				ready := x.readyTasks(t, c.c, "elliot")
				if len(ready) == 0 {
					break
				}
				for _, kk := range ks {
					if kk.Title == ready[0] {
						c.c.Do("POST", x.path(kk)+"/claim", nil).Expect(t, http.StatusOK)
						x.patch(t, c.c, kk, map[string]any{"status": "needs_review", "reviewer": "@dennis", "status_note": kk.Title + " done."})
					}
				}
			}
		default:
			t.Fatalf("step %d: unexpected %s run for @%s on %q (%s)", steps, c.Run.Reason, me, k.Title, k.Status)
		}
		x.finish(t, c)
		if ids, err := x.e.Store.TasksBreakingRule(ctx, x.team.ID); err != nil || len(ids) > 0 {
			t.Fatalf("step %d (%s %s): tasks break the resting rule: %v (queued %v)", steps, me, c.Run.Reason, ids, x.queued(t))
		}
	}
	if steps >= 40 {
		t.Fatal("the team never settled")
	}
	for _, k := range ks {
		if got := x.task(t, k.ID); got.Status != "done" {
			t.Errorf("%s is %s, want done", k.Title, got.Status)
		}
	}
	if len(leadBodies) != 2 {
		t.Fatalf("the lead was woken %d times, want 2 (plan, close out): %q", len(leadBodies), leadBodies)
	}
	plan, closeOut := leadBodies[0], leadBodies[1]
	for _, want := range []string{`New task "#0001 Q1 schema"`, `New task "#0003 Q3 report"`, "Open, unassigned:", "Unfinished tasks: 3 (unassigned 3)", "- elliot: no task of the team yet"} {
		if !strings.Contains(plan, want) {
			t.Fatalf("the planning wake lacks %q:\n%s", want, plan)
		}
	}
	for _, want := range []string{"the project is finished", "Unfinished tasks: 0 (unassigned 0); done 3", "- elliot: queue empty"} {
		if !strings.Contains(closeOut, want) {
			t.Fatalf("the close-out wake lacks %q:\n%s", want, closeOut)
		}
	}
	t.Logf("%d runs: the lead 2 (plan, close out), the coder %d", steps, codersRuns)
}
