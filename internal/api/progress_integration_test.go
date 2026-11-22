package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// report_progress (0064): a run token reports what it is doing and an
// ETA; the run's lease and token are renewed, the fields are stored and
// shown on the activity page and the task, the runner's heartbeat sees
// the report, and the answer carries the budget and, near or past it, a
// reminder to wrap up. Other keys are refused.
func TestRunProgress(t *testing.T) {
	x := newTaskRunEnv(t)
	ctx := context.Background()
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Write the launch notes"})
	x.b.Post(x.room.Slug, "@elliot please take this one", map[string]any{"thread_id": task.MessageID})
	c := x.claim(t)
	if c.Run.Token == "" {
		t.Fatal("no run token")
	}
	tok := x.e.Bearer(c.Run.Token)
	path := "/api/v1/runs/current/progress"
	good := map[string]any{"doing": "writing the second paragraph", "eta_minutes": 12, "percent": 40}

	// Only the run's own token.
	x.b.Do("POST", path, good).Expect(t, http.StatusForbidden)
	x.runner.Do("POST", path, good).Expect(t, http.StatusForbidden)
	tok.Do("POST", "/api/v1/runs/00000000-0000-0000-0000-000000000000/progress", good).Expect(t, http.StatusForbidden)
	// Validation.
	tok.Do("POST", path, map[string]any{"doing": " ", "eta_minutes": 5}).Expect(t, http.StatusBadRequest)
	tok.Do("POST", path, map[string]any{"doing": "x", "eta_minutes": 601}).Expect(t, http.StatusBadRequest)
	tok.Do("POST", path, map[string]any{"doing": "x"}).Expect(t, http.StatusBadRequest)
	tok.Do("POST", path, map[string]any{"doing": "x", "eta_minutes": 5, "percent": 101}).Expect(t, http.StatusBadRequest)
	tok.Do("POST", path, map[string]any{"doing": "x", "eta_minutes": 5, "task_id": "nope"}).Expect(t, http.StatusBadRequest)

	// /me says which run the token is for.
	var me struct {
		Key struct {
			RunID string `json:"run_id"`
		} `json:"key"`
	}
	tok.Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK).JSON(t, &me)
	if me.Key.RunID != c.Run.ID {
		t.Fatalf("/me run_id %q, want %q", me.Key.RunID, c.Run.ID)
	}

	// A short lease and token: the report renews both.
	if _, err := x.e.Pool.Exec(ctx, `UPDATE agent_runs SET lease_until = now() + interval '5 seconds' WHERE id = $1`, c.Run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := x.e.Pool.Exec(ctx, `UPDATE api_keys SET expires_at = now() + interval '5 seconds'
		WHERE id = (SELECT token_key_id FROM agent_runs WHERE id = $1)`, c.Run.ID); err != nil {
		t.Fatal(err)
	}
	var ans map[string]any
	tok.Do("POST", "/api/v1/runs/"+c.Run.ID+"/progress", good).Expect(t, http.StatusOK).JSON(t, &ans)
	if ans["ok"] != true || ans["next_report_in_minutes"] != float64(5) || ans["budget_minutes"] != float64(60) ||
		!strings.Contains(ans["note"].(string), "Next report in about 5 minutes") || ans["reminder"] != nil || ans["task_id"] != task.ID {
		t.Fatalf("answer %v", ans)
	}
	var lease, expires time.Time
	var doing string
	var pct int
	var eta time.Time
	if err := x.e.Pool.QueryRow(ctx, `SELECT x.lease_until, k.expires_at, x.progress_doing, x.progress_percent, x.progress_eta_at
		FROM agent_runs x JOIN api_keys k ON k.id = x.token_key_id WHERE x.id = $1`, c.Run.ID).Scan(&lease, &expires, &doing, &pct, &eta); err != nil {
		t.Fatal(err)
	}
	if time.Until(lease) < time.Minute || time.Until(expires) < 50*time.Minute {
		t.Fatalf("lease in %s, token expires in %s: not renewed", time.Until(lease), time.Until(expires))
	}
	if doing != "writing the second paragraph" || pct != 40 || time.Until(eta) < 11*time.Minute || time.Until(eta) > 13*time.Minute {
		t.Fatalf("stored %q %d %s", doing, pct, time.Until(eta))
	}

	// The runner's heartbeat gives the budget and sees the report.
	var hb struct {
		ProgressAt    *time.Time `json:"progress_at"`
		ProgressDoing string     `json:"progress_doing"`
	}
	x.runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/heartbeat", map[string]any{"budget_seconds": 1800}).Expect(t, http.StatusOK).JSON(t, &hb)
	if hb.ProgressAt == nil || hb.ProgressDoing != "writing the second paragraph" {
		t.Fatalf("heartbeat %+v", hb)
	}
	// An older runner's empty heartbeat still works.
	x.runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/heartbeat", nil).Expect(t, http.StatusOK)

	// Shown on the activity page and the task.
	var act store.Activity
	x.b.Do("GET", "/api/v1/agents/activity", nil).Expect(t, http.StatusOK).JSON(t, &act)
	var shown *store.RunProgress
	for _, a := range act.Agents {
		if a.Handle == "elliot" && a.Running != nil {
			shown = a.Running.Progress
		}
	}
	if shown == nil || shown.Doing != "writing the second paragraph" || shown.Percent == nil || *shown.Percent != 40 || shown.ETAAt == nil {
		t.Fatalf("activity progress %+v", shown)
	}
	var got taskOut
	x.b.Do("GET", "/api/v1/tasks/"+task.ID, nil).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Task.Progress == nil || got.Task.Progress.Doing != "writing the second paragraph" {
		t.Fatalf("task progress %+v", got.Task.Progress)
	}

	// Near the budget (30 minutes, 25 used): a reminder to wrap up.
	if _, err := x.e.Pool.Exec(ctx, `UPDATE agent_runs SET started_at = now() - interval '25 minutes' WHERE id = $1`, c.Run.ID); err != nil {
		t.Fatal(err)
	}
	tok.Do("POST", path, good).Expect(t, http.StatusOK).JSON(t, &ans)
	if r, _ := ans["reminder"].(string); !strings.Contains(r, "nearly used") || ans["minutes_left"] != float64(5) {
		t.Fatalf("near the budget: %v", ans)
	}
	// Past budget + 15m: still answered, asked to wrap up now.
	if _, err := x.e.Pool.Exec(ctx, `UPDATE agent_runs SET started_at = now() - interval '50 minutes' WHERE id = $1`, c.Run.ID); err != nil {
		t.Fatal(err)
	}
	tok.Do("POST", path, good).Expect(t, http.StatusOK).JSON(t, &ans)
	if r, _ := ans["reminder"].(string); !strings.Contains(r, "wrap up now") || ans["over_budget_minutes"] != float64(20) {
		t.Fatalf("past the budget: %v", ans)
	}

	// Overdue: 15 minutes past the ETA is shown, never stopped.
	if _, err := x.e.Pool.Exec(ctx, `UPDATE agent_runs SET progress_eta_at = now() - interval '20 minutes' WHERE id = $1`, c.Run.ID); err != nil {
		t.Fatal(err)
	}
	x.b.Do("GET", "/api/v1/agents/activity", nil).Expect(t, http.StatusOK).JSON(t, &act)
	for _, a := range act.Agents {
		if a.Handle == "elliot" {
			if a.Running == nil || !a.Running.Progress.Overdue(time.Now()) {
				t.Fatalf("not overdue: %+v", a.Running)
			}
		}
	}

	// After the run ends, the token can no longer report.
	x.finish(t, c)
	tok.Do("POST", path, good).Expect(t, http.StatusUnauthorized)
}
