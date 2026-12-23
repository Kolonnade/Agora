package store

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// The resting rule (0154). A task's thread works like a subagent: when no
// run is queued or running on it, its status must say that nobody needs
// to act (done, cancelled, blocked, open with no assignee, or waiting on
// an unfinished task, 0156). Any other status names the member who acts
// next (ownerSQL), so a task in it with nothing running for that member
// is repaired at once: the member is woken once more (reason continue),
// and if that does not move it, the task is set blocked and its people
// told (0139). A run end applies the rule to its task; RestSweep applies
// it every minute to tasks with no run, for a wake lost on the way.

// Outcomes of the resting rule.
const (
	RestOK      = "rests"   // the task rests, or its owner is not a hosted agent
	RestPending = "pending" // a run of its owner is queued or running on it
	RestPaused  = "paused"  // the team's instruction pauses new work
	RestWoken   = "woken"   // its owner was woken once more
	RestBlocked = "blocked" // woken once already: set blocked
	RestRefused = "refused" // its owner's wake policy doesn't let whoever put the task here wake it (0220)
)

// StoppedPrefix starts the status note of a task the rule set blocked.
const StoppedPrefix = "stopped without finishing: "

// RestResult is the rule applied to one task.
type RestResult struct {
	TaskID, Outcome string
	Wakes           []Wake
}

// ApplyRestRule applies the resting rule to task taskID now.
func (s *Store) ApplyRestRule(ctx context.Context, taskID string) (RestResult, error) {
	res := RestResult{TaskID: taskID, Outcome: RestOK}
	var owner *string
	var hosted, pending, pipeline bool
	var wakes int
	err := s.Pool.QueryRow(ctx, `SELECT `+ownerSQL+`::text, COALESCE(`+hostedAgentSQL(ownerSQL)+`, false),
			COALESCE(`+onTaskSQL(ownerSQL)+`, false), tm.pipeline, t.rest_wakes
		FROM tasks t JOIN teams tm ON tm.id = t.team_id JOIN rooms r ON r.id = t.room_id
		WHERE t.id = $1 AND r.status = 'active' AND r.retired_at IS NULL`, taskID).Scan(&owner, &hosted, &pending, &pipeline, &wakes)
	if err == pgx.ErrNoRows {
		return res, nil
	}
	if err != nil {
		return res, err
	}
	switch {
	case owner == nil || !hosted || pipeline:
		return res, nil
	case pending:
		res.Outcome = RestPending
		return res, nil
	}
	t, err := s.Task(ctx, taskID)
	if err != nil {
		return res, err
	}
	if paused, err := s.teamPaused(ctx, t.TeamID); err != nil || paused {
		res.Outcome = RestPaused
		return res, err
	}
	if wakes < 0 {
		// Refused already, and nothing asked again since.
		res.Outcome = RestRefused
		return res, nil
	}
	if wakes == 0 {
		w, err := s.wakeAgent(ctx, t, *owner, ReasonContinue, restText)
		if err != nil {
			return res, err
		}
		if w != nil && w.Refused {
			// Not looked at again until the status, assignee or reviewer
			// is set again.
			res.Outcome = RestRefused
			_, err := s.Pool.Exec(ctx, `UPDATE tasks SET rest_wakes = -1 WHERE id = $1`, taskID)
			return res, err
		}
		if _, err := s.Pool.Exec(ctx, `UPDATE tasks SET rest_wakes = rest_wakes + 1 WHERE id = $1`, taskID); err != nil {
			return res, err
		}
		res.Outcome = RestWoken
		if w != nil {
			res.Wakes = append(res.Wakes, *w)
		}
		return res, nil
	}
	st, note := "blocked", StoppedPrefix+orWord(oneLine(t.StatusNote), "no status note")
	if utf8.RuneCountInString(note) > MaxStatusNote {
		note = string([]rune(note)[:MaxStatusNote-1]) + "…"
	}
	cur, err := s.UpdateTask(ctx, taskID, TaskUpdate{Status: &st, StatusNote: &note})
	if err != nil {
		return res, err
	}
	res.Outcome = RestBlocked
	s.log().Info("resting rule: blocked", "task", taskID, "was", t.Status)
	ws, err := s.WakeOnStatus(ctx, cur, t.Status, "")
	res.Wakes = append(res.Wakes, ws...)
	return res, err
}

