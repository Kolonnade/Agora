package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Team instructions (0048): one short, standing directive per team that
// every agent working the team's tasks sees at the top of its prompt, with
// an optional time after which the server stops waking agents for new work
// of the team (the pause). Old instructions are kept as history.

// MaxInstruction is the longest instruction, in characters.
const MaxInstruction = 1000

// InstructionLabel is the via label of the notices the server posts about
// a team instruction on its own (expiry), on the team owner's behalf.
const InstructionLabel = "team instruction"

// TeamInstruction is a team's instruction.
type TeamInstruction struct {
	ID     string `json:"id"`
	TeamID string `json:"team_id"`
	// Team is the team's slug.
	Team string `json:"team"`
	Text string `json:"text"`
	// SetBy is the handle of who set it (nil once they are deleted),
	// SetByName their name, Via the key label it was set with.
	SetByID   *string    `json:"set_by_id"`
	SetBy     *string    `json:"set_by"`
	SetByName string     `json:"set_by_name"`
	Via       string     `json:"via,omitempty"`
	SetAt     time.Time  `json:"set_at"`
	ExpiresAt *time.Time `json:"expires_at"`
	// PauseNewWorkAt: from then on the server wakes no agent for new work
	// of the team. Paused says whether that time has passed.
	PauseNewWorkAt *time.Time `json:"pause_new_work_at"`
	Paused         bool       `json:"paused"`
	// Set for a past instruction: when, by whom (handle) and why it
	// ended (cleared, replaced, expired).
	ClearedAt  *time.Time `json:"cleared_at,omitempty"`
	ClearedBy  *string    `json:"cleared_by,omitempty"`
	ClearedWhy string     `json:"cleared_why,omitempty"`
}

// PausedAt reports whether the instruction pauses new work at now.
func (i *TeamInstruction) PausedAt(now time.Time) bool {
	return i != nil && i.PauseNewWorkAt != nil && !now.Before(*i.PauseNewWorkAt)
}

// Who is how the setter is named: @handle, or "someone" once deleted.
func (i *TeamInstruction) Who() string {
	if i.SetBy == nil {
		return "someone"
	}
	return "@" + *i.SetBy
}

const instructionCols = `i.id, i.team_id, tt.slug, i.body, i.set_by, sb.handle, COALESCE(sb.name, ''), i.set_by_label, i.set_at, i.expires_at,
	i.pause_new_work_at, i.cleared_at, cb.handle, i.cleared_why`

const instructionFrom = ` FROM team_instructions i JOIN teams tt ON tt.id = i.team_id
	LEFT JOIN members sb ON sb.id = i.set_by LEFT JOIN members cb ON cb.id = i.cleared_by`

func scanInstruction(r pgx.Row, now time.Time) (TeamInstruction, error) {
	var i TeamInstruction
	err := r.Scan(&i.ID, &i.TeamID, &i.Team, &i.Text, &i.SetByID, &i.SetBy, &i.SetByName, &i.Via, &i.SetAt, &i.ExpiresAt,
		&i.PauseNewWorkAt, &i.ClearedAt, &i.ClearedBy, &i.ClearedWhy)
	i.Paused = i.ClearedAt == nil && i.PausedAt(now)
	return i, err
}

// activeAt is the SQL condition for an instruction in force at $now.
func activeAt(now string) string {
	return `i.cleared_at IS NULL AND (i.expires_at IS NULL OR i.expires_at > ` + now + `)`
}

// ActiveInstruction is the team's instruction in force at now, or nil. One
// past its expires_at is not in force even before it is swept.
func (s *Store) ActiveInstruction(ctx context.Context, teamID string, now time.Time) (*TeamInstruction, error) {
	m, err := s.ActiveInstructions(ctx, []string{teamID}, now)
	if err != nil {
		return nil, err
	}
	return m[teamID], nil
}

// ActiveInstructions are the instructions in force at now of the given
// teams, by team id.
func (s *Store) ActiveInstructions(ctx context.Context, teamIDs []string, now time.Time) (map[string]*TeamInstruction, error) {
	out := map[string]*TeamInstruction{}
	if len(teamIDs) == 0 {
		return out, nil
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+instructionCols+instructionFrom+` WHERE i.team_id = ANY($1::uuid[]) AND `+activeAt("$2"), teamIDs, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		i, err := scanInstruction(rows, now)
		if err != nil {
			return nil, err
		}
		out[i.TeamID] = &i
	}
	return out, rows.Err()
}

