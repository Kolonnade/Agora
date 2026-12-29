package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// A task's home runner (0055). A pipeline task's worktree (0018) exists
// only on the computer whose runner first ran the task's coder, so the
// server records that runner (tasks.pipeline_runner_id, set when a coder
// run is claimed) and hands the task's build and merge jobs and its
// coder's runs only to it. A runner is its key: a reload keeps it (0040).
// Other runs of the same agent, and other tasks, go to any runner. When
// the home runner is offline the work waits, saying so; the owner can move
// the task to another of their runners (MoveTaskWorktree), which fetches
// the task's branch from a git remote or starts again from main.

// WorktreeMove is a move of a task's worktree to another runner that the new
// runner has not made the worktree for yet.
type WorktreeMove struct {
	// From is the old home runner's name ("" when it had none).
	From string `json:"from"`
	// Remote is the git remote of the coder's checkout the new runner
	// fetches the task's branch from ("" for origin).
	Remote string `json:"remote"`
	// Main: start again from the main branch, without fetching.
	Main bool `json:"main"`
	// By is the handle of the person who moved it.
	By string `json:"by,omitempty"`
}

// HomeRunner is a task's home runner.
type HomeRunner struct {
	KeyID, MemberID, Name string
	// Online: it reported within RunnerFresh, on a live key; Pipeline: it
	// takes pipeline jobs (kolo runner --pipeline).
	Online, Pipeline bool
	// Move is the move to it still pending, or nil.
	Move *WorktreeMove
}

// runnerNameSQL is a runner's display name (alias u).
func runnerNameSQL(u string) string {
	return `CASE WHEN ` + u + `.name <> '' THEN ` + u + `.name ELSE ` + u + `.hostname END`
}

// runTaskSQL is the task an agent run (alias x) belongs to, as RunTask
// finds it: its task_id, else the task whose announcement is the run's
// trigger or whose thread the trigger is in, in the run's room.
const runTaskSQL = `(SELECT rt.id FROM tasks rt LEFT JOIN messages rtm ON rtm.id = x.message_id LEFT JOIN messages ram ON ram.id = rt.message_id
	WHERE rt.room_id = x.room_id AND (rt.id = x.task_id OR (x.task_id IS NULL AND rtm.id IS NOT NULL
		AND (rt.message_id = COALESCE(rtm.thread_id, rtm.id) OR (rtm.thread_id IS NOT NULL AND ram.thread_id = rtm.thread_id))))
	ORDER BY (rt.message_id = COALESCE(rtm.thread_id, rtm.id)) DESC, rt.created_at LIMIT 1)`

// pinnedAwaySQL is an SQL condition on a task (alias pt): it is an active
// task of a pipeline team, pinned to a runner of owner other than key, and
// agent works it as its coder (it claimed it, or it is unclaimed and agent
// has the coder duty), so agent's runs for it go only to that runner.
func pinnedAwaySQL(agent, owner, key string) string {
	return `pt.pipeline_runner_id <> ` + key + ` AND pt.status NOT IN ('done', 'cancelled')
	AND EXISTS (SELECT 1 FROM runners hr WHERE hr.key_id = pt.pipeline_runner_id AND hr.member_id = ` + owner + `)
	AND EXISTS (SELECT 1 FROM teams pteam WHERE pteam.id = pt.team_id AND pteam.pipeline)
	AND (pt.claimed_member_id = ` + agent + ` OR (pt.claimed_member_id IS NULL AND EXISTS (SELECT 1 FROM team_members d
		WHERE d.team_id = pt.team_id AND d.member_id = ` + agent + ` AND d.duty = 'coder')))`
}

