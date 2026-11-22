package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Agent profiles (0037): an agent keeps several named sets of runtime, model
// and effort, and exactly one is active. agents.runtime, model and effort
// always hold the active profile's settings, so claiming runs and the
// runner-online checks read them as before. Only names and settings are
// stored here; credentials stay on the runner.

// AgentProfile is one of an agent's profiles.
type AgentProfile struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Runtime string `json:"runtime"`
	Model   string `json:"model"`
	Effort  string `json:"effort"`
	Active  bool   `json:"active"`
	// Available is whether a runner of the owner's that reports the
	// profile's runtime is online now.
	Available bool `json:"available"`
}

// FirstProfile names the profile a new agent, or one that existed before
// profiles, starts with.
const FirstProfile = "A"

// MaxProfiles is the most profiles an agent may have.
const MaxProfiles = 8

// ErrActiveProfile is the answer to deleting the active profile.
var ErrActiveProfile = errors.New("store: the active profile can't be deleted")

// ErrTooManyProfiles is the answer to adding a profile past MaxProfiles.
var ErrTooManyProfiles = errors.New("store: too many profiles")

// fillProfiles loads the agents' profiles; idx maps an agent id to its
// index in as.
func (s *Store) fillProfiles(ctx context.Context, as []Agent, idx map[string]int) error {
	ids := make([]string, len(as))
	for i, a := range as {
		ids[i] = a.ID
	}
	rows, err := s.Pool.Query(ctx, `SELECT p.agent_id::text, p.id::text, p.name, p.runtime, p.model, p.effort, `+runnerOnlineSQL("m.owner_id", "p.runtime", "pg.runner_key_id")+`
		FROM agent_profiles p JOIN members m ON m.id = p.agent_id JOIN agents pg ON pg.member_id = p.agent_id
		WHERE p.agent_id = ANY($1::uuid[]) ORDER BY p.created_at, lower(p.name)`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var aid string
		var p AgentProfile
		if err := rows.Scan(&aid, &p.ID, &p.Name, &p.Runtime, &p.Model, &p.Effort, &p.Available); err != nil {
			return err
		}
		a := &as[idx[aid]]
		p.Active = p.ID == a.ActiveProfileID
		if p.Active {
			a.ActiveProfile = p.Name
		}
		a.Profiles = append(a.Profiles, p)
	}
	return rows.Err()
}

// switchProfile makes profile id agentID's active one, copying its
// settings onto the agent. A profile of another agent is ErrNotFound.
func switchProfile(ctx context.Context, tx pgx.Tx, agentID, id string) error {
	if !isUUID(id) {
		return ErrNotFound
	}
	tag, err := tx.Exec(ctx, `UPDATE agents g SET active_profile_id = p.id, runtime = p.runtime, model = p.model, effort = p.effort, updated_at = now()
		FROM agent_profiles p WHERE g.member_id = $1 AND p.id = $2 AND p.agent_id = $1`, agentID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ProfilePatch is a new profile, or changes to one (nil fields stay).
type ProfilePatch struct {
	Name    *string
	Runtime *string
	Model   *string
	Effort  *string
}

// AddAgentProfile adds a profile to an agent. A taken name is ErrConflict.
func (s *Store) AddAgentProfile(ctx context.Context, agentID string, p ProfilePatch) (AgentProfile, error) {
	var out AgentProfile
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var n int
		// Lock the agent so two adds cannot both pass the count.
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM agent_profiles WHERE agent_id = $1) FROM agents WHERE member_id = $1 FOR UPDATE`, agentID).Scan(&n); err != nil {
			return notFound(err)
		}
		if n >= MaxProfiles {
			return ErrTooManyProfiles
		}
		err := tx.QueryRow(ctx, `INSERT INTO agent_profiles (agent_id, name, runtime, model, effort) VALUES ($1, $2, $3, COALESCE($4, ''), COALESCE($5, ''))
			RETURNING id::text, name, runtime, model, effort`, agentID, p.Name, p.Runtime, p.Model, p.Effort).
			Scan(&out.ID, &out.Name, &out.Runtime, &out.Model, &out.Effort)
		if isUnique(err) {
			return ErrConflict
		}
		return err
	})
	return out, err
}

// UpdateAgentProfile changes one of an agent's profiles. When it is the
// active one, the agent's settings follow, from its next run.
func (s *Store) UpdateAgentProfile(ctx context.Context, agentID, id string, p ProfilePatch) error {
	if !isUUID(id) {
		return ErrNotFound
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE agent_profiles SET name = COALESCE($3, name), runtime = COALESCE($4, runtime),
			model = COALESCE($5, model), effort = COALESCE($6, effort), updated_at = now() WHERE id = $2 AND agent_id = $1`,
			agentID, id, p.Name, p.Runtime, p.Model, p.Effort)
		if isUnique(err) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		_, err = tx.Exec(ctx, `UPDATE agents g SET runtime = p.runtime, model = p.model, effort = p.effort, updated_at = now()
			FROM agent_profiles p WHERE g.member_id = $1 AND p.id = $2 AND g.active_profile_id = p.id`, agentID, id)
		return err
	})
}

// DeleteAgentProfile removes one of an agent's profiles; the active one is
// ErrActiveProfile.
func (s *Store) DeleteAgentProfile(ctx context.Context, agentID, id string) error {
	if !isUUID(id) {
		return ErrNotFound
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		var active bool
		err := tx.QueryRow(ctx, `SELECT g.active_profile_id IS NOT DISTINCT FROM p.id FROM agent_profiles p JOIN agents g ON g.member_id = p.agent_id
			WHERE p.id = $2 AND p.agent_id = $1 FOR UPDATE OF g`, agentID, id).Scan(&active)
		if err != nil {
			return notFound(err)
		}
		if active {
			return ErrActiveProfile
		}
		_, err = tx.Exec(ctx, `DELETE FROM agent_profiles WHERE id = $1`, id)
		return err
	})
}
