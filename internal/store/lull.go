package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/jackc/pgx/v5"
)

// Lull checks: when a team's rooms have been quiet for the team's
// lull_minutes while it has tasks waiting, the server may wake the team's
// Lead agent to hand them out (internal/system1/lull.go decides). This file
// finds those teams, loads what the decision needs, and records it.

// LullLabel is the via label of a lull check's message, which the server
// posts on the team owner's behalf.
const LullLabel = "lull check"

// IdleLabel is the via label of an idle check's message (idle.go), also
// posted on the team owner's behalf.
const IdleLabel = "idle check"

// FreeLabel is the via label of the check that wakes the lead when a coder
// is free and the team has open tasks nobody is assigned (0018).
const FreeLabel = "free check"

// PipelineLabel is the via label of the pipeline's hand-offs (0018),
// posted on the team owner's behalf in a task's thread.
const PipelineLabel = "pipeline"

// CheckLabels are the via labels of the server's checks. Their messages,
// like the lead's own, are not news: they never count as a change.
var CheckLabels = []string{LullLabel, IdleLabel, FreeLabel, JobLabel, RunEndLabel, DispatchLabel}

// WaitingStatuses are the task statuses that wait for someone to pick
// them up: open (nobody has it), blocked (someone must unblock it), and
// needs_review and in_review (a reviewer must look at it; in_review is the
// pipeline's, 0018).
var WaitingStatuses = []string{"open", "blocked", "needs_review", "in_review"}

// LullTeam is a team due a lull check.
type LullTeam struct {
	ID, Slug, Name, OwnerID string
	Lead                    RouteAgent
	Minutes                 int
	// LastAt is when the latest message in any of the team's rooms was
	// posted.
	LastAt    time.Time
	CheckedAt *time.Time
	WokeAt    *time.Time
	State     string
}

// LullTeams lists the teams due a lull check at now: a lead on the team,
// lull checks on, at least one waiting task, every linked room quiet for
// lull_minutes, and no check decided in the last lull_minutes.
func (s *Store) LullTeams(ctx context.Context, now time.Time) ([]LullTeam, error) {
	rows, err := s.Pool.Query(ctx, `SELECT t.id, t.slug, t.name, t.owner_id, p.id, p.handle, p.name, g.role, t.lull_minutes,
		q.last_at, t.lull_checked_at, t.lull_woke_at, t.lull_state
		FROM teams t
		JOIN members p ON p.id = t.pm_id AND p.status = 'active'
		JOIN agents g ON g.member_id = p.id
		JOIN team_members tm ON tm.team_id = t.id AND tm.member_id = p.id
		CROSS JOIN LATERAL (SELECT max(m.created_at) AS last_at FROM messages m JOIN rooms r ON r.id = m.room_id
			WHERE r.team_id = t.id AND r.status = 'active' AND r.retired_at IS NULL) q
		WHERE t.lull_minutes > 0 AND q.last_at IS NOT NULL
		  AND q.last_at <= $1::timestamptz - make_interval(mins => t.lull_minutes)
		  AND (t.lull_checked_at IS NULL OR t.lull_checked_at <= $1::timestamptz - make_interval(mins => t.lull_minutes))
		  AND EXISTS (SELECT 1 FROM tasks k JOIN rooms r ON r.id = k.room_id AND r.status = 'active' AND r.retired_at IS NULL
			WHERE k.team_id = t.id AND k.status = ANY($2))
		ORDER BY q.last_at`, now, WaitingStatuses)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (LullTeam, error) {
		var t LullTeam
		err := r.Scan(&t.ID, &t.Slug, &t.Name, &t.OwnerID, &t.Lead.ID, &t.Lead.Handle, &t.Lead.Name, &t.Lead.Role, &t.Minutes,
			&t.LastAt, &t.CheckedAt, &t.WokeAt, &t.State)
		return t, err
	})
}

// LullRoom is a room a lull check may be posted in.
type LullRoom struct {
	ID, Slug, Name string
	Waiting        int // waiting tasks announced in it
}

// LullContext is what a lull decision needs to know about a team.
type LullContext struct {
	// Rooms are the team's linked rooms the check can be posted in: the
	// team owner (who the check is posted for) and the lead are both members,
	// and the lead's wake policy there lets the owner wake it. Most waiting
	// tasks first.
	Rooms []LullRoom
	// Waiting are the team's waiting tasks, oldest first.
	Waiting []Task
	// Recent are the latest messages in the team's rooms (any thread),
	// oldest first.
	Recent []Message
	// Working is how many agent runs are queued or running in the team's
	// rooms.
	Working int
	// RunnerOnline: the lead's owner has a runner online for its runtime.
	// RunsLeft: the lead has not used its daily runs.
	RunnerOnline, RunsLeft bool
	// State sums up the waiting tasks and the latest message that is
	// neither the lead's nor a lull check: when it is the same as at the last
	// wake, nothing changed.
	State string
}