// RoomInstruction is the instruction in force at now of the team roomID is
// linked to, with that team's id, or nil.
func (s *Store) RoomInstruction(ctx context.Context, roomID string, now time.Time) (*TeamInstruction, error) {
	var teamID *string
	if err := s.Pool.QueryRow(ctx, `SELECT team_id::text FROM rooms WHERE id = $1 AND status = 'active'`, roomID).Scan(&teamID); err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	if teamID == nil {
		return nil, nil
	}
	return s.ActiveInstruction(ctx, *teamID, now)
}

// InstructionHistory lists a team's past instructions, newest first.
func (s *Store) InstructionHistory(ctx context.Context, teamID string, limit int, now time.Time) ([]TeamInstruction, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+instructionCols+instructionFrom+` WHERE i.team_id = $1 AND NOT (`+activeAt("$3")+`)
		ORDER BY i.cleared_at DESC NULLS FIRST, i.set_at DESC, i.id LIMIT $2`, teamID, limit, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (TeamInstruction, error) { return scanInstruction(r, now) })
}

// InstructionSet is a new instruction.
type InstructionSet struct {
	TeamID, Text       string
	ByID, ByLabel      string
	ExpiresAt, PauseAt *time.Time
	Now                time.Time
}

// SetInstruction makes in the team's instruction, replacing the one in
// force (kept as history, cleared_why replaced). prev is the replaced one,
// or nil. An instruction past its expiry that was not swept yet is ended
// as expired.
func (s *Store) SetInstruction(ctx context.Context, in InstructionSet) (prev *TeamInstruction, cur TeamInstruction, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM teams WHERE id = $1 FOR UPDATE`, in.TeamID); err != nil {
			return err
		}
		p, err := endInstruction(ctx, tx, in.TeamID, in.ByID, "replaced", in.Now)
		if err != nil {
			return err
		}
		prev = p
		var id string
		if err := tx.QueryRow(ctx, `INSERT INTO team_instructions (team_id, body, set_by, set_by_label, set_at, expires_at, pause_new_work_at)
			VALUES ($1, $2, NULLIF($3, '')::uuid, $4, $5, $6, $7) RETURNING id`,
			in.TeamID, in.Text, in.ByID, in.ByLabel, in.Now, in.ExpiresAt, in.PauseAt).Scan(&id); err != nil {
			return err
		}
		cur, err = scanInstruction(tx.QueryRow(ctx, `SELECT `+instructionCols+instructionFrom+` WHERE i.id = $1`, id), in.Now)
		return err
	})
	return prev, cur, err
}

// endInstruction ends the team's open instruction (cleared_at null) with
// why, or expired when it is past its expiry. It returns the instruction as
// it was, or nil when there was none.
func endInstruction(ctx context.Context, tx pgx.Tx, teamID, byID, why string, now time.Time) (*TeamInstruction, error) {
	i, err := scanInstruction(tx.QueryRow(ctx, `SELECT `+instructionCols+instructionFrom+` WHERE i.team_id = $1 AND i.cleared_at IS NULL FOR UPDATE OF i`, teamID), now)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if i.ExpiresAt != nil && !i.ExpiresAt.After(now) {
		why, byID = "expired", ""
	}
	if _, err := tx.Exec(ctx, `UPDATE team_instructions SET cleared_at = $2, cleared_by = NULLIF($3, '')::uuid, cleared_why = $4 WHERE id = $1`,
		i.ID, now, byID, why); err != nil {
		return nil, err
	}
	if why == "expired" {
		// It was no longer in force: nothing was replaced or cleared.
		return nil, nil
	}
	return &i, nil
}

// ClearInstruction removes the team's instruction (kept as history,
// cleared_why cleared). It is ErrNotFound when none is in force.
func (s *Store) ClearInstruction(ctx context.Context, teamID, byID string, now time.Time) (TeamInstruction, error) {
	var out *TeamInstruction
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var err error
		out, err = endInstruction(ctx, tx, teamID, byID, "cleared", now)
		return err
	})
	if err != nil {
		return TeamInstruction{}, err
	}
	if out == nil {
		return TeamInstruction{}, ErrNotFound
	}
	return *out, nil
}

// ExpiredInstructions are the instructions past their expiry at now that
// are not yet ended.
func (s *Store) ExpiredInstructions(ctx context.Context, now time.Time) ([]TeamInstruction, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+instructionCols+instructionFrom+` WHERE i.cleared_at IS NULL AND i.expires_at <= $1 ORDER BY i.expires_at`, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (TeamInstruction, error) { return scanInstruction(r, now) })
}

// ExpireInstruction ends an expired instruction. ok is false when it was
// already ended (another server, or it was replaced or cleared meanwhile).
func (s *Store) ExpireInstruction(ctx context.Context, id string, now time.Time) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE team_instructions SET cleared_at = $2, cleared_why = 'expired'
		WHERE id = $1 AND cleared_at IS NULL AND expires_at <= $2`, id, now)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// SetTeamInstructors sets which people on the team, besides its owner, may
