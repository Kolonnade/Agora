package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// A guided start for new people (0106): the starter room made when they
// finish Welcome, the setup agent that builds their teams, and how far
// along they are.

// Onboarding stages, in order. A person moves on as they do each step,
// whichever way they do it.
const (
	// StageConnect: no runner yet, so no agent can answer.
	StageConnect = "connect_computer"
	// StageSetupAgent: a runner, but no setup agent and no team.
	StageSetupAgent = "setup_agent"
	// StageBuildTeam: the setup agent is there; no team yet.
	StageBuildTeam = "build_team"
	// StageDone: on a team, with a runner.
	StageDone = "done"
)

// Onboarding is how far a person is with getting started.
type Onboarding struct {
	Stage string `json:"stage"`
	// GettingStarted: no runner, no agents and no rooms of their own
	// besides the starter room.
	GettingStarted bool `json:"getting_started"`
	Runners        int  `json:"runners"`
	RunnersOnline  int  `json:"runners_online"`
	// Agents counts their active agents.
	Agents int `json:"agents"`
	// Rooms counts the active rooms they own, not the starter room.
	Rooms int `json:"rooms"`
	Teams int `json:"teams"`
	// StarterRoom is the starter room's slug, while it is active.
	StarterRoom *string `json:"starter_room"`
	// SetupAgent is the setup agent's handle, while it is active.
	SetupAgent *string `json:"setup_agent"`
}

// OnboardingOf reports how far person is with getting started.
func (s *Store) OnboardingOf(ctx context.Context, person string) (Onboarding, error) {
	var o Onboarding
	err := s.Pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM runners u JOIN api_keys k ON k.id = u.key_id AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now())
			WHERE u.member_id = m.id AND u.remove_requested_at IS NULL),
		(SELECT count(*) FROM runners u JOIN api_keys k ON k.id = u.key_id AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now())
			WHERE u.member_id = m.id AND u.remove_requested_at IS NULL AND u.seen_at > now() - make_interval(secs => $2)),
		(SELECT count(*) FROM members a WHERE a.owner_id = m.id AND a.kind = 'agent' AND a.status = 'active' AND a.deleted_at IS NULL),
		(SELECT count(*) FROM rooms r WHERE r.owner_id = m.id AND r.status = 'active' AND r.id IS DISTINCT FROM m.starter_room_id),
		(SELECT count(*) FROM team_members tm WHERE tm.member_id = m.id),
		(SELECT r.slug FROM rooms r WHERE r.id = m.starter_room_id AND r.status = 'active'),
		(SELECT a.handle FROM members a WHERE a.id = m.setup_agent_id AND a.status = 'active' AND a.deleted_at IS NULL)
		FROM members m WHERE m.id = $1`, person, RunnerFresh.Seconds()).
		Scan(&o.Runners, &o.RunnersOnline, &o.Agents, &o.Rooms, &o.Teams, &o.StarterRoom, &o.SetupAgent)
	if err != nil {
		return o, notFound(err)
	}
	o.GettingStarted = o.Runners == 0 && o.Agents == 0 && o.Rooms == 0
	switch {
	case o.Runners == 0:
		o.Stage = StageConnect
	case o.Teams > 0:
		o.Stage = StageDone
	case o.SetupAgent == nil:
		o.Stage = StageSetupAgent
	default:
		o.Stage = StageBuildTeam
	}
	return o, nil
}

// StarterRoomOf returns the id of person's starter room, or "" when they
// have none (or it was deleted).
func (s *Store) StarterRoomOf(ctx context.Context, person string) (string, error) {
	var id *string
	err := s.Pool.QueryRow(ctx, `SELECT r.id FROM members m LEFT JOIN rooms r ON r.id = m.starter_room_id AND r.status = 'active'
		WHERE m.id = $1`, person).Scan(&id)
	if err != nil {
		return "", notFound(err)
	}
	if id == nil {
		return "", nil
	}
	return *id, nil
}

// SetStarterRoom records roomID as person's starter room and pins notes
// in it, oldest first, without announcing them.
func (s *Store) SetStarterRoom(ctx context.Context, person, roomID string, notes []string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		for _, n := range notes {
			if _, err := tx.Exec(ctx, `INSERT INTO pins (room_id, body, created_by, created_at, updated_at)
				VALUES ($1, $2, $3, clock_timestamp(), clock_timestamp())`, roomID, n, person); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE members SET starter_room_id = $2 WHERE id = $1 AND kind = 'person'`, person, roomID)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

// SetSetupAgent records agentID as person's setup agent.
func (s *Store) SetSetupAgent(ctx context.Context, person, agentID string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE members SET setup_agent_id = $2 WHERE id = $1 AND kind = 'person'`, person, agentID)
	return err
}
