package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Progress reports (0064). A hosted agent reports what it is doing and a
// rough ETA with report_progress, about every 5 minutes; each report
// renews its run's lease. The runner stops a run only when it shows no
// progress for its stall window, never at the budget.

// OverdueAfter is how far past its ETA a run is shown as overdue. It is
// only shown; nothing stops it.
const OverdueAfter = 15 * time.Minute

// RunTokenTTL is how long a run token stays valid past each run heartbeat:
// a run that keeps going keeps its token (it is revoked when the run ends).
const RunTokenTTL = time.Hour

// RunProgress is a running run's last report.
type RunProgress struct {
	Doing string    `json:"doing"`
	At    time.Time `json:"at"`
	// ETAAt is when the agent expected the run to be done.
	ETAAt   *time.Time `json:"eta_at,omitempty"`
	Percent *int       `json:"percent,omitempty"`
}

// Overdue reports whether the run is OverdueAfter past its ETA.
func (p *RunProgress) Overdue(now time.Time) bool {
	return p != nil && p.ETAAt != nil && now.After(p.ETAAt.Add(OverdueAfter))
}

// progressOf builds a RunProgress from its nullable columns (nil when the
// run never reported).
func progressOf(at *time.Time, doing string, eta *time.Time, pct *int) *RunProgress {
	if at == nil {
		return nil
	}
	return &RunProgress{Doing: doing, At: *at, ETAAt: eta, Percent: pct}
}

// ProgressReport is one report_progress call.
type ProgressReport struct {
	Doing      string
	ETAMinutes int
	Percent    *int
	// TaskID is the task it is about ("" : the run's task).
	TaskID string
}

// ProgressResult is the run a report was for.
type ProgressResult struct {
	RunID         string
	StartedAt     time.Time
	BudgetSeconds int
	TaskID        *string
}

// ErrNotRunToken: the caller is not the token of a running run (or not
// of the run named).
var ErrNotRunToken = errors.New("not a running run's token")

// ReportRunProgress records a report from tokenKeyID, the run token of a
// running run: runID is that run's id, or "current". It renews the run's
// lease and its token.
func (s *Store) ReportRunProgress(ctx context.Context, tokenKeyID, runID string, in ProgressReport) (ProgressResult, error) {
	var out ProgressResult
	var task *string
	if in.TaskID != "" {
		task = &in.TaskID
	}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `UPDATE agent_runs x SET progress_at = now(), progress_doing = $3,
				progress_eta_at = now() + make_interval(mins => $4), progress_percent = $5,
				progress_task_id = COALESCE((SELECT id FROM tasks WHERE id = $6::uuid), x.task_id, `+runTaskSQL+`),
				lease_until = now() + make_interval(secs => $7)
			WHERE x.token_key_id = $1 AND x.status = 'running' AND ($2 = 'current' OR x.id::text = $2)
			RETURNING x.id, COALESCE(x.started_at, x.created_at), x.budget_seconds, x.progress_task_id::text`,
			tokenKeyID, runID, in.Doing, in.ETAMinutes, in.Percent, task, int(LeaseFor.Seconds())).
			Scan(&out.RunID, &out.StartedAt, &out.BudgetSeconds, &out.TaskID)
		if err == pgx.ErrNoRows {
			return ErrNotRunToken
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE api_keys SET expires_at = GREATEST(expires_at, now() + make_interval(secs => $2))
			WHERE id = $1 AND revoked_at IS NULL`, tokenKeyID, int(RunTokenTTL.Seconds())); err != nil {
			return err
		}
		if err := appendProgressStep(ctx, tx, out.RunID, in.Doing); err != nil {
			return err
		}
		return emitRun(ctx, tx, out.RunID)
	})
	return out, err
}

// RunningRunForToken is the id of the running run whose token keyID is
// ("" when none), for /api/v1/me.
func (s *Store) RunningRunForToken(ctx context.Context, keyID string) (string, error) {
	var id string
	err := s.Pool.QueryRow(ctx, `SELECT id FROM agent_runs WHERE token_key_id = $1 AND status = 'running' LIMIT 1`, keyID).Scan(&id)
	if err == pgx.ErrNoRows {
		return "", nil
	}
	return id, err
}
