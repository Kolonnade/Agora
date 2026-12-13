package store

import (
	"context"
	"regexp"

	"github.com/jackc/pgx/v5"
)

// Run ends (0060): when a task run finishes, the server decides once what
// happens next (internal/system1/runend.go decides, internal/api/runend.go
// acts). This file loads what the decision needs and records it.

// RunEndLabel is the via label of the server's line in a task's thread
// saying what it did when a run ended, posted on the team owner's (or,
// for a continue, the agent owner's) behalf.
const RunEndLabel = "run end"

// RunEndFacts is what the store knows about a finished task run.
type RunEndFacts struct {
	// Worker: the run's agent is the task's worker: it had claimed the
	// task when the run started, has it claimed now, or gave a next step.
	Worker bool
	// Next is the next step the agent gave with update_task ("" none).
	Next string
	// Final is the run's final message ("" none).
	Final string
	// Continues: automatic continues in a row before this run end, on
	// this task by this agent. Errors: error ends in a row, this one
	// included (a stop at a time or turn limit is not an error).
	Continues, Errors int
	// Pending: another run of the agent on the task (or in its thread) is
	// already queued or running, so nothing needs deciding.
	Pending bool
	// AgentOwnerID is the agent's owner.
	AgentOwnerID string
	// The task's team: its owner, lead (nil: none), settings and pipeline.
	TeamOwnerID   string
	TeamSlug      string
	LeadID, Lead  *string
	MaxContinues  int
	RunEndMinutes int
	Pipeline      bool
	// StartStatus is the task's status when the run was claimed ("" not
	// known): a run that changed it chose its own next step (0153).
	StartStatus string
}

// limitRE: a run error that is a stop at the CLI's time or turn limit.
var limitRE = regexp.MustCompile(`(?i)timed out|deadline exceeded|max(imum)?[ _-]?turns|turn limit|time limit`)

// RunEndKind is how a run ended: "ok", "limit" (its time or turn limit)
// or "error".
func RunEndKind(status, errText string) string {
	switch {
	case status == "done":
		return "ok"
	case limitRE.MatchString(errText):
		return "limit"
	}
	return "error"
}

