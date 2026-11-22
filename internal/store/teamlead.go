package store

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Who can be a team's lead (0063). The server wakes the lead on the team
// owner's behalf (lull, idle and run-end checks), and the lead hands out
// tasks, opens work rooms and sets the team instruction, so a lead is an
// active agent on the team that the owner can wake and that holds both
// LeadScopes.

// LeadScopes are the scopes a team's lead needs on its run tokens.
var LeadScopes = []string{"teams:manage", "teams:instruct"}

// Lead warnings: why a team's lead can't do the job ("" when it can).
// They are lead_warning in the API; the deprecated pm_warning carries
// the values from before 0069 (PMWarningValue).
const (
	LeadWarnNoLead        = "no_lead"
	LeadWarnMissingScopes = "lead_missing_scopes"
	LeadWarnInactive      = "lead_inactive"
)

// PMWarningValue is a lead warning under its name before 0069 (no_pm,
// pm_missing_scopes, pm_inactive), for the deprecated pm_warning.
func PMWarningValue(w string) string {
	switch w {
	case LeadWarnNoLead:
		return "no_pm"
	case LeadWarnMissingScopes:
		return "pm_missing_scopes"
	case LeadWarnInactive:
		return "pm_inactive"
	}
	return w
}

// LeadWarningValue reads a warning by either name as a lead warning: the
// inverse of PMWarningValue (cookies that dismissed a warning before 0069
// hold the old names).
func LeadWarningValue(w string) string {
	switch w {
	case "no_pm":
		return LeadWarnNoLead
	case "pm_missing_scopes":
		return LeadWarnMissingScopes
	case "pm_inactive":
		return LeadWarnInactive
	}
	return w
}

// LeadCandidate is an agent on a team, with what stops it from being the
// team's lead.
type LeadCandidate struct {
	ID, Handle, Name, OwnerID string
	// Active: the agent's account is active.
	Active bool
	// CanWake: the team's owner can wake it (their own agent, or one whose
	// mention policy lets anyone in the room).
	CanWake bool
	// Missing are the LeadScopes it lacks.
	Missing []string
}

// Eligible reports whether the agent can be the team's lead.
func (c LeadCandidate) Eligible() bool { return c.Active && c.CanWake && len(c.Missing) == 0 }

// Reason says why the agent can't be the lead ("" when it can).
func (c LeadCandidate) Reason() string {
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

// MissingLeadScopes lists the LeadScopes that scopes lacks.
func MissingLeadScopes(scopes []string) []string {
	var out []string
	for _, s := range LeadScopes {
		if !slices.Contains(scopes, s) {
			out = append(out, s)
		}
	}
	return out
}

// TeamLeadCandidates lists the agents on a team, by name, with whether each
// can be its lead.
func (s *Store) TeamLeadCandidates(ctx context.Context, teamID string) ([]LeadCandidate, error) {
	rows, err := s.Pool.Query(ctx, `SELECT m.id, m.handle, m.name, COALESCE(m.owner_id::text, ''), m.status = 'active',
			COALESCE(g.scopes, '{}'), COALESCE(g.mention_policy, ''), t.owner_id
		FROM team_members tm JOIN members m ON m.id = tm.member_id JOIN teams t ON t.id = tm.team_id
		LEFT JOIN agents g ON g.member_id = m.id
		WHERE tm.team_id = $1 AND m.kind = 'agent'
		ORDER BY lower(m.name), m.handle`, teamID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (LeadCandidate, error) {
		var c LeadCandidate
		var scopes []string
		var policy, teamOwner string
		err := r.Scan(&c.ID, &c.Handle, &c.Name, &c.OwnerID, &c.Active, &scopes, &policy, &teamOwner)
		c.CanWake = c.OwnerID == teamOwner || policy == "room"
		c.Missing = MissingLeadScopes(scopes)
		return c, err
	})
}

// LeadWarning says what is wrong with team t's lead, given its candidates: ""
// (nothing), LeadWarnNoLead, LeadWarnInactive (gone from the team, not active,
// or the owner can't wake it) or LeadWarnMissingScopes.
func LeadWarning(t Team, cands []LeadCandidate) string {
	if t.LeadID == nil {
		return LeadWarnNoLead
	}
	for _, c := range cands {
		if c.ID != *t.LeadID {
			continue
		}
		switch {
		case !c.Active || !c.CanWake:
			return LeadWarnInactive
		case len(c.Missing) > 0:
			return LeadWarnMissingScopes
		}
		return ""
	}
	return LeadWarnInactive
}

// TeamLeadWarning is LeadWarning for team t, with its candidates.
func (s *Store) TeamLeadWarning(ctx context.Context, t Team) (string, []LeadCandidate, error) {
	cands, err := s.TeamLeadCandidates(ctx, t.ID)
	if err != nil {
		return "", nil, err
	}
	return LeadWarning(t, cands), cands, nil
}
