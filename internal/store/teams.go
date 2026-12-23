package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Team is a set of members (people and agents) who share tasks. Rooms may be
// linked to a team; a linked room's Tasks tab shows the team's tasks.
type Team struct {
	ID        string    `json:"id"`
	Slug      string    `json:"slug"`
	Name      string    `json:"name"`
	OwnerID   string    `json:"owner_id"`
	CreatedAt time.Time `json:"created_at"`
	// For the asking member.
	Role string `json:"role"`
	// Rooms linked to the team, MemberCount its members, OpenTasks its tasks
	// that are not done or cancelled.
	Rooms       []TeamRoom `json:"rooms"`
	MemberCount int        `json:"member_count"`
	OpenTasks   int        `json:"open_tasks"`
	// Lead is the team's lead agent (its handle), or nil (0069; the
	// column is still teams.pm_id). When the team's rooms have been quiet
	// for LullMinutes while tasks wait, the server may wake it to hand
	// them out (0 turns that off).
	LeadID *string `json:"lead_id"`
	Lead   *string `json:"lead"`
	// PMID and PM are LeadID and Lead under their names before 0069,
	// kept in the JSON for older clients (deprecated).
	PMID        *string    `json:"pm_id"`
	PM          *string    `json:"pm"`
	LullMinutes int        `json:"lull_minutes"`
	LullWokeAt  *time.Time `json:"lull_woke_at"`
	// IdleMinutes: when the agent working a claimed task has had no run,
	// and nobody has noted or written in the task's thread, for this long,
	// the lead is woken to check on it (0 turns that off).
	IdleMinutes int `json:"idle_minutes"`
	// MaxContinues: automatic continue runs in a row on one task before
	// the lead is woken instead; RunEndMinutes: how soon the idle check
	// looks at a task whose last run ended unfinished (0060).
	MaxContinues  int `json:"max_continues"`
	RunEndMinutes int `json:"run_end_minutes"`
	// RetireAfterDays: a work room is retired automatically once every
	// task it was opened for is done or cancelled and it has been quiet
	// this many days (0 turns that off, the default).
	RetireAfterDays int `json:"retire_after_days"`
	// ContextDays and ContextMessages limit a run's context in the team's
	// rooms to recent activity (0025): messages newer than ContextDays
	// days (0: no age limit), at most ContextMessages of them. nil takes
	// the server's default.
	ContextDays     *int `json:"context_days"`
	ContextMessages *int `json:"context_messages"`
	// Pipeline: status changes of the team's tasks are routed to the role
	// that picks them up next, and kolo runners build and merge (0018).
	Pipeline bool `json:"pipeline"`
	// Instruction is the team's instruction in force (0048), or nil;
	// CanInstruct says whether the asking member is a person the owner
	// allowed to set it.
	Instruction *TeamInstruction `json:"instruction"`
	CanInstruct bool             `json:"can_instruct"`
}

// TeamRoom is a room linked to a team.
type TeamRoom struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
	// OpenedBy: a work room's opener (0023), by handle.
	OpenedBy *string `json:"opened_by,omitempty"`
	// RetiredAt: the room is retired (0024), archived and read-only.
	RetiredAt *time.Time `json:"retired_at,omitempty"`
}

// TeamMember is one member of a team.
type TeamMember struct {
	Member
	Role     string    `json:"role"`
	JoinedAt time.Time `json:"joined_at"`
	// Duty is the member's job on the team's pipeline: planner, coder,
	// reviewer or "" (0018).
	Duty string `json:"duty"`
	// CanInstruct: a person the owner allowed to set the team's
	// instruction (0048).
	CanInstruct bool `json:"can_instruct"`
}

// teamRoleSQL is the caller's role on a team: the agent that made a team
// for its owner (created_by, 0106) keeps owner rights on it.
const teamRoleSQL = `CASE WHEN tm.role <> 'owner' AND t.created_by = tm.member_id AND t.created_by <> t.owner_id THEN 'owner' ELSE tm.role END`