// MarkRunTask records, when a run is claimed, the task it belongs to and
// whether its agent had claimed that task then.
func (s *Store) MarkRunTask(ctx context.Context, runID, taskID string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE agent_runs SET task_id = COALESCE(task_id, $2::uuid),
		task_worker = EXISTS (SELECT 1 FROM tasks WHERE id = $2::uuid AND claimed_member_id = agent_runs.agent_id),
		task_status = COALESCE((SELECT status FROM tasks WHERE id = $2::uuid), '')
		WHERE id = $1`, runID, taskID)
	return err
}

// QueueSwitch is a running run that went on to the next task of its
// agent's queue (0175).
type QueueSwitch struct {
	RunID, AgentID, From string
	// Dropped are the agent's queued runs on the new task, cancelled: this
	// run works it now.
	Dropped int
}

// SwitchRunTask moves the running task run whose token is keyID to task t,
// which it has just claimed (0175): a coder's run goes on to the next task
// of its queue. Its run end, next step and progress are then for t, it
// shows in t's thread, and the agent's queued runs on t (the assignment's,
// a continue) are cancelled. A run in another room, or that is no task's
// run, is left as it is. ok is false when nothing moved.
func (s *Store) SwitchRunTask(ctx context.Context, keyID string, t Task) (QueueSwitch, bool, error) {
	var out QueueSwitch
	if keyID == "" {
		return out, false, nil
	}
	ok := false
	err := s.tx(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `WITH old AS (SELECT id, task_id FROM agent_runs WHERE token_key_id = $1 AND status = 'running'
				AND task_id IS NOT NULL AND task_id <> $2::uuid AND room_id = $3 FOR UPDATE)
			UPDATE agent_runs x SET task_id = $2::uuid, task_worker = true, task_status = 'claimed', next_step = '',
				thread_id = COALESCE((SELECT COALESCE(m.thread_id, m.id) FROM messages m WHERE m.id = $4), x.thread_id),
				progress_task_id = $2::uuid, progress_at = now(), progress_doing = $5
			FROM old WHERE x.id = old.id
			RETURNING x.id, x.agent_id, old.task_id::text`, keyID, t.ID, t.RoomID, t.MessageID, "Next task: "+t.Title).
			Scan(&out.RunID, &out.AgentID, &out.From)
		if err == pgx.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		ok = true
		rows, err := tx.Query(ctx, `UPDATE agent_runs SET status = 'cancelled', finished_at = now(),
				error = 'taken up by the agent''s running run ' || $3 || ', which works its queue'
			WHERE agent_id = $1 AND task_id = $2 AND status = 'queued' RETURNING id`, out.AgentID, t.ID, out.RunID)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		out.Dropped = len(ids)
		for _, id := range append(ids, out.RunID) {
			if err := emitRun(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
	return out, ok, err
}

// SetRunNext records the next step a running run gave for task taskID
// (update_task's next). keyID is the run's token. It reports whether a
// running run of that token, for that task (or for none yet), took it.
func (s *Store) SetRunNext(ctx context.Context, keyID, taskID, next string) (bool, error) {
	if keyID == "" {
		return false, nil
	}
	tag, err := s.Pool.Exec(ctx, `UPDATE agent_runs SET next_step = $3
		WHERE token_key_id = $1 AND status = 'running' AND (task_id IS NULL OR task_id = $2::uuid)`, keyID, taskID, next)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// RunEnd loads what deciding a finished run's end needs, for its task t
// whose thread's root is root.
func (s *Store) RunEnd(ctx context.Context, run Run, t Task, root string) (RunEndFacts, error) {
	var f RunEndFacts
	var worker bool
	err := s.Pool.QueryRow(ctx, `SELECT x.task_worker OR COALESCE(k.claimed_member_id = x.agent_id, false) OR x.next_step <> '', x.next_step, x.task_status,
			COALESCE((SELECT body FROM messages WHERE id = x.reply_message_id AND deleted_at IS NULL), ''),
			COALESCE(m.owner_id::text, ''), tm.owner_id, tm.slug, tm.pm_id::text, pm.handle, tm.max_continues, tm.run_end_minutes, tm.pipeline,
			EXISTS (SELECT 1 FROM agent_runs o WHERE o.agent_id = x.agent_id AND o.id <> x.id AND o.status IN ('queued', 'running')
				AND (o.task_id = k.id OR o.thread_id::text = $3))
		FROM agent_runs x JOIN members m ON m.id = x.agent_id JOIN tasks k ON k.id = $2 JOIN teams tm ON tm.id = k.team_id
		LEFT JOIN members pm ON pm.id = tm.pm_id AND pm.status = 'active'
		WHERE x.id = $1`, run.ID, t.ID, root).Scan(&worker, &f.Next, &f.StartStatus, &f.Final, &f.AgentOwnerID, &f.TeamOwnerID, &f.TeamSlug, &f.LeadID, &f.Lead,
		&f.MaxContinues, &f.RunEndMinutes, &f.Pipeline, &f.Pending)
	if err != nil {
		return f, notFound(err)
	}
	if f.Lead == nil {
		f.LeadID = nil
	}
	f.Worker = worker
	// The agent's earlier finished runs on the task, newest first.
	rows, err := s.Pool.Query(ctx, `SELECT status, error, CASE WHEN end_by = 'rule' THEN 'rule:' || end_action ELSE end_action END FROM agent_runs
		WHERE task_id = $1 AND agent_id = $2 AND id <> $3 AND finished_at IS NOT NULL AND status IN ('done', 'failed')
		ORDER BY created_at DESC LIMIT 60`, t.ID, run.AgentID, run.ID)
	if err != nil {
		return f, err
	}
	type prev struct{ status, err, action string }
	ps, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (prev, error) {
		var p prev
		err := r.Scan(&p.status, &p.err, &p.action)
		return p, err
	})
	if err != nil {
		return f, err
	}
	for _, p := range ps {
		if p.action != "continue" {
			break
		}
		f.Continues++
	}
	if RunEndKind(run.Status, run.Error) == "error" {
		f.Errors = 1
		for _, p := range ps {
			if RunEndKind(p.status, p.err) != "error" {
				break
			}
			f.Errors++
		}
	}
	return f, nil
}

// RecordRunEnd records what was decided when a run ended. Only the first
// decision is kept: it reports false when the run already has one.
func (s *Store) RecordRunEnd(ctx context.Context, runID, action, reason, by string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE agent_runs SET end_action = $2, end_reason = $3, end_by = $4 WHERE id = $1 AND end_action = ''`,
		runID, action, reason, by)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// UpdateRunEnd changes a recorded decision, when acting on it turned out
