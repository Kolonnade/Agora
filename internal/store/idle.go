package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/jackc/pgx/v5"
)

// Idle checks (0023): a task claimed by a hosted agent whose agent has
// stopped. When the agent has had no run queued or running, and nobody has
// set a status note or written in the task's thread (the lead and the
// server's checks aside), for the team's idle_minutes, the server wakes the
// team's lead with a check naming the task (internal/system1/idle.go). Each
// task records what it looked like when the lead was last woken about it
// (idle_state), so the lead is not woken again until something changes.

// IdleTask is a claimed task whose agent has gone idle.
type IdleTask struct {
	Task
	// AgentID and Agent (handle) are the agent that claimed it.
	AgentID, Agent string
	// Since is the task's last activity: its claim, its status note, the
	// agent's last run, or the latest message in its thread.
	Since time.Time
	// State sums up the task and that activity; the lead is woken once per
	// state. Before is the state recorded when the lead was last woken.
	State, Before string
	// RunEnd: the agent's last run ended with the task unfinished and
	// nothing queued (0060), so the task is checked after the team's
	// run_end_minutes, and may be open again.
	RunEnd bool
}

// IdleTeam is a team with idle tasks the lead has not been woken about.
type IdleTeam struct {
	ID, Slug, Name, OwnerID string
	Lead                    RouteAgent
	Minutes                 int
	Tasks                   []IdleTask
	// Rooms the check can be posted in (checkRooms), most claimed tasks
	// first; RunnerOnline and RunsLeft are the lead's.
	Rooms                  []LullRoom
	RunnerOnline, RunsLeft bool
	// Instruction is the team's instruction in force (0048), set by the
	// check before it writes its message.
	Instruction *TeamInstruction
}

