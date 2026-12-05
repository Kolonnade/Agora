package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Dispatch checks (0142). A lead hears about its team's tasks only when a
// run ends in a task's thread, or after a lull. That left a team idle in
// the 2026-12-04 test: one coder blocked, two never given work, and no
// tasks made for the next milestone. A dispatch check wakes the lead, in
// the team's room, whenever the state of its tasks changed and an agent of
// the team is free, with the whole queue, so it hands out the next work at
// once. Pipeline teams have their own free check.

// DispatchLabel is the via label of a dispatch check's message.
const DispatchLabel = "dispatch check"

// DispatchWindow is how recently a task of the team must have changed for
// a dispatch check: a team nobody is working on is left to lull checks.
const DispatchWindow = "3 hours"

// DispatchTeam is a team due a dispatch check.
type DispatchTeam struct {
	ID, Slug, Name, OwnerID string
	Lead                    RouteAgent
	// Free are the free agents' handles: on the team, not its lead, not a
	// planner or reviewer, no run queued or running, no task claimed and
	// being worked, no open task assigned.
	Free []string
	// Tasks are the team's tasks not done or cancelled, newest change
	// first; Done counts those finished within the window.
	Tasks []Task
	Done  int
	// LastRoomID is the room of the task that changed last.
	LastRoomID             string
	State, Before          string
	Rooms                  []LullRoom
	RunnerOnline, RunsLeft bool
	Instruction            *TeamInstruction
}

// DispatchTeams lists the teams without the pipeline, with a lead that has
// no run queued or running, whose tasks changed within DispatchWindow,
// with a free agent, in a state the lead was not yet woken about.
func (s *Store) DispatchTeams(ctx context.Context) ([]DispatchTeam, error) {
	rows, err := s.Pool.Query(ctx, `SELECT t.id, t.slug, t.name, t.owner_id, p.id, p.handle, p.name, g.role, t.dispatch_state,
		ARRAY(SELECT c.handle FROM team_members tc JOIN members c ON c.id = tc.member_id AND c.status = 'active' AND c.kind = 'agent'
			JOIN agents cg ON cg.member_id = c.id
			WHERE tc.team_id = t.id AND c.id <> p.id AND tc.duty IN ('', 'coder')
			  AND NOT EXISTS (SELECT 1 FROM agent_runs x WHERE x.agent_id = c.id AND x.status IN ('queued', 'running'))
			  AND NOT EXISTS (SELECT 1 FROM tasks k WHERE k.claimed_member_id = c.id AND k.status = ANY($1))
			  AND NOT EXISTS (SELECT 1 FROM tasks k WHERE k.assignee_member_id = c.id AND k.status = 'open')
			ORDER BY c.handle),
		(SELECT count(*) FROM tasks k WHERE k.team_id = t.id AND k.status = 'done' AND k.updated_at > now() - $2::interval),
		(SELECT k.room_id::text FROM tasks k WHERE k.team_id = t.id ORDER BY k.updated_at DESC LIMIT 1)
		FROM teams t
		JOIN members p ON p.id = t.pm_id AND p.status = 'active'
		JOIN agents g ON g.member_id = p.id
		JOIN team_members tp ON tp.team_id = t.id AND tp.member_id = p.id
		WHERE NOT t.pipeline
		  AND EXISTS (SELECT 1 FROM tasks k WHERE k.team_id = t.id AND k.updated_at > now() - $2::interval)
		  AND NOT EXISTS (SELECT 1 FROM agent_runs x WHERE x.agent_id = p.id AND x.status IN ('queued', 'running'))
		ORDER BY t.id`, WorkingStatuses, DispatchWindow)
	if err != nil {
		return nil, err
	}
	teams, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (DispatchTeam, error) {
		var t DispatchTeam
		var last *string
		err := r.Scan(&t.ID, &t.Slug, &t.Name, &t.OwnerID, &t.Lead.ID, &t.Lead.Handle, &t.Lead.Name, &t.Lead.Role, &t.Before, &t.Free, &t.Done, &last)
		if last != nil {
			t.LastRoomID = *last
		}
		return t, err
	})
	if err != nil {
		return nil, err
	}
	var out []DispatchTeam
	for _, t := range teams {
		if len(t.Free) == 0 {
			continue
		}
		ts, err := s.tasksWhere(ctx, s.Pool, `t.team_id = $1 AND t.status NOT IN ('done', 'cancelled')
			AND r.status = 'active' AND r.retired_at IS NULL`, t.ID)
		if err != nil {
			return nil, err
		}
		slices.SortStableFunc(ts, func(a, b Task) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
		t.Tasks = ts
		h := sha256.New()
		fmt.Fprintf(h, "%s\n%d\n", strings.Join(t.Free, ","), t.Done)
		ids := make([]string, 0, len(ts))
		for _, k := range ts {
			ids = append(ids, k.ID+":"+k.Status)
		}
		slices.Sort(ids)
		h.Write([]byte(strings.Join(ids, "\n")))
		t.State = hex.EncodeToString(h.Sum(nil))[:24]
		if t.State == t.Before {
			continue
		}
		if t.Rooms, err = s.checkRooms(ctx, t.ID, t.Lead.ID, t.OwnerID, []string{"open", "blocked", "needs_review"}); err != nil {
			return nil, err
		}
		// The room where the work just happened first.
		if i := slices.IndexFunc(t.Rooms, func(r LullRoom) bool { return r.ID == t.LastRoomID }); i > 0 {
			t.Rooms[0], t.Rooms[i] = t.Rooms[i], t.Rooms[0]
		}
		if t.RunnerOnline, t.RunsLeft, err = s.leadReady(ctx, t.Lead.ID); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// ClaimDispatchCheck records that the lead is being woken about state;
// false when another server recorded another state since before was read.
func (s *Store) ClaimDispatchCheck(ctx context.Context, teamID, before, state string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE teams SET dispatch_state = $3 WHERE id = $1 AND dispatch_state = $2`, teamID, before, state)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// UnclaimDispatchCheck puts the state back when the check was not posted.
func (s *Store) UnclaimDispatchCheck(ctx context.Context, teamID, before, state string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE teams SET dispatch_state = $2 WHERE id = $1 AND dispatch_state = $3`, teamID, before, state)
	return err
}
