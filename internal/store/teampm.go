package store

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Who can be a team's PM (0063). The server wakes the PM on the team
// owner's behalf (lull, idle and run-end checks), and the PM hands out
// tasks, opens work rooms and sets the team instruction, so a PM is an
// active agent on the team that the owner can wake and that holds both
// PMScopes.

// PMScopes are the scopes a team's PM needs on its run tokens.
var PMScopes = []string{"teams:manage", "teams:instruct"}

// PM warnings: why a team's PM can't do the job ("" when it can).
const (
	PMWarnNoPM          = "no_pm"
	PMWarnMissingScopes = "pm_missing_scopes"
	PMWarnInactive      = "pm_inactive"
)

// PMCandidate is an agent on a team, with what stops it from being the
// team's PM.
type PMCandidate struct {
	ID, Handle, Name, OwnerID string
	// Active: the agent's account is active.
	Active bool
	// CanWake: the team's owner can wake it (their own agent, or one whose
	// mention policy lets anyone in the room).
	CanWake bool
	// Missing are the PMScopes it lacks.
	Missing []string
}

// Eligible reports whether the agent can be the team's PM.
func (c PMCandidate) Eligible() bool { return c.Active && c.CanWake && len(c.Missing) == 0 }

// Reason says why the agent can't be the PM ("" when it can).
func (c PMCandidate) Reason() string {
	var why []string
	if !c.Active {
		why = append(why, "not active")
	}
	if !c.CanWake {
		why = append(why, "answers only its owner, so the team's checks can't wake it")
	}
	if len(c.Missing) > 0 {
		why = append(why, "missing "+strings.Join(c.Missing, " and "))
	}
	return strings.Join(why, "; ")
}

// MissingPMScopes lists the PMScopes that scopes lacks.
func MissingPMScopes(scopes []string) []string {
	var out []string
	for _, s := range PMScopes {
		if !slices.Contains(scopes, s) {
			out = append(out, s)
		}
	}
	return out
}

// TeamPMCandidates lists the agents on a team, by name, with whether each
// can be its PM.
func (s *Store) TeamPMCandidates(ctx context.Context, teamID string) ([]PMCandidate, error) {
	rows, err := s.Pool.Query(ctx, `SELECT m.id, m.handle, m.name, COALESCE(m.owner_id::text, ''), m.status = 'active',
			COALESCE(g.scopes, '{}'), COALESCE(g.mention_policy, ''), t.owner_id
		FROM team_members tm JOIN members m ON m.id = tm.member_id JOIN teams t ON t.id = tm.team_id
		LEFT JOIN agents g ON g.member_id = m.id
		WHERE tm.team_id = $1 AND m.kind = 'agent'
		ORDER BY lower(m.name), m.handle`, teamID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (PMCandidate, error) {
		var c PMCandidate
		var scopes []string
		var policy, teamOwner string
		err := r.Scan(&c.ID, &c.Handle, &c.Name, &c.OwnerID, &c.Active, &scopes, &policy, &teamOwner)
		c.CanWake = c.OwnerID == teamOwner || policy == "room"
		c.Missing = MissingPMScopes(scopes)
		return c, err
	})
}

// PMWarning says what is wrong with team t's PM, given its candidates: ""
// (nothing), PMWarnNoPM, PMWarnInactive (gone from the team, not active,
// or the owner can't wake it) or PMWarnMissingScopes.
func PMWarning(t Team, cands []PMCandidate) string {
	if t.PMID == nil {
		return PMWarnNoPM
	}
	for _, c := range cands {
		if c.ID != *t.PMID {
			continue
		}
		switch {
		case !c.Active || !c.CanWake:
			return PMWarnInactive
		case len(c.Missing) > 0:
			return PMWarnMissingScopes
		}
		return ""
	}
	return PMWarnInactive
}

// TeamPMWarning is PMWarning for team t, with its candidates.
func (s *Store) TeamPMWarning(ctx context.Context, t Team) (string, []PMCandidate, error) {
	cands, err := s.TeamPMCandidates(ctx, t.ID)
	if err != nil {
		return "", nil, err
	}
	return PMWarning(t, cands), cands, nil
}
