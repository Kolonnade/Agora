package api

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/Kolonnade/Agora/internal/agentrisk"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// Full-access warnings (0107): Agora detects a full-access agent that
// others can direct, or that runs on a model below Opus level, and says so
// to its owner wherever the agent is shown. Nothing is enforced. Each
// warning carries its fixes (a PATCH body) and can be dismissed for 7
// days, per person, agent and warning.

// warner computes warnings for one viewer, loading what it needs once.
type warner struct {
	a      *API
	ctx    context.Context
	person string
	now    time.Time

	dismissed map[string]map[string]agentrisk.Dismissal
	models    map[string][]string // runtime → models the person's runners offer
	loaded    bool
}

func (a *API) warner(ctx context.Context, p *authz.Principal) *warner {
	return &warner{a: a, ctx: ctx, person: p.Person(), now: time.Now()}
}

func (w *warner) load() {
	if w.loaded {
		return
	}
	w.loaded = true
	d, err := w.a.st.AgentWarningDismissals(w.ctx, w.person)
	if err != nil {
		w.a.log.Warn("warning dismissals", "err", err)
	}
	w.dismissed = d
	w.models = map[string][]string{}
	if rts, _, err := w.a.runtimesFor(w.ctx, w.person); err == nil {
		for _, rt := range rts {
			w.models[rt.ID] = rt.Models
		}
	}
}

// of returns ag's warnings for the viewer, dismissed ones marked; nil for
// an agent the viewer doesn't own or that hasn't full access.
func (w *warner) of(ag store.Agent) []agentrisk.Warning {
	if ag.Owner.ID != w.person || ag.Access != "full" || ag.DeletedAt != nil {
		return nil
	}
	w.load()
	ws := agentrisk.Check(riskAgent(ag), agentrisk.Suggest(ag.Runtime, w.models[ag.Runtime]))
	return agentrisk.Apply(ws, w.dismissed[ag.ID], w.now)
}

func (w *warner) set(ag store.Agent) store.Agent {
	ag.Warnings = w.of(ag)
	return ag
}

func riskAgent(ag store.Agent) agentrisk.Agent {
	return agentrisk.Agent{Access: ag.Access, MentionPolicy: ag.MentionPolicy, Runtime: ag.Runtime, Model: ag.Model}
}

// withWarnings is ag with its warnings for the caller.
func (a *API) withWarnings(r *http.Request, ag store.Agent) store.Agent {
	return a.warner(r.Context(), principal(r)).set(ag)
}

// dismissAgentWarning serves POST /api/v1/agents/{agent}/warnings/{kind}/dismiss:
// the owner hides one warning on one agent for 7 days, for themselves. It
// comes back sooner if the setup gets riskier. People only: an agent can't
// dismiss its owner's warnings.
func (a *API) dismissAgentWarning(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	ag, ok := a.managedAgent(w, r)
	if !ok {
		return
	}
	if p.IsAgent() {
		writeErr(w, http.StatusForbidden, "people_only", "only the agent's owner can dismiss its warnings, not an agent")
		return
	}
	if ag.Owner.ID != p.Person() {
		writeErr(w, http.StatusForbidden, "forbidden", "only the agent's owner can dismiss its warnings")
		return
	}
	kind := r.PathValue("kind")
	if !slices.Contains(agentrisk.Kinds, kind) {
		bad(w, "warning must be one of others_can_wake, small_model")
		return
	}
	cur, found := agentrisk.Find(a.warner(r.Context(), p).of(ag), kind)
	if !found {
		writeErr(w, http.StatusConflict, "no_warning", "@"+ag.Handle+" has no "+kind+" warning now")
		return
	}
	until := time.Now().Add(agentrisk.DismissFor)
	if err := a.st.DismissAgentWarning(r.Context(), p.Person(), ag.ID, kind, cur.Level, until); err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "agent.warning_dismiss", "", ag.Handle+" "+kind)
	writeJSON(w, http.StatusOK, map[string]any{"agent": a.withWarnings(r, ag)})
}