// otherwise (a limit held a continue).
func (s *Store) UpdateRunEnd(ctx context.Context, runID, action, reason, by string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE agent_runs SET end_action = $2, end_reason = $3, end_by = $4 WHERE id = $1`, runID, action, reason, by)
	return err
}

// MarkRunEndOpen marks task taskID as left unfinished by agentID's run end
// with nothing queued, so the idle check looks at it after the team's
// run_end_minutes; an empty agentID clears it.
func (s *Store) MarkRunEndOpen(ctx context.Context, taskID, agentID string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE tasks SET run_end_agent_id = NULLIF($2, '')::uuid,
		run_end_at = CASE WHEN $2 = '' THEN NULL ELSE now() END WHERE id = $1`, taskID, agentID)
	return err
}

// ReclaimTask gives an open task back to agentID, which set it open in a
// run that is continued. It reports whether the task was open.
func (s *Store) ReclaimTask(ctx context.Context, taskID, agentID string) (Task, bool, error) {
	var t Task
	ok := false
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var roomID string
		err := tx.QueryRow(ctx, `UPDATE tasks SET status = 'claimed', claimed_member_id = $2, claimed_key_id = NULL, claimed_at = now(), updated_at = now()
			WHERE id = $1 AND status = 'open' RETURNING room_id`, taskID, agentID).Scan(&roomID)
		if err == pgx.ErrNoRows {
			ts, err := s.tasksWhere(ctx, tx, `t.id = $1`, taskID)
			if err == nil && len(ts) == 1 {
				t = ts[0]
			}
			return err
		}
		if err != nil {
			return err
		}
		ok = true
		ts, err := s.tasksWhere(ctx, tx, `t.id = $1`, taskID)
		if err != nil {
			return err
		}
		t = ts[0]
		_, err = emit(ctx, tx, roomID, "", "task.updated", t)
		return err
	})
	return t, ok, err
}

// AttentionInbox gives memberID (an agent's owner) an inbox item for
// message msgID about task taskID: a run end that needs a person.
func (s *Store) AttentionInbox(ctx context.Context, memberID, roomID, msgID, taskID string) error {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		// Told about this task a moment ago (it went blocked, 0139): once
		// is enough.
		var told bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM inbox WHERE member_id = $1 AND task_id = NULLIF($2, '')::uuid
			AND reason = 'attention' AND acked_at IS NULL AND created_at > now() - interval '5 minutes')`, memberID, taskID).Scan(&told); err != nil {
			return err
		}
		if told {
			return nil
		}
		return s.attentionTell(ctx, tx, msgID, roomID, taskID, []string{memberID})
	})
	if err == nil {
		s.kickPush()
	}
	return err
}

// SetTeamRunEnd sets a team's max_continues and run_end_minutes (nil keeps
// one).
func (s *Store) SetTeamRunEnd(ctx context.Context, teamID string, maxContinues, minutes *int) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE teams SET max_continues = COALESCE($2, max_continues), run_end_minutes = COALESCE($3, run_end_minutes),
		updated_at = now() WHERE id = $1`, teamID, maxContinues, minutes)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