// set its instruction: handles mapped to true allow, false disallow. Only
// people: an agent needs teams:instruct instead. ErrNotFound names no
// member of the team; ErrConflict an agent.
func (s *Store) SetTeamInstructors(ctx context.Context, teamID string, allow map[string]bool) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		for h, ok := range allow {
			var id, kind string
			if err := tx.QueryRow(ctx, `SELECT m.id, m.kind FROM team_members tm JOIN members m ON m.id = tm.member_id
				WHERE tm.team_id = $1 AND m.handle = $2`, teamID, h).Scan(&id, &kind); err != nil {
				return notFound(err)
			}
			if kind != "person" {
				return ErrConflict
			}
			if _, err := tx.Exec(ctx, `UPDATE team_members SET can_instruct = $3 WHERE team_id = $1 AND member_id = $2`, teamID, id, ok); err != nil {
				return err
			}
		}
		return nil
	})
}

// TeamInstructors are the handles of the people the owner allowed to set
// the team's instruction.
func (s *Store) TeamInstructors(ctx context.Context, teamID string) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT m.handle FROM team_members tm JOIN members m ON m.id = tm.member_id
		WHERE tm.team_id = $1 AND tm.can_instruct ORDER BY m.handle`, teamID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// TeamTimeZone is the team's time zone: its owner's (from their browser,
// 0028), or "" when unknown.
func (s *Store) TeamTimeZone(ctx context.Context, teamID string) (string, error) {
	var tz string
	err := s.Pool.QueryRow(ctx, `SELECT COALESCE(n.timezone, '') FROM teams t LEFT JOIN member_notification_state n ON n.member_id = t.owner_id
		WHERE t.id = $1`, teamID).Scan(&tz)
	return tz, notFound(err)
}

// --- the pause: held wakes ---

// HeldWake is a wake the pause held back.
type HeldWake struct {
	ID, TeamID, TaskID string
	// Kind is "assign" (AgentID was assigned the task by By*) or "route"
	// (the pipeline's step at Status, with Why and Diff).
	Kind      string
	Status    string
	AgentID   string
	ByMember  string
	ByKey     string
	ByLabel   string
	Why, Diff string
	CreatedAt time.Time
}

// HoldWake records a wake the pause held back. A task has at most one of
// each kind: a later one replaces it.
func (s *Store) HoldWake(ctx context.Context, h HeldWake) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO team_held_wakes (team_id, task_id, kind, status, agent_id, by_member, by_key, by_label, why, diff)
		VALUES ($1, $2, $3, $4, NULLIF($5, '')::uuid, NULLIF($6, '')::uuid, NULLIF($7, '')::uuid, $8, $9, $10)
		ON CONFLICT (task_id, kind) DO UPDATE SET team_id = EXCLUDED.team_id, status = EXCLUDED.status, agent_id = EXCLUDED.agent_id,
			by_member = EXCLUDED.by_member, by_key = EXCLUDED.by_key, by_label = EXCLUDED.by_label, why = EXCLUDED.why,
			diff = EXCLUDED.diff, created_at = now()`,
		h.TeamID, h.TaskID, h.Kind, h.Status, h.AgentID, h.ByMember, h.ByKey, h.ByLabel, h.Why, h.Diff)
	return err
}

