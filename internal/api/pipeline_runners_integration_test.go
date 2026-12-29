package api_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

// A job queued for an owner with no runner online that takes pipeline jobs
// (0050): the thread and the task's status note say so at once and why
// (online without --pipeline, or offline), the owner gets an inbox item for
// it, the job stays queued, and the note changes once a runner takes it.
// The runner's heartbeat records its kinds, dropping unknown ones.
func TestPipelineJobWithoutRunner(t *testing.T) {
	x := newPipeEnv(t)
	ctx := context.Background()
	beat := func(kinds ...string) {
		t.Helper()
		x.runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2"}},
			"kinds": kinds}).Expect(t, http.StatusOK)
	}
	var rt struct {
		Runners []store.Runner `json:"runners"`
	}
	beat("git_status", "task_job", "future_kind", "task_job", "task_review")
	x.b.Do("GET", "/api/v1/agents/runtimes", nil).Expect(t, http.StatusOK).JSON(t, &rt)
	if len(rt.Runners) != 1 || !slices.Equal(rt.Runners[0].Kinds, []string{"git_status", "task_job", "task_review"}) {
		t.Fatalf("runners %+v", rt.Runners)
	}

	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Fix the login bug", "assignee": "@elliot"})
	elliot, _ := x.agentRun(t, "elliot", task)
	path := "/api/v1/tasks/" + task.ID
	elliot.Do("POST", path+"/claim", nil).Expect(t, http.StatusOK)

	// Online, but without --pipeline.
	beat("git_status")
	elliot.Do("PATCH", path, map[string]any{"status": "needs_build", "status_note": "Fixed the redirect."}).Expect(t, http.StatusOK)
	m := x.lastInThread(t, task)
	if !strings.Contains(m.Body, "**Build queued** for @elliot's runner") ||
		!strings.Contains(m.Body, "**No runner can take it:** @brennan's runner is online but was not started with `--pipeline`, or has a kolo older than 1.2.3") ||
		!strings.Contains(m.Body, "kolo runner --pipeline") || !strings.Contains(m.Body, "/docs/pipeline-setup#5-let-the-runner-take-pipeline-jobs") {
		t.Fatalf("thread: %q", m.Body)
	}
	got := x.task(t, task.ID)
	if got.Status != "needs_build" || got.StatusNote != "Pipeline: Build waiting: @brennan's runner was not started with --pipeline, or has a kolo older than 1.2.3." {
		t.Fatalf("task: %q %q", got.Status, got.StatusNote)
	}
	// brennan is flagged: an inbox item for the task.
	var inbox struct {
		Items []store.InboxItem `json:"items"`
	}
	x.b.Do("GET", "/api/v1/inbox", nil).Expect(t, http.StatusOK).JSON(t, &inbox)
	flagged := 0
	for _, it := range inbox.Items {
		if it.Reason == "held" && it.TaskID != nil && *it.TaskID == task.ID && it.Message != nil && strings.Contains(it.Message.Body, "No runner can take it") {
			flagged++
		}
	}
	if flagged != 1 {
		t.Fatalf("inbox %+v", inbox.Items)
	}
	// The job is still queued: a runner that takes task jobs gets it.
	var jobs struct {
		Jobs []store.TaskJob `json:"jobs"`
	}
	x.b.Do("GET", path+"/jobs", nil).Expect(t, http.StatusOK).JSON(t, &jobs)
	if len(jobs.Jobs) != 1 || jobs.Jobs[0].Status != "queued" {
		t.Fatalf("jobs %+v", jobs.Jobs)
	}

	// Offline: the notice says so.
	if _, err := x.e.Pool.Exec(ctx, `UPDATE runners SET seen_at = now() - interval '10 minutes'`); err != nil {
		t.Fatal(err)
	}
	elliot.Do("PATCH", path, map[string]any{"status": "claimed"}).Expect(t, http.StatusOK)
	elliot.Do("PATCH", path, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	if m := x.lastInThread(t, task); !strings.Contains(m.Body, "**No runner can take it:** no runner of @brennan is online") {
		t.Fatalf("thread: %q", m.Body)
	}
	if got := x.task(t, task.ID); got.StatusNote != "Pipeline: Build waiting: no runner of @brennan is online." {
		t.Fatalf("note %q", got.StatusNote)
	}

	// The runner comes back with --pipeline and takes the job: the note
	// says it runs.
	beat("git_status", "task_job", "task_review")
	j := x.job(t, "build", task)
	if got := x.task(t, task.ID); got.StatusNote != "Build running on the runner." {
		t.Fatalf("note after the claim %q", got.StatusNote)
	}
	x.finishJob(t, j, map[string]any{"status": "passed", "diff": "d"})
	if got := x.task(t, task.ID); got.Status != "in_review" {
		t.Fatalf("after the build: %+v", got)
	}
}