// IdleTeams lists the teams with claimed tasks that have gone idle at now
// and whose state changed since the lead was last woken about them: a lead on
// the team, idle checks on, a task claimed by a hosted agent with no run
// queued or running, and no claim, status note, run or thread message
// (other than the lead's or a check's) for idle_minutes.
func (s *Store) IdleTeams(ctx context.Context, now time.Time) ([]IdleTeam, error) {
	rows, err := s.Pool.Query(ctx, `SELECT t.id, t.slug, t.name, t.owner_id, p.id, p.handle, p.name, g.role, t.idle_minutes,
		k.id, a.id, a.handle, GREATEST(k.claimed_at, k.status_note_at, lr.at, lm.at),
		COALESCE(lr.id, ''), COALESCE(lm.id, ''), k.idle_state, k.run_end_agent_id IS NOT NULL
		FROM teams t
		JOIN members p ON p.id = t.pm_id AND p.status = 'active'
		JOIN agents g ON g.member_id = p.id
		JOIN team_members tp ON tp.team_id = t.id AND tp.member_id = p.id
		JOIN tasks k ON k.team_id = t.id AND (k.status IN ('claimed', 'changes_requested') OR (k.status = 'open' AND k.run_end_agent_id IS NOT NULL))
		JOIN rooms r ON r.id = k.room_id AND r.status = 'active' AND r.retired_at IS NULL
		JOIN members a ON a.id = COALESCE(k.claimed_member_id, k.run_end_agent_id)
		CROSS JOIN LATERAL (SELECT CASE WHEN k.run_end_agent_id IS NOT NULL AND t.run_end_minutes > 0 THEN t.run_end_minutes
			ELSE t.idle_minutes END AS mins) w
		JOIN agents ag ON ag.member_id = a.id
		JOIN messages ann ON ann.id = k.message_id
		LEFT JOIN LATERAL (SELECT x.id::text AS id, COALESCE(x.finished_at, x.started_at, x.created_at) AS at
			FROM agent_runs x WHERE x.agent_id = a.id ORDER BY x.created_at DESC LIMIT 1) lr ON true
		LEFT JOIN LATERAL (SELECT m.id::text AS id, m.created_at AS at FROM messages m
			WHERE m.room_id = k.room_id AND (m.id = COALESCE(ann.thread_id, ann.id) OR m.thread_id = COALESCE(ann.thread_id, ann.id))
			  AND m.deleted_at IS NULL AND m.author_id <> p.id AND NOT (m.via_key_id IS NULL AND m.via_label = ANY($2))
			ORDER BY m.created_at DESC LIMIT 1) lm ON true
		WHERE w.mins > 0
		  AND NOT EXISTS (SELECT 1 FROM agent_runs x WHERE x.agent_id = a.id AND x.status IN ('queued', 'running'))
		  AND GREATEST(k.claimed_at, k.status_note_at, lr.at, lm.at) <= $1::timestamptz - make_interval(mins => w.mins)
		ORDER BY t.id, k.claimed_at`, now, CheckLabels)
	if err != nil {
		return nil, err
	}
	type row struct {
		team             IdleTeam
		taskID, agentID  string
		agent            string
		since            time.Time
		run, msg, before string
		runEnd           bool
	}
	rs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		err := r.Scan(&x.team.ID, &x.team.Slug, &x.team.Name, &x.team.OwnerID, &x.team.Lead.ID, &x.team.Lead.Handle, &x.team.Lead.Name,
			&x.team.Lead.Role, &x.team.Minutes, &x.taskID, &x.agentID, &x.agent, &x.since, &x.run, &x.msg, &x.before, &x.runEnd)
		return x, err
	})
	if err != nil {
		return nil, err
	}
	var out []IdleTeam
	for _, x := range rs {
		ts, err := s.tasksWhere(ctx, s.Pool, `t.id = $1`, x.taskID)
		if err != nil {
			return nil, err
		}
		if len(ts) == 0 {
			continue
		}
		k := IdleTask{Task: ts[0], AgentID: x.agentID, Agent: x.agent, Since: x.since, Before: x.before, RunEnd: x.runEnd}
		k.State = idleState(k.Task, x.agentID, x.run, x.msg)
		if k.State == x.before {
			continue // the lead was woken about it, and nothing changed
		}
		if n := len(out); n == 0 || out[n-1].ID != x.team.ID {
			out = append(out, x.team)
		}
		out[len(out)-1].Tasks = append(out[len(out)-1].Tasks, k)
	}
	for i := range out {
		t := &out[i]
		if t.Rooms, err = s.checkRooms(ctx, t.ID, t.Lead.ID, t.OwnerID, WorkingStatuses); err != nil {
			return nil, err
		}
		if t.RunnerOnline, t.RunsLeft, err = s.leadReady(ctx, t.Lead.ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// idleState sums up a claimed task for the no-repeat rule: who claimed it
// (an agent claims with its run's token, so a new claim differs), its
// status note, the agent's latest run and the latest message in its thread
// that is neither the lead's nor a check. Ids and values, not times, so the
// same state always sums up the same.
func idleState(t Task, agentID, run, msg string) string {
	h := sha256.New()
	claimed, by := "", ""
	if t.ClaimedBy != nil {
		claimed = *t.ClaimedBy
	}
	if t.StatusNoteBy != nil {
		by = *t.StatusNoteBy
	}
	for _, s := range []string{t.ID, t.Status, agentID, claimed, t.StatusNote, by, run, msg} {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:24]
}

// ClaimIdle records, before the lead is woken, that it is being woken about
// these tasks as they are now, and returns those this caller claimed: a
// task whose recorded state is no longer the one read (another server
// claimed it meanwhile) is left out, so two servers never send the same
// check.
func (s *Store) ClaimIdle(ctx context.Context, tasks []IdleTask, now time.Time) ([]IdleTask, error) {
	var out []IdleTask
	for _, k := range tasks {
		tag, err := s.Pool.Exec(ctx, `UPDATE tasks SET idle_state = $2, idle_woke_at = $3 WHERE id = $1 AND idle_state = $4`,
			k.ID, k.State, now, k.Before)
		if err != nil {
			return out, err
		}
		if tag.RowsAffected() == 1 {
			out = append(out, k)
		}
	}
	return out, nil
}

// UnclaimIdle puts back the states ClaimIdle replaced, when the check
// could not be posted, so it is tried again on a later pass.
func (s *Store) UnclaimIdle(ctx context.Context, tasks []IdleTask) error {
	for _, k := range tasks {
		if _, err := s.Pool.Exec(ctx, `UPDATE tasks SET idle_state = $3 WHERE id = $1 AND idle_state = $2`, k.ID, k.State, k.Before); err != nil {
			return err
		}
	}
	return nil
}
