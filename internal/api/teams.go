package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// --- teams ---
//
// A team's members (people and agents) see and work its tasks; nobody else
// does. A key limited to some rooms sees only the teams linked to those
// rooms, so a room allowlist narrows tasks the same way it narrows rooms.

// visibleTeams is every team id whose tasks the caller may see.
func (a *API) visibleTeams(ctx context.Context, p *authz.Principal) ([]string, error) {
	ids, err := a.st.TeamIDsFor(ctx, p.MemberID)
	if err != nil {
		return nil, err
	}
	if !p.IsKey() || p.RoomIDs == nil {
		return ids, nil
	}
	linked, err := a.st.TeamIDsOfRooms(ctx, p.RoomIDs)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, id := range ids {
		if linked[id] {
			out = append(out, id)
		}
	}
	return out, nil
}

// allowsTeam reports whether the caller may see teamID's tasks.
func (a *API) allowsTeam(ctx context.Context, p *authz.Principal, teamID string) (bool, error) {
	in, err := a.st.IsTeamMember(ctx, teamID, p.MemberID)
	if err != nil || !in {
		return false, err
	}
	if !p.IsKey() || p.RoomIDs == nil {
		return true, nil
	}
	linked, err := a.st.TeamIDsOfRooms(ctx, p.RoomIDs)
	return linked[teamID], err
}

// team loads a team the caller belongs to, by slug or id, honoring the key's
// room allowlist. Every refusal is the same 404.
func (a *API) team(w http.ResponseWriter, r *http.Request, ref string) (store.Team, bool) {
	p := principal(r)
	t, err := a.st.TeamFor(r.Context(), ref, p.MemberID)
	if err == nil {
		var ok bool
		if ok, err = a.allowsTeam(r.Context(), p, t.ID); err == nil && !ok {
			err = store.ErrNotFound
		}
	}
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			a.fail(w, r, err)
			return t, false
		}
		notFound(w)
		return t, false
	}
	return t, true
}

func teamOwnerOnly(w http.ResponseWriter, t store.Team) bool {
	if t.Role != "owner" {
		writeErr(w, http.StatusForbidden, "owner_only", "only the team's owner can do this")
		return false
	}
	return true
}

func (a *API) listTeams(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	teams, err := a.st.TeamsFor(r.Context(), p.MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	ids, err := a.visibleTeams(r.Context(), p)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	ok := map[string]bool{}
	for _, id := range ids {
		ok[id] = true
	}
	out := []store.Team{}
	for _, t := range teams {
		if ok[t.ID] {
			out = append(out, t)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"teams": out})
}

func (a *API) createTeam(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
		Room string `json:"room"`
	}
	if !decode(w, r, &in) {
		return
	}
	p := principal(r)
	if p.IsKey() && p.RoomIDs != nil {
		writeErr(w, http.StatusForbidden, "forbidden", "a key limited to particular rooms cannot create teams")
		return
	}
	roomID := ""
	if in.Room != "" {
		rm, ok := a.roomByID(w, r, in.Room)
		if !ok || !ownerOnly(w, rm) || refuseRetired(w, rm) {
			return
		}
		if rm.Team != nil {
			writeErr(w, http.StatusConflict, "conflict", "this room is already linked to team "+*rm.Team+"; unlink it first")
			return
		}
		roomID = rm.ID
		if strings.TrimSpace(in.Name) == "" {
			in.Name = rm.Name
		}
	}
	if !validName(in.Name, 80) {
		bad(w, "name is required, up to 80 characters, one line")
		return
	}
	// A hosted agent's team belongs to its owner (0106, as rooms do).
	t, err := a.st.CreateTeamAs(r.Context(), p.Person(), p.MemberID, strings.TrimSpace(in.Name), roomID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "team.create", roomID, t.Slug)
	writeJSON(w, http.StatusCreated, map[string]any{"team": t})
}