// restText is what a task's owner is told when the rule wakes it again.
func restText(t Task) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**This task is still %s and nothing is running on it.**", t.Status)
	if n := strings.TrimSpace(t.StatusNote); n != "" {
		fmt.Fprintf(&b, " Last status note: %s", oneLine(n))
	}
	b.WriteString("\n\n")
	switch t.Status {
	case "needs_review", "in_review":
		b.WriteString("You are its reviewer: finish the review and set approved, or changes_requested with your findings in this thread.")
	case "approved":
		b.WriteString("It is approved: merge it following the project's workflow and set done.")
	default:
		b.WriteString("Go on with the work, or move the task on before you end: needs_review with a reviewer, done, blocked with why, " +
			"or waits_on another task.")
	}
	b.WriteString(" If this run also ends with the task left like this, it is set blocked and your owner is told.")
	return b.String()
}

func orWord(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// WakeContinue wakes agentID once more on task t with text (reason
// continue): the run that ended asked to go on (next: continue) or failed
// and is retried. It counts as progress, not as the rule's one re-wake.
// text is given the task as wakeAgent does.
func (s *Store) WakeContinue(ctx context.Context, t Task, agentID string, text func(Task) string) (*Wake, error) {
	w, err := s.wakeAgent(ctx, t, agentID, ReasonContinue, text)
	if err != nil || (w != nil && w.Refused) {
		return w, err
	}
	_, err = s.Pool.Exec(ctx, `UPDATE tasks SET rest_wakes = 0 WHERE id = $1`, t.ID)
	return w, err
}

// RestSweep applies the resting rule to the tasks of teams without the
// pipeline that changed within DispatchWindow, more than a minute ago,
// whose owner is a hosted agent with no run queued or running on them and
// none that ended within the last minute (a run end applies the rule
// itself).
func (s *Store) RestSweep(ctx context.Context) ([]RestResult, error) {
	rows, err := s.Pool.Query(ctx, `SELECT t.id::text FROM tasks t JOIN teams tm ON tm.id = t.team_id JOIN rooms r ON r.id = t.room_id
		WHERE NOT tm.pipeline AND r.status = 'active' AND r.retired_at IS NULL
		  AND t.updated_at > now() - $1::interval AND t.updated_at < now() - interval '1 minute' AND t.rest_wakes >= 0
		  AND `+ownerSQL+` IS NOT NULL AND `+hostedAgentSQL(ownerSQL)+` AND NOT `+onTaskSQL(ownerSQL)+`
		  AND NOT EXISTS (SELECT 1 FROM agent_runs fx WHERE fx.task_id = t.id AND fx.finished_at > now() - interval '1 minute')
		ORDER BY t.updated_at LIMIT 100`, DispatchWindow)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var out []RestResult
	for _, id := range ids {
		r, err := s.ApplyRestRule(ctx, id)
		if err != nil {
			s.log().Warn("resting rule", "task", id, "err", err)
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// TasksBreakingRule are the ids of team teamID's tasks that break the
// resting rule now: their status names a hosted agent to act, and no run
// of it is queued or running on them.
func (s *Store) TasksBreakingRule(ctx context.Context, teamID string) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT t.id::text FROM tasks t WHERE t.team_id = $1
		AND `+ownerSQL+` IS NOT NULL AND `+hostedAgentSQL(ownerSQL)+` AND NOT `+onTaskSQL(ownerSQL), teamID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// QueueTasksBreakingRule are the ids of agentID's other tasks in room
// roomID (not exceptID) that break the resting rule now, oldest first: a
// queue run that ended there (0175) may have left a task ready but not
// taken, or set aside unfinished. Teams with the pipeline are left out.
func (s *Store) QueueTasksBreakingRule(ctx context.Context, agentID, roomID, exceptID string) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT t.id::text FROM tasks t JOIN teams tm ON tm.id = t.team_id
		WHERE t.room_id = $2 AND t.id <> $3::uuid AND NOT tm.pipeline
		AND `+ownerSQL+` = $1::uuid AND NOT `+onTaskSQL(ownerSQL)+`
		ORDER BY t.created_at`, agentID, roomID, exceptID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