// TakeHeldWakes removes and returns the team's held wakes, oldest first,
// for the pause's lifting to take up. Two servers lifting at once each get
// a share, never the same one.
func (s *Store) TakeHeldWakes(ctx context.Context, teamID string) ([]HeldWake, error) {
	rows, err := s.Pool.Query(ctx, `DELETE FROM team_held_wakes WHERE team_id = $1 RETURNING id, team_id, task_id, kind, status,
		COALESCE(agent_id::text, ''), COALESCE(by_member::text, ''), COALESCE(by_key::text, ''), by_label, why, diff, created_at`, teamID)
	if err != nil {
		return nil, err
	}
	hs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (HeldWake, error) {
		var h HeldWake
		err := r.Scan(&h.ID, &h.TeamID, &h.TaskID, &h.Kind, &h.Status, &h.AgentID, &h.ByMember, &h.ByKey, &h.ByLabel, &h.Why, &h.Diff, &h.CreatedAt)
		return h, err
	})
	if err != nil {
		return nil, err
	}
	// RETURNING has no order.
	for i := 1; i < len(hs); i++ {
		for j := i; j > 0 && hs[j].CreatedAt.Before(hs[j-1].CreatedAt); j-- {
			hs[j], hs[j-1] = hs[j-1], hs[j]
		}
	}
	return hs, nil
}

// DropHeldStep forgets the pipeline step of a task that a pause held.
func (s *Store) DropHeldStep(ctx context.Context, taskID string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM team_held_wakes WHERE task_id = $1 AND kind = 'route'`, taskID)
	return err
}

// TaskAssigneeID is the member a task is assigned to ("" for nobody).
func (s *Store) TaskAssigneeID(ctx context.Context, taskID string) (string, error) {
	var id string
	err := s.Pool.QueryRow(ctx, `SELECT COALESCE(assignee_member_id::text, '') FROM tasks WHERE id = $1`, taskID).Scan(&id)
	return id, notFound(err)
}

// HeldActivity is a held wake as the activity page shows it (0038).
type HeldActivity struct {
	TaskID    string       `json:"task_id"`
	Title     string       `json:"title"`
	Team      string       `json:"team"`
	Kind      string       `json:"kind"`
	Status    string       `json:"status,omitempty"`
	Room      ActivityRoom `json:"room"`
	MessageID string       `json:"message_id"`
	CreatedAt time.Time    `json:"created_at"`
	// Waiting is always WaitPaused.
	Waiting string `json:"waiting"`
}

// WaitPaused: the team's instruction paused new work, so the wake waits
// for the pause to be lifted (0048).
const WaitPaused = "paused"

// heldByAgent lists the held wakes of the given agents, oldest first.
func (s *Store) heldByAgent(ctx context.Context, agentIDs []string) (map[string][]HeldActivity, error) {
	rows, err := s.Pool.Query(ctx, `SELECT h.agent_id::text, k.id, k.title, t.slug, h.kind, h.status, r.id, r.slug, r.name, k.message_id, h.created_at
		FROM team_held_wakes h JOIN tasks k ON k.id = h.task_id JOIN teams t ON t.id = h.team_id JOIN rooms r ON r.id = k.room_id
		WHERE h.agent_id = ANY($1::uuid[]) ORDER BY h.created_at`, agentIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]HeldActivity{}
	for rows.Next() {
		var agent string
		x := HeldActivity{Waiting: WaitPaused}
		if err := rows.Scan(&agent, &x.TaskID, &x.Title, &x.Team, &x.Kind, &x.Status, &x.Room.ID, &x.Room.Slug, &x.Room.Name, &x.MessageID, &x.CreatedAt); err != nil {
			return nil, err
		}
		out[agent] = append(out[agent], x)
	}
	return out, rows.Err()
}

// InstructionRoom is a room of a team that takes notices about its
// instruction: linked, active and not retired.
type InstructionRoom struct {
	ID string
	// ActorIn: the member acting is in it.
	ActorIn bool
}

// InstructionRooms lists the rooms notices about team teamID's
// instruction go to, and the team's owner, who posts them where actorID is
// not a member (or for the server).
func (s *Store) InstructionRooms(ctx context.Context, teamID, actorID string) ([]InstructionRoom, string, error) {
	var owner string
	if err := s.Pool.QueryRow(ctx, `SELECT owner_id FROM teams WHERE id = $1`, teamID).Scan(&owner); err != nil {
		return nil, "", notFound(err)
	}
	rows, err := s.Pool.Query(ctx, `SELECT r.id, EXISTS (SELECT 1 FROM room_members x WHERE x.room_id = r.id AND x.member_id = NULLIF($2, '')::uuid)
		FROM rooms r WHERE r.team_id = $1 AND r.status = 'active' AND r.retired_at IS NULL ORDER BY r.created_at`, teamID, actorID)
	if err != nil {
		return nil, "", err
	}
	rs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (InstructionRoom, error) {
		var x InstructionRoom
		err := r.Scan(&x.ID, &x.ActorIn)
		return x, err
	})
	return rs, owner, err
}