func (a *API) getTeam(w http.ResponseWriter, r *http.Request) {
	t, ok := a.team(w, r, r.PathValue("team"))
	if !ok {
		return
	}
	ms, err := a.st.TeamMembers(r.Context(), t.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	for i := range ms {
		if !seesEmail(r, t.Role, ms[i].ID) {
			ms[i].Email = ""
		}
	}
	a.teamInstruction(r.Context(), &t)
	out := map[string]any{"team": t, "members": ms, "duties": a.teamDuties(r.Context(), t.ID)}
	a.addLeadWarning(r.Context(), t, out)
	writeJSON(w, http.StatusOK, out)
}

func (a *API) updateTeam(w http.ResponseWriter, r *http.Request) {
	t, ok := a.team(w, r, r.PathValue("team"))
	if !ok || !teamOwnerOnly(w, t) {
		return
	}
	var in struct {
		Name *string `json:"name"`
		// Lead is an agent's handle; "" clears it. PM is its name before
		// 0069, still accepted; sent together they must agree.
		Lead        *string `json:"lead"`
		PM          *string `json:"pm"`
		LullMinutes *int    `json:"lull_minutes"`
		IdleMinutes *int    `json:"idle_minutes"`
		// MaxContinues and RunEndMinutes tune run ends (0060): automatic
		// continues in a row on a task before the lead is woken instead, and
		// how soon a task left unfinished is checked.
		MaxContinues  *int `json:"max_continues"`
		RunEndMinutes *int `json:"run_end_minutes"`
		// RetireAfterDays: retire a work room once its tasks are all done
		// or cancelled and it has been quiet this many days (0 is off).
		RetireAfterDays *int `json:"retire_after_days"`
		// Context limits (0025): a number sets it, null puts back the
		// server's default, absent leaves it.
		ContextDays     json.RawMessage `json:"context_days"`
		ContextMessages json.RawMessage `json:"context_messages"`
		// Pipeline turns the status-driven pipeline on or off; Duties
		// sets members' pipeline duties by handle (0018).
		Pipeline *bool             `json:"pipeline"`
		Duties   map[string]string `json:"duties"`
		// Instructors allows (true) or disallows (false) people on the
		// team to set its instruction, by handle (0048).
		Instructors map[string]bool `json:"instructors"`
	}
	if !decode(w, r, &in) {
		return
	}
	cDays, cMsgs := t.ContextDays, t.ContextMessages
	var okDays, okMsgs bool
	if cDays, okDays = nullableInt(in.ContextDays, cDays, 0, 365); !okDays {
		bad(w, "context_days must be 0 (no age limit) to 365, or null for the server's default")
		return
	}
	if cMsgs, okMsgs = nullableInt(in.ContextMessages, cMsgs, 1, 200); !okMsgs {
		bad(w, "context_messages must be 1 to 200, or null for the server's default")
		return
	}
	if in.LullMinutes != nil && (*in.LullMinutes < 0 || *in.LullMinutes > 1440) {
		bad(w, "lull_minutes must be 0 (off) to 1440")
		return
	}
	if in.IdleMinutes != nil && (*in.IdleMinutes < 0 || *in.IdleMinutes > 1440) {
		bad(w, "idle_minutes must be 0 (off) to 1440")
		return
	}
	if in.MaxContinues != nil && (*in.MaxContinues < 0 || *in.MaxContinues > 50) {
		bad(w, "max_continues must be 0 (no automatic continues) to 50")
		return
	}
	if in.RunEndMinutes != nil && (*in.RunEndMinutes < 0 || *in.RunEndMinutes > 1440) {
		bad(w, "run_end_minutes must be 0 (off: the idle minutes apply) to 1440")
		return
	}
	if in.RetireAfterDays != nil && (*in.RetireAfterDays < 0 || *in.RetireAfterDays > 365) {
		bad(w, "retire_after_days must be 0 (off) to 365")
		return
	}
	if in.PM != nil {
		if in.Lead != nil && !sameHandle(*in.Lead, *in.PM) {
			writeErr(w, http.StatusBadRequest, "lead_conflict", "lead and pm (its old name) name different agents; send lead alone")
			return
		}
		in.Lead = in.PM
	}
	leadID := ""
	if in.Lead != nil && strings.TrimSpace(*in.Lead) != "" {
		var ok bool
		if leadID, ok = a.teamLead(w, r, t, strings.TrimSpace(*in.Lead)); !ok {
			return
		}
	}
	if in.Name != nil {
		if !validName(*in.Name, 80) {
			bad(w, "name is required, up to 80 characters, one line")
			return
		}
		if err := a.st.UpdateTeam(r.Context(), t.ID, strings.TrimSpace(*in.Name)); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	if in.Lead != nil {
		if err := a.st.SetTeamLead(r.Context(), t.ID, leadID); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	if in.LullMinutes != nil {
		if err := a.st.SetTeamLull(r.Context(), t.ID, *in.LullMinutes); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	if in.IdleMinutes != nil {
		if err := a.st.SetTeamIdle(r.Context(), t.ID, *in.IdleMinutes); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	if in.MaxContinues != nil || in.RunEndMinutes != nil {
		if err := a.st.SetTeamRunEnd(r.Context(), t.ID, in.MaxContinues, in.RunEndMinutes); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	if in.RetireAfterDays != nil {
		if err := a.st.SetTeamRetire(r.Context(), t.ID, *in.RetireAfterDays); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	if in.ContextDays != nil || in.ContextMessages != nil {
		if err := a.st.SetTeamContext(r.Context(), t.ID, cDays, cMsgs); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	if (in.Pipeline != nil || len(in.Duties) > 0) && !a.setTeamPipeline(w, r, t, in.Pipeline, in.Duties) {
		return
	}
	if len(in.Instructors) > 0 {
		allow := map[string]bool{}
		for h, ok := range in.Instructors {
			allow[strings.TrimPrefix(strings.TrimSpace(h), "@")] = ok
		}
		if err := a.st.SetTeamInstructors(r.Context(), t.ID, allow); err != nil {
			switch {
			case errors.Is(err, store.ErrNotFound):
				bad(w, "instructors must be handles of people on team "+t.Slug)
			case errors.Is(err, store.ErrConflict):
				bad(w, "instructors are people; an agent sets the instruction as the team's lead, or with the teams:instruct scope from its owner")
			default:
				a.fail(w, r, err)
			}
			return
		}
	}
	a.audit(r, "team.update", "", t.Slug)
	t, _ = a.st.TeamFor(r.Context(), t.ID, principal(r).MemberID)
	a.teamInstruction(r.Context(), &t)
	out := map[string]any{"team": t, "duties": a.teamDuties(r.Context(), t.ID)}
	a.addLeadWarning(r.Context(), t, out)
	writeJSON(w, http.StatusOK, out)
}

func (a *API) deleteTeam(w http.ResponseWriter, r *http.Request) {
	t, ok := a.team(w, r, r.PathValue("team"))
	if !ok || !teamOwnerOnly(w, t) {
		return
	}
	if r.URL.Query().Get("confirm") != t.Slug {
		bad(w, "add ?confirm=<team slug> to delete this team and all of its tasks")
		return
	}
	if err := a.st.DeleteTeam(r.Context(), t.ID); err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "team.delete", "", t.Slug)
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) addTeamMember(w http.ResponseWriter, r *http.Request) {
	t, ok := a.team(w, r, r.PathValue("team"))
	if !ok {
		return
	}
	var in struct {
		Member string `json:"member"` // handle or email
	}
	if !decode(w, r, &in) {
		return
	}
	m, err := a.st.MemberByHandleOrEmail(r.Context(), in.Member)
	if err != nil || m.Status != "active" {
		writeErr(w, http.StatusNotFound, "not_found", "no member with that handle or email; they need to sign in once")
		return
	}
	// As with rooms: the owner adds anyone; any member may add their own
	// agents, and the owner may add shared agents too.
	if m.Kind == "agent" {
		p := principal(r)
		ag, err := a.st.AgentByRef(r.Context(), m.ID)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		if ag.ID == p.MemberID {
			writeErr(w, http.StatusForbidden, "forbidden", "an agent cannot add itself to teams")
			return
		}
		if ag.Owner.ID != p.Person() && !(a.cfg.AllowSharedAgents && t.Role == "owner" && ag.Shared) {
			writeErr(w, http.StatusForbidden, "forbidden", "you can add only your own agents to a team")
			return
		}
	} else if !teamOwnerOnly(w, t) {
		return
	}
	if err := a.st.AddTeamMember(r.Context(), t.ID, m.ID); err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "team.member.add", "", t.Slug+" "+m.Handle)
	if principal(r).IsKey() {
		m.Email = "" // as in every list of members (0226)
	}
	writeJSON(w, http.StatusOK, map[string]any{"member": m})
}

func (a *API) removeTeamMember(w http.ResponseWriter, r *http.Request) {
	t, ok := a.team(w, r, r.PathValue("team"))
	if !ok {
		return
	}
	ref := r.PathValue("member")
	m, err := a.st.MemberByHandleOrEmail(r.Context(), ref)
	if err != nil {
		m, err = a.st.MemberByID(r.Context(), ref)
	}
	if err != nil {
		notFound(w)
		return
	}
	p := principal(r)
	// The owner removes anyone; anyone may leave, or take out their own agent.
	self := m.ID == p.MemberID
	ownAgent := m.Kind == "agent" && m.OwnerID == p.Person()
	if !self && !ownAgent && !teamOwnerOnly(w, t) {
		return
	}
	if err := a.st.RemoveTeamMember(r.Context(), t.ID, m.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) && m.ID == t.OwnerID {
			writeErr(w, http.StatusConflict, "conflict", "the team's owner cannot leave it; delete the team instead")
			return
		}
		a.fail(w, r, err)
		return
	}
	a.audit(r, "team.member.remove", "", t.Slug+" "+m.Handle)
	w.WriteHeader(http.StatusNoContent)
}

// teamLead checks that ref can be team t's lead (0063): an active agent on the
// team that the team's owner can wake, because the team's checks are
// posted on the owner's behalf (the owner's own agents can; another
// person's only if they let anyone in the room wake it), holding
// teams:manage and teams:instruct. The team's current lead is kept as it is,
// so saving other settings never fails over a lead set before the scopes
// were required; GET and the team page warn about it instead.
func (a *API) teamLead(w http.ResponseWriter, r *http.Request, t store.Team, ref string) (string, bool) {
	m, err := a.st.MemberByHandleOrEmail(r.Context(), strings.TrimPrefix(ref, "@"))
	if err != nil || m.Status != "active" {
		writeErr(w, http.StatusNotFound, "not_found", "no member with that handle")
		return "", false
	}
	if m.Kind != "agent" {
		writeErr(w, http.StatusBadRequest, "not_an_agent", "the lead must be an agent")
		return "", false
	}
	if in, err := a.st.IsTeamMember(r.Context(), t.ID, m.ID); err != nil {
		a.fail(w, r, err)
		return "", false
	} else if !in {
		writeErr(w, http.StatusBadRequest, "not_on_team", "add @"+m.Handle+" to the team first")
		return "", false
	}
	if t.LeadID != nil && *t.LeadID == m.ID {
		return m.ID, true
	}
	ag, err := a.st.AgentByRef(r.Context(), m.ID)
	if err != nil {
		a.fail(w, r, err)
		return "", false
	}
	if ag.Owner.ID != t.OwnerID && ag.MentionPolicy != "room" {
		writeErr(w, http.StatusForbidden, "cannot_wake", "@"+m.Handle+" answers only its owner, so the team's lull checks could not wake it; its owner can set its mention policy to room")
		return "", false
	}
	if missing := store.MissingLeadScopes(ag.Scopes); len(missing) > 0 {
		who := "its owner"
		if ag.Owner.Handle != "" {
			who += " @" + ag.Owner.Handle
		}
		writeErr(w, http.StatusBadRequest, "missing_scopes", "@"+m.Handle+" can't be the lead without the "+strings.Join(missing, " and ")+
			" scope; "+who+" can grant it on the agent's page, /agents/"+m.Handle)
		return "", false
	}
	return m.ID, true
}

// addLeadWarning adds lead_warning to GET and PATCH /teams/{team}'s
// answer (0063, 0069): "", no_lead, lead_missing_scopes or lead_inactive;
// and, deprecated, pm_warning: the same as "", no_pm, pm_missing_scopes
// or pm_inactive.
func (a *API) addLeadWarning(ctx context.Context, t store.Team, out map[string]any) {
	warn, _, err := a.st.TeamLeadWarning(ctx, t)
	if err != nil {
		a.log.Warn("team: lead warning", "team", t.Slug, "err", err)
	}
	out["lead_warning"] = warn
	out["pm_warning"] = store.PMWarningValue(warn)
}

// sameHandle reports whether two references to a member (a handle, with
// or without its @) are the same.
func sameHandle(a, b string) bool {
	norm := func(s string) string { return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(s), "@")) }
	return norm(a) == norm(b)
}

// nullableInt reads an optional whole number from a JSON field: absent keeps
// cur, null clears it, a number in [lo, hi] sets it; ok is false for
// anything else.
func nullableInt(raw json.RawMessage, cur *int, lo, hi int) (*int, bool) {
	if raw == nil {
		return cur, true
	}
	if string(raw) == "null" {
		return nil, true
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil || n < lo || n > hi {
		return cur, false
	}
	return &n, true
}

// teamInstruction puts the team's instruction in force by the API's clock
// on t (TeamFor uses the database's).
func (a *API) teamInstruction(ctx context.Context, t *store.Team) {
	if i, err := a.st.ActiveInstruction(ctx, t.ID, a.now()); err == nil {
		t.Instruction = i
	}
}