// TaskHome is the task's home runner, or nil when it has none.
func (s *Store) TaskHome(ctx context.Context, taskID string) (*HomeRunner, error) {
	var h HomeRunner
	var seen time.Time
	var live bool
	var mv []byte
	err := s.Pool.QueryRow(ctx, `SELECT u.key_id::text, u.member_id::text, `+runnerNameSQL("u")+`, u.seen_at,
		(k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now())), $2 = ANY(u.kinds), t.pipeline_move
		FROM tasks t JOIN runners u ON u.key_id = t.pipeline_runner_id JOIN api_keys k ON k.id = u.key_id
		WHERE t.id::text = $1`, taskID, KindTaskReview).Scan(&h.KeyID, &h.MemberID, &h.Name, &seen, &live, &h.Pipeline, &mv)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	h.Online = live && time.Since(seen) < RunnerFresh
	if len(mv) > 0 {
		h.Move = &WorktreeMove{}
		if json.Unmarshal(mv, h.Move) != nil {
			h.Move = nil
		}
	}
	return &h, nil
}

// PinTaskRunner makes keyID (a runner of memberID) the task's home runner
// when it has none, or one of another person (the task has a new coder);
// it reports whether it did.
func (s *Store) PinTaskRunner(ctx context.Context, taskID, keyID, memberID string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE tasks t SET pipeline_runner_id = $2, pipeline_move = NULL
		WHERE t.id::text = $1 AND EXISTS (SELECT 1 FROM runners WHERE key_id = $2::uuid AND member_id = $3)
		  AND (t.pipeline_runner_id IS NULL
			OR NOT EXISTS (SELECT 1 FROM runners hr WHERE hr.key_id = t.pipeline_runner_id AND hr.member_id = $3))`, taskID, keyID, memberID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// MoveTaskWorktree makes keyID the task's home runner, with the move
// pending until that runner has made the worktree.
func (s *Store) MoveTaskWorktree(ctx context.Context, taskID, keyID string, mv WorktreeMove) error {
	b, err := json.Marshal(mv)
	if err != nil {
		return err
	}
	tag, err := s.Pool.Exec(ctx, `UPDATE tasks SET pipeline_runner_id = $2, pipeline_move = $3, updated_at = now() WHERE id::text = $1`, taskID, keyID, b)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// WorktreeMade records that runner keyID (of memberID) made the task's
// worktree: it becomes the home runner if the task had none (and pin is
// set), and a move to it that was pending is done and returned.
func (s *Store) WorktreeMade(ctx context.Context, taskID, keyID, memberID string, pin bool) (*WorktreeMove, error) {
	var out *WorktreeMove
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var home *string
		var mv []byte
		err := tx.QueryRow(ctx, `SELECT pipeline_runner_id::text, pipeline_move FROM tasks WHERE id::text = $1 FOR UPDATE`, taskID).Scan(&home, &mv)
		if err != nil {
			return notFound(err)
		}
		if home == nil {
			if !pin {
				return nil
			}
			_, err := tx.Exec(ctx, `UPDATE tasks SET pipeline_runner_id = $2 WHERE id::text = $1
				AND EXISTS (SELECT 1 FROM runners WHERE key_id = $2::uuid AND member_id = $3)`, taskID, keyID, memberID)
			return err
		}
		if *home != keyID || len(mv) == 0 {
			return nil
		}
		out = &WorktreeMove{}
		if json.Unmarshal(mv, out) != nil {
			out = &WorktreeMove{}
		}
		_, err = tx.Exec(ctx, `UPDATE tasks SET pipeline_move = NULL WHERE id::text = $1`, taskID)
		return err
	})
	return out, err
}

// PinnedWork is queued work of a person's that waits for one of their
// runners because it holds the task's worktree.
type PinnedWork struct {
	TaskID string `json:"task_id"`
	Title  string `json:"title"`
	// Kind is build, merge or run (the coder's run).
	Kind   string `json:"kind"`
	Agent  string `json:"agent"`
	Runner string `json:"runner"`
	Online bool   `json:"online"`
}

// PinnedElsewhere lists ownerID's queued jobs and coder runs that are
// pinned to a runner of theirs other than keyID, and their agents pinned to
// another runner that have queued runs (kind "agent", 0067), so that runner
// can say why it does not take them.
func (s *Store) PinnedElsewhere(ctx context.Context, ownerID, keyID string) ([]PinnedWork, error) {
	ws, err := s.pinnedTaskWork(ctx, ownerID, keyID)
	if err != nil {
		return nil, err
	}
	as, err := s.pinnedAgentRuns(ctx, ownerID, keyID)
	return append(ws, as...), err
}

func (s *Store) pinnedTaskWork(ctx context.Context, ownerID, keyID string) ([]PinnedWork, error) {
	rows, err := s.Pool.Query(ctx, `SELECT pt.id::text, pt.title, j.kind, am.handle, `+runnerNameSQL("hr")+`, hr.seen_at,
			(hk.revoked_at IS NULL AND (hk.expires_at IS NULL OR hk.expires_at > now()))
		FROM task_jobs j JOIN tasks pt ON pt.id = j.task_id JOIN members am ON am.id = j.agent_id
		JOIN runners hr ON hr.key_id = pt.pipeline_runner_id AND hr.member_id = $1 JOIN api_keys hk ON hk.id = hr.key_id
		WHERE j.owner_id = $1 AND j.status = 'queued' AND pt.pipeline_runner_id <> $2::uuid
		UNION ALL
		SELECT pt.id::text, pt.title, 'run', m.handle, `+runnerNameSQL("hr")+`, hr.seen_at,
			(hk.revoked_at IS NULL AND (hk.expires_at IS NULL OR hk.expires_at > now()))
		FROM agent_runs x JOIN members m ON m.id = x.agent_id AND m.owner_id = $1
		CROSS JOIN LATERAL (SELECT `+runTaskSQL+` AS id) rtid
		JOIN tasks pt ON pt.id = rtid.id
		JOIN runners hr ON hr.key_id = pt.pipeline_runner_id JOIN api_keys hk ON hk.id = hr.key_id
		WHERE x.status = 'queued' AND `+pinnedAwaySQL("x.agent_id", "$1", "$2::uuid")+`
		ORDER BY 1, 3 LIMIT 50`, ownerID, keyID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (PinnedWork, error) {
		var w PinnedWork
		var seen time.Time
		var live bool
		err := r.Scan(&w.TaskID, &w.Title, &w.Kind, &w.Agent, &w.Runner, &seen, &live)
		w.Online = live && time.Since(seen) < RunnerFresh
		return w, err
	})
}

// RunnerTask is an active task whose worktree is on a runner.
type RunnerTask struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	Team      string `json:"team"`
	Room      string `json:"room"`
	MessageID string `json:"message_id"`
}

// runnerTasks maps the runners of memberID to the active tasks pinned to
// them (in active rooms), newest first.
func (s *Store) runnerTasks(ctx context.Context, memberID string) (map[string][]RunnerTask, error) {
	ts, err := s.tasksWhere(ctx, s.Pool, `t.pipeline_runner_id IN (SELECT key_id FROM runners WHERE member_id = $1)
		AND t.status NOT IN ('done', 'cancelled') AND r.status = 'active'`, memberID)
	if err != nil {
		return nil, err
	}
	out := map[string][]RunnerTask{}
	for _, t := range ts {
		k := t.PipelineRunner.ID
		out[k] = append(out[k], RunnerTask{ID: t.ID, Title: t.Title, Status: t.Status, Team: t.Team, Room: t.Room, MessageID: t.MessageID})
	}
	return out, nil
}

// HasOtherRunners reports whether memberID has a runner other than keyID,
// on a live key (online or not): only then does a task's home runner matter.
func (s *Store) HasOtherRunners(ctx context.Context, memberID, keyID string) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runners u
		JOIN api_keys k ON k.id = u.key_id AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now())
		WHERE u.member_id::text = $1 AND u.key_id::text <> $2)`, memberID, keyID).Scan(&ok)
	return ok, err
}

// TaskRunRunning reports whether agentID has a run for the task running.
func (s *Store) TaskRunRunning(ctx context.Context, taskID, agentID string) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_runs x WHERE x.agent_id::text = $2 AND x.status = 'running'
		AND `+runTaskSQL+`::text = $1)`, taskID, agentID).Scan(&ok)
	return ok, err
}
