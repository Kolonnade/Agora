package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// The lead plans once (0177; docs/status-driven-tasks.md, "The lead"). It
// groups issues into tasks, orders them with waits_on and gives each coder
// its whole queue; the coders work their queues (0175, 0176) and the lead
// is woken only for exceptions:
//
//	a task blocked                                      WakeOnStatus
//	changes asked a second time on the same task        WakeOnStatus
//	a coder's queue run dry while unassigned tasks wait WakeLeadIfDry, at its run end
//	new unassigned tasks (issue sync, a person)         WakeLeadNewTask
//	the team's last unfinished task done or cancelled   WakeOnStatus: close out
//
// Never for a task done or cancelled otherwise, nor for a coder going idle
// with work still in its queue. Each wake starts a fresh session (the
// runner) with the board (TeamLeadQueue) in its request.

// What the lead is told woke it (its wake's request lists each).
const (
	WhyBlocked      = "Task %q (%s) is blocked."
	WhyChangesAgain = "Review asked for changes again on task %q (%s): round %d."
	WhyDry          = "@%s" + dryMark + " (nothing assigned to it is ready, and no run), and %d unassigned task(s) wait."
	WhyNewTask      = "New task %q (%s) arrived, unassigned."
	WhyFinished     = "Every task of the team is done or cancelled: the project is finished. Close it out."
)

// dryMark follows the coder's handle in WhyDry.
const dryMark = "'s queue is empty"

// maxLeadWhy bounds a queued lead wake's request: later reasons are
// appended up to it (the board below them says the rest).
const maxLeadWhy = 2000

// freeCoderSQL: member id expression c is a coder of team tm with an
// empty queue: not the lead, a coder (duty coder or none) that has worked
// a task of the team, with no run queued or running and no task of the
// team waiting on it (the resting rule's owner: nothing ready, claimed,
// approved, sent back, or to review).
func freeCoderSQL(c string) string {
	return c + ` IS DISTINCT FROM tm.pm_id AND tc.duty IN ('', 'coder')
	  AND EXISTS (SELECT 1 FROM tasks k WHERE k.team_id = tm.id AND ` + c + ` IN (k.claimed_member_id, k.assignee_member_id))
	  AND NOT EXISTS (SELECT 1 FROM agent_runs x WHERE x.agent_id = ` + c + ` AND x.status IN ('queued', 'running'))
	  AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.team_id = tm.id AND ` + ownerSQL + ` = ` + c + `)`
}

// unassignedSQL: task k is open with nobody assigned or claiming it.
func unassignedSQL(k string) string {
	return k + `.status = 'open' AND ` + k + `.assignee_member_id IS NULL AND ` + k + `.assignee_key_id IS NULL AND ` + k + `.claimed_member_id IS NULL`
}

// teamHasUnfinished reports whether team teamID has a task not done or
// cancelled in an active room.
func (s *Store) teamHasUnfinished(ctx context.Context, teamID string) (bool, error) {
	var open bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tasks k JOIN rooms r ON r.id = k.room_id
		WHERE k.team_id = $1 AND k.status NOT IN ('done', 'cancelled') AND r.status = 'active' AND r.retired_at IS NULL)`, teamID).Scan(&open)
	return open, err
}

// leadTeam is whether team teamID has a lead to wake for its tasks: not a
// pipeline team (0018 routes its own), not paused, with a lead that isn't
// by (the member who acted).
func (s *Store) leadTeam(ctx context.Context, teamID, by string) (bool, error) {
	var pipeline bool
	var lead string
	if err := s.Pool.QueryRow(ctx, `SELECT pipeline, COALESCE(pm_id::text, '') FROM teams WHERE id = $1`, teamID).Scan(&pipeline, &lead); err != nil {
		return false, notFound(err)
	}
	if pipeline || lead == "" || lead == by {
		return false, nil
	}
	paused, err := s.teamPaused(ctx, teamID)
	return !paused, err
}

// WakeLeadNewTask wakes the team's lead for task t, just created by by,
// when nobody is assigned to it (issue sync, a person adding work): the
// lead plans it into a coder's queue. A task created assigned goes
// straight to its coder, and the lead's own tasks wake nobody.
func (s *Store) WakeLeadNewTask(ctx context.Context, t Task, by string) (*Wake, error) {
	if t.Assignee != nil || t.ClaimedBy != nil || t.Status != "open" {
		return nil, nil
	}
	if ok, err := s.leadTeam(ctx, t.TeamID, by); err != nil || !ok {
		return nil, err
	}
	return s.WakeLead(ctx, t.TeamID, t.RoomID, fmt.Sprintf(WhyNewTask, oneLine(t.Title), shortID(t.ID)), by)
}

// WakeLeadIfDry wakes the lead of task t's team when agentID, whose run on
// t just ended, is a coder of the team whose queue is now empty (see
// freeCoderSQL) while unassigned tasks of the team wait: the lead gives it
// work. A coder that still has a ready task, a run, or work under review
// doesn't count, and neither does a team with nothing unassigned, nor a
// coder the lead already saw idle since those tasks last changed and since
// it was last given work (so a lead that keeps them back on purpose isn't
// asked again at each of the coder's run ends).
func (s *Store) WakeLeadIfDry(ctx context.Context, t Task, agentID string) (*Wake, error) {
	if ok, err := s.leadTeam(ctx, t.TeamID, agentID); err != nil || !ok {
		return nil, err
	}
	var handle string
	var waiting int
	var told bool
	err := s.Pool.QueryRow(ctx, `WITH u AS (SELECT k.updated_at FROM tasks k JOIN rooms kr ON kr.id = k.room_id
			WHERE k.team_id = $1 AND `+unassignedSQL("k")+` AND kr.status = 'active' AND kr.retired_at IS NULL)
		SELECT c.handle, (SELECT count(*) FROM u),
			EXISTS (SELECT 1 FROM agent_runs lx WHERE lx.agent_id = tm.pm_id AND lx.reason = 'queue' AND lx.started_at IS NOT NULL
				AND position('@' || c.handle || $3 IN lx.wake_text) > 0 AND lx.started_at > (SELECT max(u.updated_at) FROM u)
				AND lx.started_at > COALESCE((SELECT max(ax.created_at) FROM agent_runs ax WHERE ax.agent_id = c.id AND ax.reason = 'assignment'), '-infinity')
				AND NOT EXISTS (SELECT 1 FROM agent_runs cx WHERE cx.agent_id = c.id AND cx.created_at <= lx.started_at
					AND (cx.finished_at IS NULL OR cx.finished_at > lx.started_at)))
		FROM teams tm JOIN team_members tc ON tc.team_id = tm.id JOIN members c ON c.id = tc.member_id AND c.status = 'active' AND c.kind = 'agent'
		WHERE tm.id = $1 AND c.id = $2 AND `+freeCoderSQL("c.id"), t.TeamID, agentID, dryMark).Scan(&handle, &waiting, &told)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	// Told already: a lead wake about this coder's empty queue started
	// (built its board) while the coder had no run, after the unassigned
	// tasks last changed and after the coder was last assigned work: the
	// lead saw it idle and left those tasks. It isn't asked again until
	// either changes (or new tasks arrive).
	if waiting == 0 || told {
		return nil, nil
	}
	return s.WakeLead(ctx, t.TeamID, t.RoomID, fmt.Sprintf(WhyDry, handle, waiting), agentID)
}
