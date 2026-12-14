package api_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// Many tasks assigned to one coder at once queue one run, not one per
// task (0192): its queue run, pending or running in the room, takes each
// new one up at its next list_tasks. A coder with no run there gets one;
// another coder's assignments are their own.
func TestManyAssignmentsOneQueueRun(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	var ks []store.Task
	for i := 1; i <= 19; i++ {
		ks = append(ks, newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": fmt.Sprintf("#%04d Issue %d", i, i), "assignee": "@james"}))
	}
	x.wantQueued(t, "19 assignments to an idle coder", "james assignment:#0001 Issue 1")

	// The run is claimed (started): more assignments still add nothing.
	jm := x.want(t, "james", "assignment")
	if jm.Run.TaskID == nil || *jm.Run.TaskID != ks[0].ID {
		t.Fatalf("the queue run is not on the first task: %v", jm.Run.TaskID)
	}
	ks = append(ks, newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "#0020 Late", "assignee": "@james"}))
	x.wantQueued(t, "an assignment while the queue run runs")

	// Elliot is idle: his assignment queues his run.
	newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "#0021 Elliot's", "assignee": "@elliot"})
	x.wantQueued(t, "another coder", "elliot assignment:#0021 Elliot's")
	el := x.want(t, "elliot", "assignment")
	x.patch(t, el.c, newest(t, x, "#0021 Elliot's"), map[string]any{"status": "done"})
	x.finish(t, el)

	// James's run ends with all 20 tasks still open (it did nothing): the
	// resting rule wakes him once, one queue run, not once per task; and
	// another assignment adds nothing to it.
	x.finish(t, jm)
	x.wantQueued(t, "a queue run ended with its tasks open", "james continue:#0001 Issue 1")
	newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "#0022 After", "assignee": "@james"})
	x.wantQueued(t, "an assignment while the continue run is queued", "james continue:#0001 Issue 1")

	// Reassigning tasks to an idle coder: one run for the first.
	x.patch(t, x.b, ks[1], map[string]any{"assignee": "@dennis"})
	x.patch(t, x.b, ks[2], map[string]any{"assignee": "@dennis"})
	x.wantQueued(t, "two reassignments to an idle coder", "james continue:#0001 Issue 1", "dennis assignment:#0002 Issue 2")
}

// newest is the task titled title.
func newest(t *testing.T, x *sdEnv, title string) store.Task {
	t.Helper()
	var id string
	if err := x.e.Pool.QueryRow(t.Context(), `SELECT id::text FROM tasks WHERE title = $1`, title).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return x.task(t, id)
}

// A coder's queue run that works three independent tasks in parallel
// (subagents, 0192) claims all three, one after another, before any is
// finished; each finishes on its own, out of order, and wakes its
// reviewer; no task breaks the resting rule meanwhile, and the run end
// leaves nothing to re-wake.
func TestQueueRunParallelClaims(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	var ks []store.Task
	for _, title := range []string{"P1", "P2", "P3"} {
		ks = append(ks, newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": title, "assignee": "@elliot", "reviewers": []string{"@dennis"}}))
	}
	x.wantQueued(t, "three assigned", "elliot assignment:P1")
	el := x.want(t, "elliot", "assignment")
	for _, k := range ks {
		el.c.Do("POST", x.path(k)+"/claim", nil).Expect(t, http.StatusOK)
		x.patch(t, el.c, k, map[string]any{"status_note": "subagent started in wt-" + k.Title})
	}
	for _, k := range ks {
		if got := x.task(t, k.ID); got.Status != "claimed" {
			t.Fatalf("%s is %s, want claimed", k.Title, got.Status)
		}
	}
	x.wantQueued(t, "all three claimed")
	if ids, err := x.e.Store.TasksBreakingRule(t.Context(), x.team.ID); err != nil || len(ids) > 0 {
		t.Fatalf("tasks break the resting rule while the queue run works them: %v %v", ids, err)
	}
	// They finish out of order; the coder merges each and hands it on.
	for _, i := range []int{1, 0, 2} {
		x.patch(t, el.c, ks[i], map[string]any{"status": "needs_review", "reviewer": "@dennis", "status_note": ks[i].Title + " merged"})
	}
	x.wantQueued(t, "all three to review", "dennis status:P2", "dennis status:P1", "dennis status:P3")
	x.finish(t, el)
	x.wantQueued(t, "the queue run ended", "dennis status:P2", "dennis status:P1", "dennis status:P3")
}
