package api

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// RosterRequest is the body of POST /api/v1/teams/{team}/roster.
type RosterRequest struct {
	// Prefix starts every handle (<prefix>-lead, <prefix>-coder-1, …);
	// default the team's slug, cut to 12 characters.
	Prefix string `json:"prefix"`
	// Coders: 1 to 4, default 2.
	Coders int `json:"coders"`
	// Planner: include the planner (default true).
	Planner *bool `json:"planner"`
	// Runtimes overrides a role's runtime, model or effort, by role (lead,
	// planner, coder, reviewer; pm is lead's name before 0069).
	Runtimes map[string]struct {
		Runtime string `json:"runtime"`
		Model   string `json:"model"`
		Effort  string `json:"effort"`
	} `json:"runtimes"`
}

// RosterOptions checks a roster request and turns it into store options;
// msg is why it was refused ("" when fine).
func RosterOptions(in RosterRequest, teamSlug string) (store.RosterOptions, string) {
	o := store.RosterOptions{Prefix: in.Prefix, Coders: in.Coders, NoPlanner: in.Planner != nil && !*in.Planner,
		Overrides: map[string]store.RosterRole{}}
	if o.Prefix == "" {
		o.Prefix = strings.Trim(teamSlug, "-")
		if len(o.Prefix) > 12 {
			o.Prefix = strings.Trim(o.Prefix[:12], "-")
		}
	}
	for role, ov := range in.Runtimes {
		if role == "pm" {
			role = "lead" // its name before 0069
		}
		if !slices.ContainsFunc(store.Roster, func(r store.RosterRole) bool { return r.Key == role }) {
			return o, "runtimes: unknown role " + role + " (lead, planner, coder or reviewer)"
		}
		if ov.Runtime != "" {
			if _, ok := runtimeByID(ov.Runtime); !ok {
				return o, "runtimes: unknown runtime " + ov.Runtime
			}
		}
		o.Overrides[role] = store.RosterRole{Runtime: ov.Runtime, Model: ov.Model, Effort: ov.Effort}
	}
	for _, s := range authz.DefaultAgentScopes {
		o.AgentScopes = append(o.AgentScopes, string(s))
	}
	if _, _, err := store.RosterPlan(o); err != nil {
		return o, err.Error()
	}
	return o, ""
}

// createRoster makes the recommended roster on a team (owner only, a
// person): the agents, owned by the caller, on the team and in its rooms,
// with the lead set, duties set and the pipeline on.
func (a *API) createRoster(w http.ResponseWriter, r *http.Request) {
	t, ok := a.team(w, r, r.PathValue("team"))
	if !ok || !teamOwnerOnly(w, t) {
		return
	}
	p := principal(r)
	if p.IsAgent() {
		writeErr(w, http.StatusForbidden, "forbidden", "only a person creates a team's roster")
		return
	}
	var in RosterRequest
	if !decode(w, r, &in) {
		return
	}
	o, msg := RosterOptions(in, t.Slug)
	if msg != "" {
		bad(w, msg)
		return
	}
	agents, err := a.st.CreateRoster(r.Context(), t.ID, p.Person(), o)
	if errors.Is(err, store.ErrConflict) {
		writeErr(w, http.StatusConflict, "conflict", strings.TrimPrefix(err.Error(), store.ErrConflict.Error()+": "))
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	for _, ag := range agents {
		a.audit(r, "agent.create", "", ag.Handle)
	}
	a.audit(r, "team.roster", "", t.Slug)
	t, _ = a.st.TeamFor(r.Context(), t.ID, p.MemberID)
	writeJSON(w, http.StatusCreated, map[string]any{"team": t, "agents": agents, "duties": a.teamDuties(r.Context(), t.ID)})
}
