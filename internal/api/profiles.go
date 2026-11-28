package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/store"
)

// Agent profiles (0037): named sets of runtime, model and effort, one of
// them active. The agent's top-level runtime, model and effort are the
// active profile's. Switching (PATCH active_profile) applies from the
// agent's next run: a run already claimed keeps what it started with.

// profileInput is the body of adding or changing a profile.
type profileInput struct {
	Name    *string `json:"name"`
	Runtime *string `json:"runtime"`
	Model   *string `json:"model"`
	Effort  *string `json:"effort"`
}

// checkProfileName validates and trims a profile name.
func checkProfileName(p *string) string {
	if p == nil {
		return ""
	}
	*p = strings.TrimSpace(*p)
	if *p == "" || utf8.RuneCountInString(*p) > 40 || strings.IndexFunc(*p, unicode.IsControl) >= 0 {
		return "profile name must be 1–40 characters on one line"
	}
	return ""
}

// check validates in against runtime (the profile's current one, or the
// default for a new profile), clearing model and effort on a runtime change
// unless new ones came with it, as PATCH /agents does.
func (in *profileInput) check(runtime string) string {
	if msg := checkProfileName(in.Name); msg != "" {
		return msg
	}
	ai := agentInput{Runtime: in.Runtime, Model: in.Model, Effort: in.Effort}
	if msg := ai.check(runtime); msg != "" {
		return msg
	}
	if in.Runtime != nil && *in.Runtime != runtime {
		empty := ""
		if in.Model == nil {
			in.Model = &empty
		}
		if in.Effort == nil {
			in.Effort = &empty
		}
	}
	return ""
}

// findProfile finds one of ag's profiles by id or, ignoring case, name.
func findProfile(ag store.Agent, ref string) (store.AgentProfile, bool) {
	ref = strings.TrimSpace(ref)
	for _, p := range ag.Profiles {
		if p.ID == ref {
			return p, true
		}
	}
	for _, p := range ag.Profiles {
		if strings.EqualFold(p.Name, ref) {
			return p, true
		}
	}
	return store.AgentProfile{}, false
}

func profileNotFound(w http.ResponseWriter, ag store.Agent, ref string) {
	names := []string{}
	for _, p := range ag.Profiles {
		names = append(names, p.Name)
	}
	writeErr(w, http.StatusNotFound, "not_found", "@"+ag.Handle+" has no profile "+strconv.Quote(ref)+"; its profiles are "+strings.Join(names, ", "))
}

// auditProfile records a profile change for the caller and, when the caller
// is one of the owner's agents, in the owner's log too.
func (a *API) auditProfile(r *http.Request, ag store.Agent, action, what string) {
	a.audit(r, action, "", "@"+ag.Handle+": "+what)
	if p := principal(r); p.IsAgent() {
		a.st.Audit(r.Context(), p.OwnerID, p.KeyID, p.KeyLabel, action, "", "by @"+p.Handle+" on @"+ag.Handle+": "+what)
	}
}

// profileDesc is "B (codex, gpt-5.5, high)" for the audit log.
func profileDesc(name, runtime, model, effort string) string {
	return name + " (" + runtime + ", " + profileOr(model, "default model") + ", " + profileOr(effort, "default effort") + ")"
}

func profileOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func (a *API) writeAgent(w http.ResponseWriter, r *http.Request, id string, status int) {
	out, err := a.st.AgentByRef(r.Context(), id)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, status, map[string]any{"agent": a.withWarnings(r, a.view(out))})
}

func (a *API) addAgentProfile(w http.ResponseWriter, r *http.Request) {
	ag, ok := a.managedAgent(w, r)
	if !ok {
		return
	}
	var in profileInput
	if !decode(w, r, &in) {
		return
	}
	if in.Name == nil || in.Runtime == nil {
		bad(w, "name and runtime are required")
		return
	}
	if msg := in.check(*in.Runtime); msg != "" {
		bad(w, msg)
		return
	}
	p, err := a.st.AddAgentProfile(r.Context(), ag.ID, store.ProfilePatch{Name: in.Name, Runtime: in.Runtime, Model: in.Model, Effort: in.Effort})
	switch {
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, "conflict", "@"+ag.Handle+" already has a profile named "+*in.Name)
		return
	case errors.Is(err, store.ErrTooManyProfiles):
		bad(w, "an agent can have at most "+strconv.Itoa(store.MaxProfiles)+" profiles; remove one first")
		return
	case err != nil:
		a.fail(w, r, err)
		return
	}
	a.auditProfile(r, ag, "agent.profile.add", profileDesc(p.Name, p.Runtime, p.Model, p.Effort))
	a.writeAgent(w, r, ag.ID, http.StatusCreated)
}

func (a *API) updateAgentProfile(w http.ResponseWriter, r *http.Request) {
	ag, ok := a.managedAgent(w, r)
	if !ok {
		return
	}
	ref := r.PathValue("profile")
	cur, ok := findProfile(ag, ref)
	if !ok {
		profileNotFound(w, ag, ref)
		return
	}
	var in profileInput
	if !decode(w, r, &in) {
		return
	}
	if msg := in.check(cur.Runtime); msg != "" {
		bad(w, msg)
		return
	}
	err := a.st.UpdateAgentProfile(r.Context(), ag.ID, cur.ID, store.ProfilePatch{Name: in.Name, Runtime: in.Runtime, Model: in.Model, Effort: in.Effort})
	if errors.Is(err, store.ErrConflict) {
		writeErr(w, http.StatusConflict, "conflict", "@"+ag.Handle+" already has a profile named "+*in.Name)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	after := profileDesc(profileOr(str(in.Name, ""), cur.Name), str(in.Runtime, cur.Runtime), str(in.Model, cur.Model), str(in.Effort, cur.Effort))
	a.auditProfile(r, ag, "agent.profile.update", profileDesc(cur.Name, cur.Runtime, cur.Model, cur.Effort)+" → "+after)
	a.writeAgent(w, r, ag.ID, http.StatusOK)
}

func (a *API) deleteAgentProfile(w http.ResponseWriter, r *http.Request) {
	ag, ok := a.managedAgent(w, r)
	if !ok {
		return
	}
	ref := r.PathValue("profile")
	cur, ok := findProfile(ag, ref)
	if !ok {
		profileNotFound(w, ag, ref)
		return
	}
	err := a.st.DeleteAgentProfile(r.Context(), ag.ID, cur.ID)
	if errors.Is(err, store.ErrActiveProfile) {
		writeErr(w, http.StatusConflict, "conflict", "profile "+cur.Name+" is active; switch @"+ag.Handle+" to another profile first")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.auditProfile(r, ag, "agent.profile.delete", profileDesc(cur.Name, cur.Runtime, cur.Model, cur.Effort))
	a.writeAgent(w, r, ag.ID, http.StatusOK)
}