const teamSelect = `SELECT t.id, t.slug, t.name, t.owner_id, t.created_at, ` + teamRoleSQL + `,
	(SELECT count(*) FROM team_members x WHERE x.team_id = t.id),
	(SELECT count(*) FROM tasks k WHERE k.team_id = t.id AND k.status NOT IN ('done', 'cancelled')),
	t.pm_id, pm.handle, t.lull_minutes, t.lull_woke_at, t.idle_minutes, t.retire_after_days, t.context_days, t.context_messages, t.pipeline, tm.can_instruct,
	t.max_continues, t.run_end_minutes
	FROM teams t JOIN team_members tm ON tm.team_id = t.id AND tm.member_id = $1
	LEFT JOIN members pm ON pm.id = t.pm_id`

func (s *Store) teamsWhere(ctx context.Context, q querier, where string, args ...any) ([]Team, error) {
	rows, err := q.Query(ctx, teamSelect+` WHERE `+where+` ORDER BY lower(t.name)`, args...)
	if err != nil {
		return nil, err
	}
	teams, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Team, error) {
		var t Team
		err := r.Scan(&t.ID, &t.Slug, &t.Name, &t.OwnerID, &t.CreatedAt, &t.Role, &t.MemberCount, &t.OpenTasks,
			&t.LeadID, &t.Lead, &t.LullMinutes, &t.LullWokeAt, &t.IdleMinutes, &t.RetireAfterDays, &t.ContextDays, &t.ContextMessages, &t.Pipeline, &t.CanInstruct,
			&t.MaxContinues, &t.RunEndMinutes)
		t.PMID, t.PM = t.LeadID, t.Lead
		t.Rooms = []TeamRoom{}
		return t, err
	})
	if err != nil || len(teams) == 0 {
		return teams, err
	}
	idx := map[string]int{}
	ids := make([]string, len(teams))
	for i, t := range teams {
		idx[t.ID] = i
		ids[i] = t.ID
	}
	rows, err = q.Query(ctx, `SELECT r.team_id, r.id, r.slug, r.name, o.handle, r.retired_at FROM rooms r LEFT JOIN members o ON o.id = r.opened_by
		WHERE r.team_id = ANY($1::uuid[]) AND r.status = 'active' ORDER BY r.retired_at IS NOT NULL, lower(r.name)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var teamID string
		var r TeamRoom
		if err := rows.Scan(&teamID, &r.ID, &r.Slug, &r.Name, &r.OpenedBy, &r.RetiredAt); err != nil {
			return nil, err
		}
		t := &teams[idx[teamID]]
		t.Rooms = append(t.Rooms, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ins, err := s.ActiveInstructions(ctx, ids, time.Now())
	if err != nil {
		return nil, err
	}
	for id, i := range ins {
		teams[idx[id]].Instruction = i
	}
	return teams, nil
}

// TeamsFor lists the teams memberID belongs to.
func (s *Store) TeamsFor(ctx context.Context, memberID string) ([]Team, error) {
	return s.teamsWhere(ctx, s.Pool, `true`, memberID)
}

// TeamFor returns a team by slug or id if memberID belongs to it.
func (s *Store) TeamFor(ctx context.Context, ref, memberID string) (Team, error) {
	ts, err := s.teamsWhere(ctx, s.Pool, `(t.slug = $2 OR t.id::text = $2)`, memberID, ref)
	if err != nil {
		return Team{}, notFound(err)
	}
	if len(ts) == 0 {
		return Team{}, ErrNotFound
	}
	return ts[0], nil
}

// TeamIDsFor returns the ids of the teams memberID belongs to.
func (s *Store) TeamIDsFor(ctx context.Context, memberID string) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT team_id FROM team_members WHERE member_id = $1`, memberID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// TeamIDsOfRooms returns the teams the given rooms are linked to.
func (s *Store) TeamIDsOfRooms(ctx context.Context, roomIDs []string) (map[string]bool, error) {
	rows, err := s.Pool.Query(ctx, `SELECT DISTINCT team_id FROM rooms WHERE id = ANY($1::uuid[]) AND team_id IS NOT NULL AND status = 'active'`, roomIDs)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// IsTeamMember reports whether memberID is on teamID.
func (s *Store) IsTeamMember(ctx context.Context, teamID, memberID string) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM team_members WHERE team_id = $1 AND member_id = $2)`, teamID, memberID).Scan(&ok)
	return ok, notFound(err)
}

// TeamMembers lists a team's members, the owner first.
func (s *Store) TeamMembers(ctx context.Context, teamID string) ([]TeamMember, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+memberColsFor("m")+`, tm.role, tm.joined_at, tm.duty, tm.can_instruct
		FROM team_members tm JOIN members m ON m.id = tm.member_id WHERE tm.team_id = $1
		ORDER BY tm.role DESC, lower(m.name)`, teamID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (TeamMember, error) {
		var m TeamMember
		err := r.Scan(&m.ID, &m.Subject, &m.Email, &m.Name, &m.Avatar, &m.Handle, &m.Status, &m.IsAdmin, &m.CreatedAt, &m.Kind, &m.OwnerID, &m.Role, &m.JoinedAt, &m.Duty, &m.CanInstruct)
		return m, err
	})
}

// CreateTeam creates a team owned by ownerID. With fromRoomID, every member
// of that room joins the team too and the room is linked to it.
func (s *Store) CreateTeam(ctx context.Context, ownerID, name, fromRoomID string) (Team, error) {
	return s.CreateTeamAs(ctx, ownerID, ownerID, name, fromRoomID)
}

// CreateTeamAs creates a team owned by ownerID and made by memberID: a
// hosted agent's team belongs to its owner (0106, as rooms since 0121),
// and the agent joins it as a member that keeps owner rights there. The
// team is returned as memberID sees it.
func (s *Store) CreateTeamAs(ctx context.Context, ownerID, memberID, name, fromRoomID string) (Team, error) {
	var id string
	err := s.tx(ctx, func(tx pgx.Tx) error {
		base := slugify(name, 40)
		if base == "" {
			base = "team"
		}
		for i := 0; ; i++ {
			slug := base
			if i > 0 {
				slug = base + "-" + randHex(2)
			}
			err := tx.QueryRow(ctx, `INSERT INTO teams (slug, name, owner_id) VALUES ($1, $2, $3)
				ON CONFLICT (slug) DO NOTHING RETURNING id`, slug, name, ownerID).Scan(&id)
			if err == nil {
				break
			}
			if err != pgx.ErrNoRows || i > 20 {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO team_members (team_id, member_id, role) VALUES ($1, $2, 'owner')`, id, ownerID); err != nil {
			return err
		}
		if memberID != ownerID {
			if _, err := tx.Exec(ctx, `UPDATE teams SET created_by = $2 WHERE id = $1`, id, memberID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO team_members (team_id, member_id) VALUES ($1, $2)`, id, memberID); err != nil {
				return err
			}
		}
		if fromRoomID == "" {
			return nil
		}
		if _, err := tx.Exec(ctx, `INSERT INTO team_members (team_id, member_id)
			SELECT $1, member_id FROM room_members WHERE room_id = $2 ON CONFLICT DO NOTHING`, id, fromRoomID); err != nil {
			return err
		}
		return setRoomTeam(ctx, tx, fromRoomID, id)
	})
	if err != nil {
		return Team{}, err
	}
	return s.TeamFor(ctx, id, memberID)
}

// UpdateTeam renames a team.
func (s *Store) UpdateTeam(ctx context.Context, teamID, name string) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE teams SET name = $2, updated_at = now() WHERE id = $1`, teamID, name)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetTeamLead makes leadID (an agent on the team) the team's lead, or clears it
// when leadID is "". Changing the lead starts lull checks afresh.
func (s *Store) SetTeamLead(ctx context.Context, teamID, leadID string) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE teams SET pm_id = NULLIF($2, '')::uuid, lull_state = '', lull_woke_at = NULL,
		lull_checked_at = NULL, updated_at = now() WHERE id = $1`, teamID, leadID)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetTeamIdle sets how many idle minutes on a claimed task wake the lead (0:
// never).
func (s *Store) SetTeamIdle(ctx context.Context, teamID string, minutes int) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE teams SET idle_minutes = $2, updated_at = now() WHERE id = $1`, teamID, minutes)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetTeamRetire sets after how many quiet days a finished work room is
// retired automatically (0: never).
func (s *Store) SetTeamRetire(ctx context.Context, teamID string, days int) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE teams SET retire_after_days = $2, updated_at = now() WHERE id = $1`, teamID, days)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetTeamContext sets the team's context limits (0025); nil puts back the
// server's default.
func (s *Store) SetTeamContext(ctx context.Context, teamID string, days, messages *int) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE teams SET context_days = $2, context_messages = $3, updated_at = now() WHERE id = $1`, teamID, days, messages)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetTeamLull sets how many quiet minutes start a lull check (0: never).
func (s *Store) SetTeamLull(ctx context.Context, teamID string, minutes int) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE teams SET lull_minutes = $2, updated_at = now() WHERE id = $1`, teamID, minutes)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteTeam deletes a team and its tasks, and unlinks its rooms. The
// tasks' announcement messages stay in their rooms.
func (s *Store) DeleteTeam(ctx context.Context, teamID string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM rooms WHERE team_id = $1 AND status = 'active'`, teamID)
		if err != nil {
			return err
		}
		rooms, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM teams WHERE id = $1`, teamID)
		if err != nil {
			return notFound(err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		for _, r := range rooms {
			if err := emitRoomTeam(ctx, tx, r); err != nil {
				return err
			}
		}
		return nil
	})
}

// AddTeamMember adds memberID to a team. Adding someone already there is not an error.
func (s *Store) AddTeamMember(ctx context.Context, teamID, memberID string) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO team_members (team_id, member_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, teamID, memberID)
	return notFound(err)
}

// RemoveTeamMember removes a member, and a person's own agents with them
// (0223). The owner cannot be removed. A lead that leaves the team is no longer its lead.
func (s *Store) RemoveTeamMember(ctx context.Context, teamID, memberID string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM team_members WHERE team_id = $1 AND member_id = $2 AND role <> 'owner'`, teamID, memberID)
		if err != nil {
			return notFound(err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if _, err := tx.Exec(ctx, `DELETE FROM team_members WHERE team_id = $1 AND role <> 'owner'
			AND member_id IN (SELECT id FROM members WHERE owner_id = $2)`, teamID, memberID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE teams SET pm_id = NULL, lull_state = '', lull_woke_at = NULL
			WHERE id = $1 AND (pm_id = $2 OR pm_id IN (SELECT id FROM members WHERE owner_id = $2))`, teamID, memberID)
		return err
	})
}

// SetRoomTeam links a room to a team, or unlinks it when teamID is "".
func (s *Store) SetRoomTeam(ctx context.Context, roomID, teamID string) error {
	return s.tx(ctx, func(tx pgx.Tx) error { return setRoomTeam(ctx, tx, roomID, teamID) })
}

func setRoomTeam(ctx context.Context, tx pgx.Tx, roomID, teamID string) error {
	tag, err := tx.Exec(ctx, `UPDATE rooms SET team_id = NULLIF($2, '')::uuid, updated_at = now() WHERE id = $1 AND status = 'active'`, roomID, teamID)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return emitRoomTeam(ctx, tx, roomID)
}

// emitRoomTeam tells the room's open pages that its team changed.
func emitRoomTeam(ctx context.Context, tx pgx.Tx, roomID string) error {
	var slug, name, topic string
	var team *string
	if err := tx.QueryRow(ctx, `SELECT r.slug, r.name, r.topic, (SELECT slug FROM teams WHERE id = r.team_id) FROM rooms r WHERE r.id = $1`, roomID).
		Scan(&slug, &name, &topic, &team); err != nil {
		return notFound(err)
	}
	_, err := emit(ctx, tx, roomID, "", "room.updated", map[string]any{"room": slug, "name": name, "topic": topic, "team": team})
	return err
}