// LullContext loads what a lull decision needs for team t.
func (s *Store) LullContext(ctx context.Context, t LullTeam, recent int) (LullContext, error) {
	var lc LullContext
	var err error
	if lc.Rooms, err = s.checkRooms(ctx, t.ID, t.Lead.ID, t.OwnerID, WaitingStatuses); err != nil {
		return lc, err
	}
	ts, err := s.tasksWhere(ctx, s.Pool, `t.team_id = $1 AND t.status = ANY($2) AND r.status = 'active' AND r.retired_at IS NULL`, t.ID, WaitingStatuses)
	if err != nil {
		return lc, err
	}
	for i := len(ts) - 1; i >= 0; i-- { // tasksWhere is newest first
		lc.Waiting = append(lc.Waiting, ts[i])
	}
	rows, err := s.Pool.Query(ctx, `SELECT * FROM (SELECT `+msgCols+msgFrom+`
		WHERE r.team_id = $1 AND r.status = 'active' AND r.retired_at IS NULL AND m.deleted_at IS NULL ORDER BY m.created_at DESC LIMIT $2) x
		ORDER BY created_at`, t.ID, recent)
	if err != nil {
		return lc, err
	}
	if lc.Recent, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Message, error) { return scanMessage(r) }); err != nil {
		return lc, err
	}
	if err := s.fill(ctx, s.Pool, lc.Recent); err != nil {
		return lc, err
	}
	var latest string
	err = s.Pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM agent_runs x JOIN rooms r ON r.id = x.room_id WHERE r.team_id = $1 AND x.status IN ('queued', 'running')),
		COALESCE((SELECT m.id::text FROM messages m JOIN rooms r ON r.id = m.room_id
			WHERE r.team_id = $1 AND r.status = 'active' AND r.retired_at IS NULL AND m.author_id <> $2
			  AND NOT (m.via_key_id IS NULL AND m.via_label = ANY($3))
			ORDER BY m.created_at DESC LIMIT 1), '')`, t.ID, t.Lead.ID, CheckLabels).
		Scan(&lc.Working, &latest)
	if err != nil {
		return lc, notFound(err)
	}
	if lc.RunnerOnline, lc.RunsLeft, err = s.leadReady(ctx, t.Lead.ID); err != nil {
		return lc, err
	}
	h := sha256.New()
	for _, k := range lc.Waiting {
		h.Write([]byte(k.ID + "/" + k.Status + "/" + k.UpdatedAt.UTC().Format(time.RFC3339Nano) + "\n"))
	}
	h.Write([]byte("latest " + latest))
	lc.State = hex.EncodeToString(h.Sum(nil))[:24]
	return lc, nil
}

// checkRooms lists the team's linked rooms a check can be posted in: the
// team owner (who checks are posted for) and the lead are both members, and
// the lead's wake policy there lets the owner wake it. Rooms with the most
// tasks in one of statuses first.
func (s *Store) checkRooms(ctx context.Context, teamID, leadID, ownerID string, statuses []string) ([]LullRoom, error) {
	rows, err := s.Pool.Query(ctx, `SELECT r.id, r.slug, r.name,
		(SELECT count(*) FROM tasks k WHERE k.room_id = r.id AND k.team_id = r.team_id AND k.status = ANY($4))
		FROM rooms r
		JOIN room_members rp ON rp.room_id = r.id AND rp.member_id = $2
		JOIN room_members ro ON ro.room_id = r.id AND ro.member_id = $3
		JOIN members p ON p.id = $2 JOIN agents g ON g.member_id = p.id
		WHERE r.team_id = $1 AND r.status = 'active' AND r.retired_at IS NULL
		  AND (COALESCE(rp.wake_policy, g.mention_policy) = 'room' OR p.owner_id = $3)
		ORDER BY 4 DESC, lower(r.name)`, teamID, leadID, ownerID, statuses)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (LullRoom, error) {
		var x LullRoom
		err := r.Scan(&x.ID, &x.Slug, &x.Name, &x.Waiting)
		return x, err
	})
}

// leadReady reports whether the lead's owner has a runner online for its
// runtime, and whether it has runs left today.
func (s *Store) leadReady(ctx context.Context, leadID string) (online, runsLeft bool, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT `+runnerOnlineSQL("p.owner_id", "g.runtime", "g.runner_key_id")+`, `+underLimitSQL("g")+`
		FROM members p JOIN agents g ON g.member_id = p.id WHERE p.id = $1`, leadID).Scan(&online, &runsLeft)
	return online, runsLeft, notFound(err)
}

// ClaimLullCheck records that a lull check is being decided for the team at
// now. It reports false when another check claimed it since prev was read,
// so two servers never decide the same lull twice.
func (s *Store) ClaimLullCheck(ctx context.Context, teamID string, prev *time.Time, now time.Time) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE teams SET lull_checked_at = $3 WHERE id = $1 AND lull_checked_at IS NOT DISTINCT FROM $2`,
		teamID, prev, now)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// MarkLullWoke records that a lull check woke (or tried to wake) the lead
// for this state of the team.
func (s *Store) MarkLullWoke(ctx context.Context, teamID, state string, now time.Time) error {
	_, err := s.Pool.Exec(ctx, `UPDATE teams SET lull_woke_at = $2, lull_state = $3 WHERE id = $1`, teamID, now, state)
	return err
}

// RunsForMessage lists the runs a message started.
func (s *Store) RunsForMessage(ctx context.Context, msgID string) ([]Run, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+runCols+runFrom+` WHERE x.message_id = $1 ORDER BY x.created_at`, msgID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Run, error) { return scanRun(r) })
}
