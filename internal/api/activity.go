package api

import (
	"errors"
	"net/http"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// agentActivity serves GET /api/v1/agents/activity (0038): for each agent
// the caller can see, whether it is running, queued (and why) or idle, and
// how full the caller's runners are. Someone else's shared agent shows only
// busy or idle.
func (a *API) agentActivity(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	as, err := a.st.ListAgents(r.Context(), p.Person(), false, false)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	visible := make([]store.Agent, 0, len(as))
	for _, ag := range as {
		if !a.cfg.AllowSharedAgents && ag.Owner.ID != p.Person() {
			continue // someone else's shared agent, with sharing off
		}
		visible = append(visible, a.view(ag))
	}
	act, err := a.st.AgentActivity(r.Context(), p.Person(), visible)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	// The owner's full-access warnings (0107).
	wr := a.warner(r.Context(), p)
	byID := map[string]store.Agent{}
	for _, ag := range visible {
		byID[ag.ID] = ag
	}
	for i := range act.Agents {
		if ag, ok := byID[act.Agents[i].ID]; ok {
			act.Agents[i].Warnings = wr.of(ag)
		}
	}
	writeJSON(w, http.StatusOK, act)
}

// cancelRun serves POST /api/v1/runs/{id}/cancel: the agent's owner (or
// another of the owner's agents with agents:manage), or the room's owner
// (a person, with rooms:manage or agents:manage), stops a queued or
// running run.
func (a *API) cancelRun(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	id := r.PathValue("id")
	exists, isAgentOwner, isRoomOwner := a.st.RunCancelAccess(r.Context(), id, p.Person())
	if !exists {
		notFound(w)
		return
	}
	switch {
	case isAgentOwner:
		if !p.Has(authz.AgentsManage) {
			missingScope(w, authz.AgentsManage)
			return
		}
	case isRoomOwner && !p.IsAgent():
		if !p.Has(authz.RoomsManage) && !p.Has(authz.AgentsManage) {
			missingScope(w, authz.RoomsManage)
			return
		}
	default:
		notFound(w)
		return
	}
	who := "@" + p.Handle
	if p.IsAgent() {
		who = "@" + p.Handle + " for its owner"
	}
	run, err := a.st.CancelRun(r.Context(), id, p.MemberID, "cancelled by "+who)
	if errors.Is(err, store.ErrConflict) {
		writeErr(w, http.StatusConflict, "conflict", "this run has already finished")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "agent.run_cancel", run.RoomID, run.AgentHandle)
	writeJSON(w, http.StatusOK, map[string]any{"run": run})
}
