package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/agentrisk"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/avatar"
	"github.com/Kolonnade/Agora/internal/keys"
	"github.com/Kolonnade/Agora/internal/openrouter"
	"github.com/Kolonnade/Agora/internal/store"
)

// Runtime describes one coding-agent CLI an agent can run on.
type Runtime struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Models        []string `json:"models"`
	Efforts       []string `json:"efforts"`
	ModelHint     string   `json:"model_hint"`
	DefaultModel  string   `json:"default_model"`
	DefaultEffort string   `json:"default_effort"`
	// ModelInfo details the models runners describe (OpenCode's
	// OpenRouter models: name, limits, price), 0093.
	ModelInfo []ModelInfo `json:"model_info"`
	// ModelsStale: a runner could not list this runtime's models and
	// reported the last good list.
	ModelsStale bool `json:"models_stale,omitempty"`
}

// ModelInfo is what a runner says about one model (0093).
type ModelInfo struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	Context int64  `json:"context,omitempty"`
	Output  int64  `json:"output,omitempty"`
	// Cost is US dollars per million tokens; nil when unknown.
	Cost      *ModelCost `json:"cost,omitempty"`
	Reasoning bool       `json:"reasoning,omitempty"`
	Released  string     `json:"released,omitempty"`
}

// ModelCost is a model's price in US dollars per million tokens.
type ModelCost struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
}

// reportedRuntime is one runtime in a runner's report. Models are IDs, or
// (accepted too) objects with an id and details.
type reportedRuntime struct {
	Models      []json.RawMessage `json:"models"`
	ModelInfo   []ModelInfo       `json:"model_info"`
	ModelsStale bool              `json:"models_stale"`
}

// maxRuntimeModels caps the models merged for one runtime.
const maxRuntimeModels = 2000

// modelsOf reads a reported runtime's model IDs and details, dropping
// malformed entries.
func (rr reportedRuntime) modelsOf() ([]string, map[string]ModelInfo) {
	var ids []string
	info := map[string]ModelInfo{}
	add := func(m ModelInfo) {
		if _, ok := info[m.ID]; ok || (m.Name == "" && m.Context == 0 && m.Cost == nil) {
			return
		}
		m.Name = strings.ToValidUTF8(trunc(m.Name, 120), "")
		m.Released = trunc(m.Released, 10)
		m.Context, m.Output = max(m.Context, 0), max(m.Output, 0)
		if m.Cost != nil && (m.Cost.Input < 0 || m.Cost.Output < 0) {
			m.Cost = nil
		}
		info[m.ID] = m
	}
	for _, raw := range rr.Models {
		var m ModelInfo
		if json.Unmarshal(raw, &m.ID) != nil && json.Unmarshal(raw, &m) != nil {
			continue
		}
		if m.ID = strings.TrimSpace(m.ID); validModelID(m.ID) {
			ids = append(ids, m.ID)
			add(m)
		}
	}
	for _, m := range rr.ModelInfo {
		if m.ID = strings.TrimSpace(m.ID); validModelID(m.ID) {
			add(m)
		}
	}
	return ids, info
}

func validModelID(id string) bool {
	return id != "" && len(id) <= 120 && !strings.ContainsAny(id, " \t\r\n")
}

// Runtimes are the CLIs a runner can drive. Models listed here are
// suggestions; runners add what their machine really has.
var Runtimes = []Runtime{
	{ID: "claude", Name: "Claude Code",
		Models:    []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5", "claude-fable-5-2", "opus", "sonnet", "haiku"},
		Efforts:   []string{"low", "medium", "high", "xhigh", "max"},
		ModelHint: "Default uses Claude Code's own default model"},
	{ID: "codex", Name: "Codex",
		Efforts:   []string{"minimal", "low", "medium", "high", "xhigh"},
		ModelHint: "Default uses Codex's own default model; the list comes from the runner's Codex"},
	{ID: "opencode", Name: "OpenCode",
		Efforts:   []string{"minimal", "low", "medium", "high", "max"},
		ModelHint: "Default uses OpenCode's own default model, which without a sign-in is a free one that may train on what you write; the list comes from the runner's OpenCode: lmstudio/… models run locally in LM Studio, openrouter/… through OpenRouter (those that can call tools)"},
}

// RuntimeName is a runtime's name for people ("Claude Code").
func RuntimeName(id string) string {
	if r, ok := runtimeByID(id); ok {
		return r.Name
	}
	return id
}

func runtimeByID(id string) (Runtime, bool) {
	for _, r := range Runtimes {
		if r.ID == id {
			return r, true
		}
	}
	return Runtime{}, false
}

var handleRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,23}$`)

// validHandle checks an agent's handle. Reserved handles (store.ReservedHandles,
// shared with people's handles since 0046) would be confusing or collide
// with routes.
func validHandle(h string) bool {
	return handleRE.MatchString(h) && !store.HandleReserved(h)
}

// agentInput is the body of create and update. Pointers distinguish absent
// fields from empty ones on update.
type agentInput struct {
	Handle        *string   `json:"handle"`
	Name          *string   `json:"name"`
	Runtime       *string   `json:"runtime"`
	Model         *string   `json:"model"`
	Effort        *string   `json:"effort"`
	Role          *string   `json:"role"`
	Instructions  *string   `json:"instructions"`
	Scopes        *[]string `json:"scopes"`
	Access        *string   `json:"access"`
	MentionPolicy *string   `json:"mention_policy"`
	Shared        *bool     `json:"shared"`
	ShareSteps    *bool     `json:"share_steps"`
	MaxRunsPerDay *int      `json:"max_runs_per_day"`
	Status        *string   `json:"status"`
	// ActiveProfile switches to one of the agent's profiles, by name or id
	// (0037; PATCH only).
	ActiveProfile *string `json:"active_profile"`
	// Runner pins the agent to one of its owner's runners, by name,
	// hostname or key id; "" or "any" for any of them (0067).
	Runner *string `json:"runner"`
	// ImageModel is the OpenRouter model the agent makes images with
	// (0096): openrouter/<author>/<slug> (author/slug is taken too), or ""
	// for none.
	ImageModel *string `json:"image_model"`
}

// imageModelPrefix starts every image model ID.
const imageModelPrefix = "openrouter/"

// normImageModel trims an image model ID and adds openrouter/ to a bare
// OpenRouter ID. It reports false for an ID that isn't
// openrouter/<author>/<slug>.
func normImageModel(id string) (string, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", true
	}
	if !strings.HasPrefix(id, imageModelPrefix) {
		id = imageModelPrefix + id
	}
	return id, len(id) <= 160 && openrouter.ValidID(strings.TrimPrefix(id, imageModelPrefix))
}

// errImageModelShape is the answer to an image_model that isn't an
// OpenRouter model ID.
const errImageModelShape = "image_model must be an OpenRouter model ID, openrouter/<author>/<slug> (list_models with output image lists them), or empty for none"

// checkImageModel checks an image model against OpenRouter's catalogue:
// it must be there, with images in its output. When the catalogue can't
// be read, a well-formed ID is accepted. It returns a message for the
// caller, or "".
func (a *API) checkImageModel(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cat, _, err := a.openRouter.Models(cctx)
	if err != nil || len(cat) == 0 {
		return ""
	}
	orID := strings.TrimPrefix(id, imageModelPrefix)
	for _, m := range cat {
		if m.ID != orID {
			continue
		}
		if !m.Images() {
			return "image_model: " + id + " doesn't make images (its output is " + strings.Join(m.OutputModes, ", ") + "); list_models with output image lists the models that do"
		}
		return ""
	}
	return "image_model: " + id + " is not in OpenRouter's catalogue; list_models with output image lists the image models"
}

// policyRank orders mention policies from the narrowest: an agent may
// only narrow another agent's.
var policyRank = map[string]int{agentrisk.PolicyOwnerOnly: 0, agentrisk.PolicyOwner: 1, agentrisk.PolicyRoom: 2}

// MaxRunsPerDay is the highest daily run limit an agent may have.
const MaxRunsPerDay = 10000

// errSharingOff is the answer to shared: true when the instance does not
// allow shared agents.
const errSharingOff = "this server does not allow shared agents (ALLOW_SHARED_AGENTS is off): every agent answers only in rooms its owner adds it to"

// check validates and normalises in; it returns a message for the caller.
func (in *agentInput) check(runtime string) string {
	trim := func(p *string) {
		if p != nil {
			*p = strings.TrimSpace(*p)
		}
	}
	trim(in.Handle)
	trim(in.Name)
	trim(in.Model)
	trim(in.Effort)
	trim(in.Role)
	if in.Handle != nil {
		*in.Handle = strings.ToLower(strings.TrimPrefix(*in.Handle, "@"))
		if !validHandle(*in.Handle) {
			return "handle must be 1–24 lowercase letters, digits, - or _, starting with a letter or digit"
		}
	}
	if in.Name != nil && !validName(*in.Name, 60) {
		return "name must be 1–60 characters"
	}
	if in.Runtime != nil {
		runtime = *in.Runtime
	}
	rt, ok := runtimeByID(runtime)
	if !ok {
		return "runtime must be claude, codex or opencode"
	}
	if in.Model != nil && (len(*in.Model) > 120 || strings.ContainsAny(*in.Model, " \t\r\n\"'`$;|&<>")) {
		return "model must be a plain model name, up to 120 characters"
	}
	if in.Effort != nil && *in.Effort != "" && !slices.Contains(rt.Efforts, *in.Effort) {
		return "effort for " + rt.ID + " must be empty (default) or one of " + strings.Join(rt.Efforts, ", ")
	}
	if in.Role != nil && (utf8.RuneCountInString(*in.Role) > 120 || strings.ContainsAny(*in.Role, "\r\n")) {
		return "role is one line, up to 120 characters"
	}
	if in.Instructions != nil && len(*in.Instructions) > 20000 {
		return "instructions are limited to 20000 bytes"
	}
	if in.Scopes != nil {
		seen := []string{}
		for _, s := range *in.Scopes {
			if !authz.ValidAgentScope(s) {
				return "unknown or unsupported scope " + s
			}
			if !slices.Contains(seen, s) {
				seen = append(seen, s)
			}
		}
		*in.Scopes = seen
	}
	if in.Access != nil && !slices.Contains([]string{"chat", "workspace", "full"}, *in.Access) {
		return "access must be chat, workspace or full"
	}
	if in.MentionPolicy != nil && !slices.Contains(agentrisk.Policies, *in.MentionPolicy) {
		return "mention_policy must be owner (only you, your keys and your agents can wake it), owner_only (only messages you post yourself; no agent, not even yours) or room (anyone in the room can, and their requests spend your CLI subscription)"
	}
	if in.MaxRunsPerDay != nil && (*in.MaxRunsPerDay < 0 || *in.MaxRunsPerDay > MaxRunsPerDay) {
		return "max_runs_per_day must be 0 (unlimited) to " + strconv.Itoa(MaxRunsPerDay)
	}
	if in.Status != nil && *in.Status != "active" && *in.Status != "disabled" {
		return "status must be active or disabled"
	}
	if in.ImageModel != nil {
		id, ok := normImageModel(*in.ImageModel)
		if !ok {
			return errImageModelShape
		}
		*in.ImageModel = id
	}
	return ""
}

func str(p *string, def string) string {
	if p == nil {
		return def
	}
	return *p
}

// view is an agent as the API shows it: with sharing off, nothing is shared.
func (a *API) view(ag store.Agent) store.Agent {
	if !a.cfg.AllowSharedAgents {
		ag.Shared = false
	}
	return ag
}

func (a *API) listAgents(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	all := r.URL.Query().Get("all") != "" && p.IsAdmin && !p.IsKey()
	// ?deleted=1 includes deleted agents (0081).
	as, err := a.st.ListAgents(r.Context(), p.Person(), all, r.URL.Query().Get("deleted") != "")
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := []store.Agent{}
	for _, ag := range as {
		if !all && !a.cfg.AllowSharedAgents && ag.Owner.ID != p.Person() {
			continue // someone else's shared agent, with sharing off
		}
		out = append(out, ownerView(p, a.view(ag)))
	}
	wr := a.warner(r.Context(), p)
	for i := range out {
		out[i] = wr.set(out[i])
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": out})
}

func (a *API) createAgent(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var in agentInput
	if !decode(w, r, &in) {
		return
	}
	if in.Handle == nil || in.Runtime == nil {
		bad(w, "handle and runtime are required")
		return
	}
	if msg := in.check(*in.Runtime); msg != "" {
		bad(w, msg)
		return
	}
	if in.Status != nil {
		bad(w, "status is set with PATCH")
		return
	}
	if in.ActiveProfile != nil {
		bad(w, "a new agent starts with one profile, "+store.FirstProfile+"; add others with POST /api/v1/agents/{agent}/profiles")
		return
	}
	if !grantable(w, principal(r), in.Scopes, nil) {
		return
	}
	if in.Shared != nil && *in.Shared && !a.cfg.AllowSharedAgents {
		bad(w, errSharingOff)
		return
	}
	if p.IsAgent() && !a.agentMayCreate(w, r, &in) {
		return
	}
	if in.ImageModel != nil {
		if msg := a.checkImageModel(r.Context(), *in.ImageModel); msg != "" {
			bad(w, msg)
			return
		}
	}
	pin := ""
	if in.Runner != nil && !pinAny(*in.Runner) {
		if !mayPin(w, p, p.Person()) {
			return
		}
		u, ok := a.pinTarget(w, r, p.Person(), *in.Runner, *in.Runtime)
		if !ok {
			return
		}
		pin = u.KeyID
	}
	name := str(in.Name, "")
	if name == "" {
		name = strings.ToUpper((*in.Handle)[:1]) + (*in.Handle)[1:]
	}
	scopes := []string{}
	if in.Scopes != nil {
		scopes = *in.Scopes
	} else {
		for _, s := range authz.DefaultAgentScopes {
			scopes = append(scopes, string(s))
		}
	}
	shared := in.Shared != nil && *in.Shared
	shareSteps := in.ShareSteps != nil && *in.ShareSteps
	ag, err := a.st.CreateAgent(r.Context(), store.NewAgent{
		OwnerID: p.Person(), Handle: *in.Handle, Name: name, Runtime: *in.Runtime,
		Model: str(in.Model, ""), Effort: str(in.Effort, ""), Role: str(in.Role, ""), Instructions: str(in.Instructions, ""),
		Scopes: scopes, Access: str(in.Access, "workspace"), MentionPolicy: str(in.MentionPolicy, "owner"), Shared: shared, ShareSteps: shareSteps,
		MaxRunsPerDay: intOr(in.MaxRunsPerDay, 0), RunnerKeyID: pin, ImageModel: str(in.ImageModel, ""),
	})
	if errors.Is(err, store.ErrConflict) {
		writeErr(w, http.StatusConflict, "conflict", "the handle @"+*in.Handle+" is taken")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "agent.create", "", ag.Handle)
	writeJSON(w, http.StatusCreated, map[string]any{"agent": a.withWarnings(r, a.view(ag))})
}

// personOnlyScopes are scopes only a person may grant an agent: an agent
// with agents:manage must not hand them to itself or a sibling.
var personOnlyScopes = []authz.Scope{authz.PrefsWrite}

// grantable refuses an agent adding a person-only scope that the target
// agent (had is its current scopes; nil for a new agent) does not have.
func grantable(w http.ResponseWriter, p *authz.Principal, scopes *[]string, had []string) bool {
	if scopes == nil || !p.IsAgent() {
		return true
	}
	for _, s := range personOnlyScopes {
		if slices.Contains(*scopes, string(s)) && !slices.Contains(had, string(s)) {
			writeErr(w, http.StatusForbidden, "forbidden", "only a person can grant an agent "+string(s)+"; ask your owner")
			return false
		}
	}
	return true
}

// --- what an agent may grant ---
//
// An agent holding agents:manage acts for its owner, but it must never end
// up with more than the owner gave it, directly or through another agent.
// So, when the caller is a hosted agent (people's sessions and keys are not
// limited here):
//
//   - On its own record it may not change scopes, access, mention_policy,
//     shared, max_runs_per_day, status, instructions or role.
//   - On another of its owner's agents it may only narrow: scopes it adds
//     must be ones it holds itself, access may not rise above both the
//     agent's current level and its own, max_runs_per_day may not go up,
//     mention_policy may only become owner, shared only false, status only
//     disabled, and instructions and role stay as the owner wrote them.
//   - A new agent it creates gets no scope it lacks, no more access than
//     it has, owner mention_policy, not shared, and a run limit no higher
//     than its own.
//
// Sending a field with the value it already has is not a change. Every
// refusal is audited as agent.refused, for the agent and in its owner's
// activity log.

// accessRank orders access levels from least to most.
var accessRank = map[string]int{"chat": 0, "workspace": 1, "full": 2}

// callerAgent is the calling hosted agent's own record, with Scopes cut
// down to what both its record and its run token allow.
func (a *API) callerAgent(w http.ResponseWriter, r *http.Request) (store.Agent, bool) {
	p := principal(r)
	me, err := a.st.AgentByRef(r.Context(), p.MemberID)
	if err != nil {
		a.fail(w, r, err)
		return me, false
	}
	held := []string{}
	for _, s := range me.Scopes {
		if p.Has(authz.Scope(s)) {
			held = append(held, s)
		}
	}
	me.Scopes = held
	return me, true
}

// refuseAgent answers 403 and audits the attempt for the agent and its owner.
func (a *API) refuseAgent(w http.ResponseWriter, r *http.Request, handle, what, msg string) bool {
	p := principal(r)
	target := "@" + handle + ": " + what
	a.audit(r, "agent.refused", "", target)
	a.st.Audit(r.Context(), p.OwnerID, p.KeyID, p.KeyLabel, "agent.refused", "", "by @"+p.Handle+" on "+target)
	writeErr(w, http.StatusForbidden, "forbidden", msg+"; only a person can do that, so ask your owner")
	return false
}

// runLimitAbove reports whether limit n (0 is unlimited) allows more runs
// than limit m.
func runLimitAbove(n, m int) bool {
	return m > 0 && (n == 0 || n > m)
}

func sameScopes(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, s := range a {
		if !slices.Contains(b, s) {
			return false
		}
	}
	return true
}

// agentMayCreate applies the limits above to an agent creating an agent,
// filling in defaults that would otherwise exceed the caller.
func (a *API) agentMayCreate(w http.ResponseWriter, r *http.Request, in *agentInput) bool {
	me, ok := a.callerAgent(w, r)
	if !ok {
		return false
	}
	h := *in.Handle
	if in.Scopes == nil {
		def := []string{}
		for _, s := range authz.DefaultAgentScopes {
			if authz.Grants(me.Scopes, s) {
				def = append(def, string(s))
			}
		}
		in.Scopes = &def
	}
	for _, s := range *in.Scopes {
		if !authz.Grants(me.Scopes, authz.Scope(s)) {
			return a.refuseAgent(w, r, h, "scope "+s, "an agent can't give a new agent the scope "+s+", which it doesn't have itself")
		}
	}
	if in.Access == nil {
		acc := "workspace"
		if accessRank[me.Access] < accessRank[acc] {
			acc = me.Access
		}
		in.Access = &acc
	}
	if accessRank[*in.Access] > accessRank[me.Access] {
		return a.refuseAgent(w, r, h, "access "+*in.Access, "an agent can't give a new agent "+*in.Access+" access; it has "+me.Access+" itself")
	}
	if in.MentionPolicy != nil && *in.MentionPolicy == agentrisk.PolicyRoom {
		return a.refuseAgent(w, r, h, "mention_policy "+*in.MentionPolicy, "an agent can't create an agent that anyone in a room can wake")
	}
	if in.Shared != nil && *in.Shared {
		return a.refuseAgent(w, r, h, "shared", "an agent can't create a shared agent")
	}
	if in.ShareSteps != nil && *in.ShareSteps {
		return a.refuseAgent(w, r, h, "share_steps", "an agent can't share live run steps with the room")
	}
	if in.MaxRunsPerDay == nil && me.MaxRunsPerDay > 0 {
		n := me.MaxRunsPerDay
		in.MaxRunsPerDay = &n
	}
	if in.MaxRunsPerDay != nil && runLimitAbove(*in.MaxRunsPerDay, me.MaxRunsPerDay) {
		return a.refuseAgent(w, r, h, "max_runs_per_day "+strconv.Itoa(*in.MaxRunsPerDay),
			"an agent can't give a new agent a higher run limit than its own ("+strconv.Itoa(me.MaxRunsPerDay)+" a day)")
	}
	return true
}

// agentMayUpdate applies the limits above to an agent changing ag: itself
// or another of its owner's agents.
func (a *API) agentMayUpdate(w http.ResponseWriter, r *http.Request, ag store.Agent, in *agentInput) bool {
	scopes := in.Scopes != nil && !sameScopes(*in.Scopes, ag.Scopes)
	access := in.Access != nil && *in.Access != ag.Access
	policy := in.MentionPolicy != nil && *in.MentionPolicy != ag.MentionPolicy
	shared := in.Shared != nil && *in.Shared != ag.Shared
	shareSteps := in.ShareSteps != nil && *in.ShareSteps != ag.ShareSteps
	runs := in.MaxRunsPerDay != nil && *in.MaxRunsPerDay != ag.MaxRunsPerDay
	status := in.Status != nil && *in.Status != ag.Status
	instr := in.Instructions != nil && *in.Instructions != ag.Instructions
	role := in.Role != nil && *in.Role != ag.Role

	if ag.ID == principal(r).MemberID {
		for _, f := range []struct {
			changed bool
			name    string
		}{{scopes, "scopes"}, {access, "access"}, {policy, "mention_policy"}, {shared, "shared"}, {shareSteps, "share_steps"}, {runs, "max_runs_per_day"},
			{status, "status"}, {instr, "instructions"}, {role, "role"}} {
			if f.changed {
				return a.refuseAgent(w, r, ag.Handle, f.name, "an agent can't change its own "+f.name)
			}
		}
		return true
	}

	if instr || role {
		f := "instructions"
		if !instr {
			f = "role"
		}
		return a.refuseAgent(w, r, ag.Handle, f, "an agent can't rewrite another agent's "+f)
	}
	if scopes || access {
		me, ok := a.callerAgent(w, r)
		if !ok {
			return false
		}
		if scopes {
			for _, s := range *in.Scopes {
				if !slices.Contains(ag.Scopes, s) && !authz.Grants(me.Scopes, authz.Scope(s)) {
					return a.refuseAgent(w, r, ag.Handle, "scope "+s, "an agent can't give another agent the scope "+s+", which it doesn't have itself")
				}
			}
		}
		if access && accessRank[*in.Access] > accessRank[ag.Access] && accessRank[*in.Access] > accessRank[me.Access] {
			return a.refuseAgent(w, r, ag.Handle, "access "+*in.Access, "an agent can't give another agent "+*in.Access+" access; it has "+me.Access+" itself")
		}
	}
	if runs && runLimitAbove(*in.MaxRunsPerDay, ag.MaxRunsPerDay) {
		return a.refuseAgent(w, r, ag.Handle, "max_runs_per_day "+strconv.Itoa(*in.MaxRunsPerDay), "an agent can only lower another agent's run limit")
	}
	if policy && *in.MentionPolicy == agentrisk.PolicyRoom {
		return a.refuseAgent(w, r, ag.Handle, "mention_policy "+*in.MentionPolicy, "an agent can't let anyone in a room wake another agent")
	}
	if policy && policyRank[*in.MentionPolicy] > policyRank[ag.MentionPolicy] {
		return a.refuseAgent(w, r, ag.Handle, "mention_policy "+*in.MentionPolicy, "an agent can't let other agents wake an agent only its owner wakes (owner_only)")
	}
	if shared && *in.Shared {
		return a.refuseAgent(w, r, ag.Handle, "shared", "an agent can't share another agent")
	}
	if shareSteps && *in.ShareSteps {
		return a.refuseAgent(w, r, ag.Handle, "share_steps", "an agent can't share another agent's live run steps with the room")
	}
	if status && *in.Status != "disabled" {
		return a.refuseAgent(w, r, ag.Handle, "status "+*in.Status, "an agent can disable another agent but not turn it back on")
	}
	return true
}

func intOr(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

// agent loads an agent the caller can see: their own (or their owner's), a
// shared one, or any for the admin.
func (a *API) agent(w http.ResponseWriter, r *http.Request) (store.Agent, bool) {
	p := principal(r)
	ag, err := a.st.AgentByRef(r.Context(), r.PathValue("agent"))
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			a.fail(w, r, err)
		} else {
			notFound(w)
		}
		return ag, false
	}
	if ag.Owner.ID == p.Person() || ag.ID == p.MemberID || (a.cfg.AllowSharedAgents && ag.Shared && ag.Status == "active") || (p.IsAdmin && !p.IsKey()) {
		return ownerView(p, a.view(ag)), true
	}
	notFound(w)
	return ag, false
}

// canManage reports whether the caller may change ag: its owner, another of
// the owner's agents, or the admin in a browser.
func canManage(p *authz.Principal, ag store.Agent) bool {
	return ag.Owner.ID == p.Person() || (p.IsAdmin && !p.IsKey())
}

func (a *API) managedAgent(w http.ResponseWriter, r *http.Request) (store.Agent, bool) {
	ag, ok := a.agent(w, r)
	if !ok {
		return ag, false
	}
	if !canManage(principal(r), ag) {
		writeErr(w, http.StatusForbidden, "forbidden", "only the agent's owner can change it")
		return ag, false
	}
	return ag, true
}

func (a *API) getAgent(w http.ResponseWriter, r *http.Request) {
	ag, ok := a.agent(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agent": a.withWarnings(r, ag)})
}

func (a *API) updateAgent(w http.ResponseWriter, r *http.Request) {
	ag, ok := a.managedAgent(w, r)
	if !ok {
		return
	}
	var in agentInput
	if !decode(w, r, &in) {
		return
	}
	// Switching profiles (0037): runtime, model and effort sent with it
	// change the profile switched to.
	var switchTo *store.AgentProfile
	if in.ActiveProfile != nil {
		pf, ok := findProfile(ag, *in.ActiveProfile)
		if !ok {
			profileNotFound(w, ag, *in.ActiveProfile)
			return
		}
		if pf.ID != ag.ActiveProfileID {
			switchTo = &pf
			ag.Runtime, ag.Model, ag.Effort = pf.Runtime, pf.Model, pf.Effort
		}
	}
	if msg := in.check(ag.Runtime); msg != "" {
		bad(w, msg)
		return
	}
	if in.Shared != nil && *in.Shared && !a.cfg.AllowSharedAgents {
		bad(w, errSharingOff)
		return
	}
	if !grantable(w, principal(r), in.Scopes, ag.Scopes) {
		return
	}
	if principal(r).IsAgent() && !a.agentMayUpdate(w, r, ag, &in) {
		return
	}
	if in.ImageModel != nil && *in.ImageModel != ag.ImageModel {
		if msg := a.checkImageModel(r.Context(), *in.ImageModel); msg != "" {
			bad(w, msg)
			return
		}
	}
	// The runner it runs on (0067): checked against the runtime it will
	// have after this change.
	var pin *string
	if in.Runner != nil {
		want := ""
		if !pinAny(*in.Runner) {
			want = strings.TrimSpace(*in.Runner)
		}
		runtime := ag.Runtime
		if in.Runtime != nil {
			runtime = *in.Runtime
		}
		switch {
		case want == "" && ag.PinKeyID == "":
			// No change.
		case want == "":
			if !mayPin(w, principal(r), ag.Owner.ID) {
				return
			}
			pin = &want
		default:
			if !mayPin(w, principal(r), ag.Owner.ID) {
				return
			}
			u, ok := a.pinTarget(w, r, ag.Owner.ID, want, runtime)
			if !ok {
				return
			}
			if u.KeyID != ag.PinKeyID {
				if a.pinConflict(w, r, ag, u.KeyID, runnerName(u)) {
					return
				}
				pin = &u.KeyID
			}
		}
	}
	// A runtime change clears settings that belonged to the old runtime,
	// unless new ones came with it.
	if in.Runtime != nil && *in.Runtime != ag.Runtime {
		empty := ""
		if in.Model == nil {
			in.Model = &empty
		}
		if in.Effort == nil {
			in.Effort = &empty
		}
	}
	patch := store.AgentPatch{Name: in.Name, Handle: in.Handle, Runtime: in.Runtime, Model: in.Model, Effort: in.Effort, Role: in.Role,
		Instructions: in.Instructions, Access: in.Access, MentionPolicy: in.MentionPolicy, Shared: in.Shared, ShareSteps: in.ShareSteps, MaxRunsPerDay: in.MaxRunsPerDay,
		Status: in.Status, Runner: pin, ImageModel: in.ImageModel}
	if switchTo != nil {
		patch.ActiveProfile = &switchTo.ID
	}
	if in.Scopes != nil {
		patch.Scopes = *in.Scopes
	}
	out, err := a.st.UpdateAgent(r.Context(), ag.ID, patch)
	if errors.Is(err, store.ErrConflict) {
		writeErr(w, http.StatusConflict, "conflict", "that handle is taken")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "agent.update", "", out.Handle)
	if pin != nil {
		to := "any runner"
		if *pin != "" {
			to = out.Runner.Name
		}
		a.audit(r, "agent.runner", "", out.Handle+" → "+to)
	}
	if switchTo != nil {
		from := ag.ActiveProfile
		if from == "" {
			from = "(none)"
		}
		a.auditProfile(r, out, "agent.profile.switch", from+" → "+profileDesc(out.ActiveProfile, out.Runtime, out.Model, out.Effort))
	}
	writeJSON(w, http.StatusOK, map[string]any{"agent": a.withWarnings(r, ownerView(principal(r), a.view(out)))})
}

func (a *API) deleteAgent(w http.ResponseWriter, r *http.Request) {
	ag, ok := a.managedAgent(w, r)
	if !ok {
		return
	}
	if ag.ID == principal(r).MemberID {
		writeErr(w, http.StatusForbidden, "forbidden", "an agent cannot retire itself")
		return
	}
	if err := a.st.RetireAgent(r.Context(), ag.ID); err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "agent.retire", "", ag.Handle)
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) agentRuns(w http.ResponseWriter, r *http.Request) {
	ag, ok := a.agent(w, r)
	if !ok {
		return
	}
	if !canManage(principal(r), ag) && ag.ID != principal(r).MemberID {
		writeJSON(w, http.StatusOK, map[string]any{"runs": []store.Run{}})
		return
	}
	runs, err := a.st.RunsForAgent(r.Context(), ag.ID, int(qint(r, "limit")))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if runs == nil {
		runs = []store.Run{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (a *API) agentRuntimes(w http.ResponseWriter, r *http.Request) {
	out, runners, err := a.runtimesFor(r.Context(), principal(r).Person())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runtimes": out, "runners": runners})
}

// runtimesFor is the runtimes with the models suggested for each and those
// the owner's online runners report, and the owner's runners.
func (a *API) runtimesFor(ctx context.Context, owner string) ([]Runtime, []store.Runner, error) {
	runners, err := a.st.Runners(ctx, owner)
	if err != nil {
		return nil, nil, err
	}
	if runners == nil {
		runners = []store.Runner{}
	}
	// Merge what online runners report into the suggestions. Runners come
	// most recently seen first, so their details win.
	out := make([]Runtime, len(Runtimes))
	for i, rt := range Runtimes {
		rt.Models = slices.Clone(rt.Models)
		rt.Efforts = slices.Clone(rt.Efforts)
		rt.ModelInfo = []ModelInfo{}
		described := map[string]bool{}
		for _, u := range runners {
			if !u.Online {
				continue
			}
			var rep map[string]reportedRuntime
			if json.Unmarshal(u.Runtimes, &rep) != nil {
				continue
			}
			rr, ok := rep[rt.ID]
			if !ok {
				continue
			}
			ids, info := rr.modelsOf()
			rt.ModelsStale = rt.ModelsStale || rr.ModelsStale
			for _, m := range ids {
				if len(rt.Models) >= maxRuntimeModels {
					break
				}
				if !slices.Contains(rt.Models, m) {
					rt.Models = append(rt.Models, m)
				}
				if d, ok := info[m]; ok && !described[m] {
					described[m] = true
					rt.ModelInfo = append(rt.ModelInfo, d)
				}
			}
		}
		if rt.Models == nil {
			rt.Models = []string{}
		}
		out[i] = rt
	}
	return out, runners, nil
}

// --- avatars ---

// readAvatar reads an avatar upload: image bytes, or JSON {"asset_id"}
// naming a room file the caller can read.
func (a *API) readAvatar(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var raw []byte
	if ct == "application/json" {
		var in struct {
			AssetID string `json:"asset_id"`
		}
		if !decode(w, r, &in) {
			return nil, false
		}
		p := principal(r)
		if !p.Has(authz.AssetsRead) {
			writeErr(w, http.StatusForbidden, "missing_scope", "setting an avatar from a file needs the assets:read scope")
			return nil, false
		}
		as, err := a.st.Asset(r.Context(), in.AssetID)
		if err != nil || as.Status != "ready" {
			notFound(w)
			return nil, false
		}
		rm, ok := a.roomByID(w, r, as.RoomID)
		if !ok {
			return nil, false
		}
		if as.Size > avatar.MaxBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "avatars are limited to 8 MB")
			return nil, false
		}
		body, _, err := a.cfg.Assets.Open(r.Context(), rm.Bucket, as, "")
		if err != nil {
			notFound(w)
			return nil, false
		}
		defer body.Close()
		raw, err = io.ReadAll(io.LimitReader(body, avatar.MaxBytes+1))
		if err != nil {
			a.fail(w, r, err)
			return nil, false
		}
	} else {
		if !slices.Contains(avatar.Types, ct) {
			writeErr(w, http.StatusUnsupportedMediaType, "invalid", "send image/png, image/jpeg, image/gif or image/webp, or JSON {\"asset_id\"}")
			return nil, false
		}
		var err error
		raw, err = io.ReadAll(http.MaxBytesReader(w, r.Body, avatar.MaxBytes))
		if err != nil {
			writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "avatars are limited to 8 MB")
			return nil, false
		}
		if !a.stillAllowed(w, r) {
			return nil, false
		}
	}
	png, err := avatar.Make(raw)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, "invalid", strings.TrimPrefix(err.Error(), "avatar: "))
		return nil, false
	}
	return png, true
}

// avatarAgent loads the agent whose avatar the caller may change. The route
// needs agents:avatar (or agents:manage, which includes it). Either way the
// agent must belong to the same person as the caller (managedAgent): a
// person's key covers the agents they own, and an agent's key or run token
// covers itself and its owner's other agents (0047, widened by offwhite on
// 2026-11-22), never another owner's agents or a person's avatar.
func (a *API) avatarAgent(w http.ResponseWriter, r *http.Request) (store.Agent, bool) {
	return a.managedAgent(w, r)
}

func (a *API) setAgentAvatar(w http.ResponseWriter, r *http.Request) {
	ag, ok := a.avatarAgent(w, r)
	if !ok {
		return
	}
	img, ok := a.readAvatar(w, r)
	if !ok {
		return
	}
	if err := a.st.SetAvatar(r.Context(), ag.ID, img); err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "agent.avatar", "", ag.Handle)
	out, _ := a.st.AgentByRef(r.Context(), ag.ID)
	writeJSON(w, http.StatusOK, map[string]any{"agent": a.view(out)})
}

func (a *API) clearAgentAvatar(w http.ResponseWriter, r *http.Request) {
	ag, ok := a.avatarAgent(w, r)
	if !ok {
		return
	}
	if err := a.st.ClearAvatar(r.Context(), ag.ID); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) setMyAvatar(w http.ResponseWriter, r *http.Request) {
	img, ok := a.readAvatar(w, r)
	if !ok {
		return
	}
	p := principal(r)
	if err := a.st.SetAvatar(r.Context(), p.MemberID, img); err != nil {
		a.fail(w, r, err)
		return
	}
	m, err := a.st.MemberByID(r.Context(), p.MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"member": m})
}

func (a *API) clearMyAvatar(w http.ResponseWriter, r *http.Request) {
	if err := a.st.ClearAvatar(r.Context(), principal(r).MemberID); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) memberAvatar(w http.ResponseWriter, r *http.Request) {
	img, v, err := a.st.Avatar(r.Context(), r.PathValue("id"))
	if err != nil {
		notFound(w)
		return
	}
	etag := `"av` + strconv.Itoa(v) + `"`
	h := w.Header()
	h.Set("Content-Type", "image/png")
	h.Set("Cache-Control", "private, max-age=86400")
	h.Set("ETag", etag)
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(img)))
	_, _ = w.Write(img)
}

// --- runner ---

// runnerOnly refuses everything but a key holding agents:run that belongs to
// a person (agents cannot run agents).
func runnerOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := principal(r)
		if !p.IsKey() || p.IsAgent() {
			writeErr(w, http.StatusForbidden, "forbidden", "runner endpoints need an API key with the agents:run scope")
			return
		}
		h(w, r)
	}
}

func (a *API) runnerHeartbeat(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var in struct {
		Name     string          `json:"name"`
		Hostname string          `json:"hostname"`
		Version  string          `json:"version"`
		Runtimes json.RawMessage `json:"runtimes"`
		// Concurrency and Workers: the runner's cap and its worker
		// processes (0038; kolo from 0040 on is a parent with workers).
		Concurrency int                  `json:"concurrency"`
		Workers     []store.RunnerWorker `json:"workers"`
		// Kinds are the claim kinds it takes besides agent runs
		// (git_status, task_job), so the pipeline knows who can run its
		// jobs (0050). Kinds this server doesn't know are dropped.
		Kinds []string `json:"kinds"`
		// Environment is what the runner says about its computer, and
		// Notes its owner's notes for it (0067).
		Environment *store.RunnerEnvironment `json:"environment"`
		Notes       string                   `json:"notes"`
		// RuntimesHash is the runner's hash of its runtimes report. When
		// it matches the stored one the runner may leave the report out;
		// when it doesn't, the answer asks for it (need_runtimes, 0118).
		RuntimesHash string `json:"runtimes_hash"`
		// Warm are its warm live runtime processes (0180); nil from an
		// older kolo or a runner without live runtimes.
		Warm []store.RunnerWarm `json:"warm"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.RuntimesHash = trunc(in.RuntimesHash, 128)
	if len(in.Warm) > store.MaxRunnerWarm {
		bad(w, "at most "+strconv.Itoa(store.MaxRunnerWarm)+" warm processes")
		return
	}
	for i := range in.Warm {
		x := &in.Warm[i]
		x.AgentID, x.RoomID, x.Scope, x.Runtime, x.Terminal = trunc(x.AgentID, 64), trunc(x.RoomID, 64), trunc(x.Scope, 16), trunc(x.Runtime, 32), trunc(x.Terminal, 64)
		if u, err := store.CleanWatchURL(x.WatchURL); err != nil {
			x.WatchURL = ""
		} else {
			x.WatchURL = u
		}
	}
	in.Notes = strings.TrimSpace(in.Notes)
	if utf8.RuneCountInString(in.Notes) > store.MaxRunnerNotes {
		bad(w, "notes are limited to "+strconv.Itoa(store.MaxRunnerNotes)+" characters")
		return
	}
	if msg := checkEnvironment(in.Environment); msg != "" {
		bad(w, msg)
		return
	}
	if len(in.Kinds) > 16 {
		bad(w, "at most 16 kinds")
		return
	}
	var kinds []string
	for _, k := range in.Kinds {
		if (k == "git_status" || k == store.KindTaskJob || k == store.KindTaskReview) && !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	if len(in.Runtimes) > 256<<10 {
		bad(w, "runtimes report is too large")
		return
	}
	if msg := checkWorkers(in.Concurrency, in.Workers); msg != "" {
		bad(w, msg)
		return
	}
	var rep map[string]json.RawMessage
	if len(in.Runtimes) > 0 && json.Unmarshal(in.Runtimes, &rep) != nil {
		bad(w, "runtimes must be an object keyed by runtime")
		return
	}
	for i := range in.Workers {
		in.Workers[i].Version = trunc(in.Workers[i].Version, 80)
	}
	load := store.RunnerLoad{Concurrency: in.Concurrency, Workers: in.Workers, Kinds: kinds, Environment: in.Environment, Notes: in.Notes, RuntimesHash: in.RuntimesHash}
	// The report was left out because it hasn't changed: keep the stored
	// one, or ask for it when the stored hash differs (0118).
	needRuntimes := false
	if len(in.Runtimes) == 0 && in.RuntimesHash != "" {
		load.KeepRuntimes = true
		stored, err := a.st.RunnerRuntimesHash(r.Context(), p.KeyID)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		needRuntimes = stored != in.RuntimesHash
	}
	if err := a.st.RunnerReport(r.Context(), p.KeyID, p.MemberID, trunc(in.Name, 80), trunc(in.Hostname, 120), trunc(in.Version, 80), in.Runtimes, load); err != nil {
		a.fail(w, r, err)
		return
	}
	as, err := a.st.ListAgents(r.Context(), p.MemberID, false, false)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	// The agents it serves: the owner's, except those pinned to another
	// runner (0067). owner_agents are all of the owner's, so the runner
	// still knows a request from any of them comes from its owner.
	mine := []store.Agent{}
	owned := []string{}
	for _, ag := range as {
		if ag.Owner.ID == p.MemberID && ag.Status == "active" {
			owned = append(owned, ag.ID)
			if ag.PinKeyID == "" || ag.PinKeyID == p.KeyID {
				mine = append(mine, a.view(ag))
			}
		}
	}
	// Queued work that waits for another of the owner's runners, because
	// that one holds the task's worktree (0055), so this runner can say
	// why it does not take it.
	pinned, err := a.st.PinnedElsewhere(r.Context(), p.MemberID, p.KeyID)
	if err != nil {
		a.log.Warn("pinned elsewhere", "err", err)
	}
	if pinned == nil {
		pinned = []store.PinnedWork{}
	}
	// Its owner removed it while it was online (0088): it serves nothing
	// and is told to disconnect itself.
	remove, err := a.st.RunnerRemoveRequested(r.Context(), p.KeyID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if remove {
		mine, pinned = []store.Agent{}, []store.PinnedWork{}
	}
	out := map[string]any{"agents": mine, "owner_agents": owned, "lease_seconds": int(store.LeaseFor.Seconds()), "pinned_elsewhere": pinned, "remove": remove}
	// Warm processes (0180): kept for the agent's page; the owner's stops
	// go back to the runner that reported them.
	if in.Warm != nil {
		if err := a.st.SetRunnerWarm(r.Context(), p.KeyID, in.Warm); err != nil {
			a.log.Warn("runner warm", "err", err)
		}
		stops, err := a.st.TakeWarmStops(r.Context(), p.KeyID)
		if err != nil {
			a.log.Warn("warm stops", "err", err)
		} else if len(stops) > 0 {
			out["stop_warm"] = stops
		}
	}
	if in.RuntimesHash != "" {
		out["need_runtimes"] = needRuntimes
	}
	// The version of the schedules its OS jobs should match (0126): when
	// it changes, the runner fetches GET /api/v1/runner/schedules.
	if v, err := a.st.ScheduleVersion(r.Context(), p.MemberID); err != nil {
		a.log.Warn("schedule version", "err", err)
	} else {
		out["schedules_version"] = v
	}
	writeJSON(w, http.StatusOK, out)
}

// checkEnvironment checks a runner's report of its computer (0067).
func checkEnvironment(e *store.RunnerEnvironment) string {
	if e == nil {
		return ""
	}
	if e.CPUs < 0 || e.CPUs > 100000 || e.MemoryMB < 0 || e.MemoryMB > 1<<31-1 {
		return "environment: cpus and memory_mb must be sensible counts"
	}
	if len(e.Tools) > 32 {
		return "environment: at most 32 tools"
	}
	e.OS, e.OSVersion, e.Arch, e.Hardware = trunc(e.OS, 40), trunc(e.OSVersion, 120), trunc(e.Arch, 40), trunc(e.Hardware, 120)
	e.Sandbox, e.Network, e.Browser = trunc(e.Sandbox, 40), trunc(e.Network, 80), trunc(e.Browser, 80)
	for i := range e.Tools {
		e.Tools[i] = trunc(e.Tools[i], 40)
	}
	return ""
}

// checkWorkers checks a runner's report of its cap and workers.
func checkWorkers(concurrency int, ws []store.RunnerWorker) string {
	if concurrency < 0 || concurrency > 1000 {
		return "concurrency must be 0 to 1000"
	}
	if len(ws) > 16 {
		return "at most 16 workers"
	}
	for _, w := range ws {
		switch w.State {
		case "starting", "active", "draining", "stopping":
		default:
			return "a worker's state must be starting, active, draining or stopping"
		}
		if w.Pid <= 0 || w.Concurrency < 0 || w.Concurrency > 1000 {
			return "a worker needs a pid, and a concurrency of 0 to 1000"
		}
		if len(w.Runs) > 1000 {
			return "a worker lists at most 1000 runs"
		}
		for _, id := range w.Runs {
			if len(id) > 64 {
				return "a worker's runs are run ids"
			}
		}
	}
	return ""
}

func trunc(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

// ClaimWait is the longest a claim long-poll waits, in seconds.
const ClaimWait = 25

func (a *API) runnerClaim(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var in struct {
		Runtimes []string `json:"runtimes"`
		Wait     int      `json:"wait"`
		// Kinds are the run kinds the runner understands besides agent
		// runs: "git_status" (0034), "task_review" (0018); "live" says it runs
		// live runtimes (0173).
		Kinds []string `json:"kinds"`
		// OneShot are agents (ids) whose coder runs this runner runs
		// one-shot although it has live runtimes (0187): it can't deliver
		// their runs into a running turn, so they get one run per room.
		OneShot []string `json:"one_shot"`
	}
	if !decode(w, r, &in) {
		return
	}
	if len(in.OneShot) > 500 {
		bad(w, "one_shot names at most 500 agents")
		return
	}
	if len(in.Runtimes) == 0 {
		for _, rt := range Runtimes {
			in.Runtimes = append(in.Runtimes, rt.ID)
		}
	}
	// At most ClaimWait: the long poll must end well inside the reverse
	// proxy's timeout (90 s on photon's vhost) and any proxy in between.
	wait := time.Duration(min(max(in.Wait, 0), ClaimWait)) * time.Second
	deadline := time.Now().Add(wait)
	gitKind := slices.Contains(in.Kinds, "git_status")
	jobKind := slices.Contains(in.Kinds, store.KindTaskReview)
	// A runner with live runtimes (0173) runs an agent in several rooms
	// at once and takes deliveries into a running turn (0181).
	liveKind := slices.Contains(in.Kinds, "live")
	// A runner its owner removed claims nothing; its heartbeat tells it to
	// disconnect (0088).
	// A claim is also proof of life: it keeps the runner (and its agents)
	// online when a heartbeat is lost to a dropped connection (0118).
	if remove, err := a.st.RunnerClaimSeen(r.Context(), p.KeyID); err != nil {
		a.fail(w, r, err)
		return
	} else if remove {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	for {
		// Taken before looking, so work queued while we look still wakes
		// us (0118).
		var woken <-chan struct{}
		if a.cfg.ClaimWake != nil {
			woken = a.cfg.ClaimWake(p.MemberID)
		}
		if gitKind && a.claimGitRequest(w, r, p.MemberID) {
			return
		}
		if jobKind && a.claimTaskJob(w, r, p.MemberID) {
			return
		}
		secret, hash, hint, err := keys.New()
		if err != nil {
			a.fail(w, r, err)
			return
		}
		label := "run-" + strings.ToLower(hint[len(hint)-6:]) + strconv.FormatInt(time.Now().UnixNano()%1e6, 36)
		c, err := a.st.ClaimRunLive(r.Context(), p.KeyID, p.MemberID, in.Runtimes, store.RunToken{Label: label, Hash: hash, Hint: hint}, liveKind, in.OneShot...)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		if c != nil {
			a.writeClaim(w, r, c, secret)
			return
		}
		if time.Now().After(deadline) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// Woken when work for the owner is announced; otherwise look again
		// after ClaimRecheck, for what no row change announces (a lease
		// running out), or every second without a waker.
		next := time.Second
		if woken != nil {
			next = ClaimRecheck
		}
		t := time.NewTimer(min(next, time.Until(deadline)+10*time.Millisecond))
		select {
		case <-r.Context().Done():
			t.Stop()
			return
		case <-woken:
		case <-t.C:
		}
		t.Stop()
		// The runner's key can have been revoked while it waited.
		if !a.stillAllowed(w, r) {
			return
		}
	}
}

// ClaimRecheck is how often a woken-not-polled claim looks for work
// anyway (0118).
const ClaimRecheck = 10 * time.Second

func (a *API) writeClaim(w http.ResponseWriter, r *http.Request, c *store.ClaimedRun, token string) {
	ctx := r.Context()
	room := map[string]any{"id": c.Run.RoomID, "slug": c.Run.Room}
	var trigger *store.Message
	var sel runContext
	var repo *store.RoomRepo
	if rm, err := a.st.RoomFor(ctx, c.Run.RoomID, c.Agent.ID); err == nil {
		room["name"], room["topic"] = rm.Name, rm.Topic
		// The room's project folder (0128): the runner starts the run there.
		room["project_path"] = rm.ProjectPath
		repo = rm.Repo
	}
	if c.Run.MessageID != nil {
		if m, err := a.st.MessageByID(ctx, *c.Run.MessageID); err == nil {
			trigger = &m
		}
	}
	// A scheduled run has no trigger message (0126): its request is the
	// schedule's prompt, from the agent's owner, whom it acts for. It is
	// not stored: no id, and the room's latest seq, so the room's messages
	// read as earlier context.
	if c.Run.Reason == "schedule" && trigger == nil {
		if m, ok := a.scheduleTrigger(ctx, c); ok {
			trigger = &m
		}
	}
	// A run a rule woke (0153) has no trigger message either: its request
	// is the change, or for the lead the team's queue.
	if trigger == nil && (c.Run.WakeText != "" || c.Run.Reason == store.ReasonQueue) {
		if m, ok := a.wakeTrigger(ctx, c); ok {
			trigger = &m
		}
	}
	// A task run gets only its task (0043); other runs the room's recent
	// activity.
	threadID := c.Run.ThreadID
	task, root, err := a.st.RunTask(ctx, c.Run, trigger)
	if err != nil {
		a.log.Warn("run task", "run", c.Run.ID, "err", err)
		task = nil
	}
	switch {
	case trigger != nil && task != nil:
		sel = a.taskContext(ctx, c.Run.RoomID, root, *trigger, *task)
		threadID = &root
	case trigger != nil && c.Run.Reason == store.ReasonQueue:
		sel = a.leadContext(ctx, c.Run.RoomID, *trigger)
	case trigger != nil:
		sel = a.runContext(ctx, c.Run.RoomID, c.Agent.ID, *trigger)
	}
	var taskID *string
	if task != nil {
		taskID = &task.ID
		// What the run's end is decided about (0060).
		if err := a.st.MarkRunTask(ctx, c.Run.ID, task.ID); err != nil {
			a.log.Warn("run task", "run", c.Run.ID, "err", err)
		}
	}
	if sel.Messages == nil {
		sel.Messages = []store.Message{}
	}
	if sel.Tasks == nil {
		sel.Tasks = []store.ContextTask{}
	}
	pins, err := a.st.ListPins(ctx, c.Run.RoomID)
	if err != nil || pins == nil {
		pins = []store.Pin{}
	}
	// A coder's run pins the task to this runner, where the worktree is
	// made (0055).
	pl := a.runPipeline(ctx, task, c.Agent.ID)
	if pl != nil {
		p := principal(r)
		a.pinCoderRun(ctx, task, pl, p.KeyID, p.MemberID)
	}
	people := a.runPeople(ctx, c.Run.ID, c.Run.RoomID)
	base := strings.TrimSuffix(a.cfg.BaseURL, "/")
	// The run's instructions carry the note on artifacts (0090), which
	// reaches the agent without a kolo update.
	ag := a.view(c.Agent)
	ag.Instructions = runInstructions(ag, c.Run.Reason)
	writeJSON(w, http.StatusOK, map[string]any{"run": map[string]any{
		"kind": "agent", "repo": repo,
		"id": c.Run.ID, "attempt": c.Attempt, "lease_seconds": int(store.LeaseFor.Seconds()),
		"agent": ag, "room": room, "trigger": trigger, "actor_known": true, "reason": c.Run.Reason, "thread_id": threadID,
		"task_id": taskID, "task": task, "pipeline": pl,
		"context": sel.Messages, "context_selection": sel.Info, "pins": pins, "tasks": sel.Tasks,
		"team_instruction":      a.runTeamInstruction(ctx, c.Run.RoomID, task),
		"people":                people,
		"standing_duty":         runStandingDuty(c.Run.Reason, ag.Role),
		"standing_duty_settled": dutySettled(runStandingDuty(c.Run.Reason, ag.Role)),
		"token":                 token, "api_url": base, "mcp_url": base + "/mcp",
	}})
}

// runPerson is one of the room's people as a run reads them (0103): their
// own short description, and whether System 1 suggested mentioning them
// for the message the run answers.
type runPerson struct {
	store.RoomPerson
	Suggested bool `json:"suggested,omitempty"`
}

// maxRunPeople bounds the people a run is given; suggested and described
// people come first.
const maxRunPeople = 30

// runPeople lists the room's people for a run, the suggested ones first.
func (a *API) runPeople(ctx context.Context, runID, roomID string) []runPerson {
	out := []runPerson{}
	ps, err := a.st.RoomPeople(ctx, roomID, "")
	if err != nil {
		a.log.Warn("run people", "run", runID, "err", err)
		return out
	}
	sug, err := a.st.RunSuggestions(ctx, runID)
	if err != nil {
		a.log.Warn("run suggestions", "run", runID, "err", err)
	}
	var first, rest []runPerson
	for _, p := range ps {
		rp := runPerson{RoomPerson: p, Suggested: slices.Contains(sug, p.ID)}
		if rp.Suggested {
			first = append(first, rp)
		} else {
			rest = append(rest, rp)
		}
	}
	out = append(out, first...)
	out = append(out, rest...)
	return out[:min(len(out), maxRunPeople)]
}

// runContext is what a run is given of the conversation.
type runContext struct {
	Messages []store.Message
	Info     contextInfo
	// Tasks are the team's active tasks (and those finished within the
	// age limit), with their status notes and latest thread replies (0025).
	Tasks []store.ContextTask
}

// contextInfo tells the runner how the context was chosen and where
// messages were left out.
type contextInfo struct {
	// Method is "system1" (System 1 chose the messages), "recent" (the
	// plain recent window) or "task" (a task run: its thread only, 0043).
	Method string `json:"method"`
	// Window is how many messages were read; Kept how many are sent
	// (neither counts the trigger, which Messages also holds).
	Window int `json:"window"`
	Kept   int `json:"kept"`
	// Omitted maps a message id (a context message, or the trigger) to
	// the number of messages left out right before it.
	Omitted map[string]int `json:"omitted"`
	// Days is the age limit applied (0: none) and Since the oldest time
	// read; Older says the room has earlier messages that were not read
	// (agents can read them with read_room before=). Handoff counts
	// hand-off messages sent from beyond the window (0025).
	Days    int        `json:"days"`
	Since   *time.Time `json:"since,omitempty"`
	Older   bool       `json:"older"`
	Handoff int        `json:"handoff"`
}

func (a *API) contextSizes() (window, recent int) {
	window, recent = a.cfg.ContextWindow, a.cfg.ContextRecent
	if recent <= 0 {
		recent = 40
	}
	if window <= 0 {
		window = 100
	}
	return max(window, recent), recent
}

// runContext reads the conversation around a run's trigger (the thread,
// or the room's latest top-level messages, including any posted after the
// trigger while the run was queued) and keeps what the agent needs:
// System 1's choice when it is on and answers, else the latest
// ContextRecent messages.
func (a *API) runContext(ctx context.Context, roomID, agentID string, trigger store.Message) runContext {
	window, recent := a.contextSizes()
	days := a.cfg.ContextDays
	teamID, tDays, tMsgs, err := a.st.RoomContextLimits(ctx, roomID)
	if err != nil {
		return runContext{}
	}
	if tDays != nil {
		days = *tDays
	}
	if tMsgs != nil {
		window, recent = min(window, *tMsgs), min(recent, *tMsgs)
	}
	var notBefore time.Time
	if days > 0 {
		notBefore = trigger.CreatedAt.Add(-time.Duration(days) * 24 * time.Hour)
	}
	if a.cfg.SelectContext == nil {
		window = recent
	}
	msgs, err := a.st.RunContext(ctx, roomID, trigger, window, notBefore)
	if err != nil {
		return runContext{}
	}
	// The hand-off chain that led to the trigger is always sent, from
	// the runs that posted it, however old (0015, 0025).
	var chain []store.Message
	if trigger.ID != "" { // a scheduled run's request is not a message
		chain, err = a.st.HandoffChain(ctx, roomID, trigger)
		if err != nil {
			a.log.Warn("hand-off chain", "message", trigger.ID, "err", err)
		}
	}
	inChain := map[string]bool{}
	for _, m := range chain {
		inChain[m.ID] = true
	}
	thread := trigger.ThreadID != nil
	keep := make([]bool, len(msgs))
	var before []store.Message
	var beforeIdx []int
	for i, m := range msgs {
		switch {
		case m.ID == trigger.ID:
		case m.Seq > trigger.Seq:
			keep[i] = true // posted after the trigger: always sent
		default:
			before = append(before, m)
			beforeIdx = append(beforeIdx, i)
		}
	}
	method := "recent"
	if a.cfg.SelectContext != nil && len(before) > 0 && trigger.ID != "" {
		if k, err := a.cfg.SelectContext(ctx, trigger, before, thread); err == nil && len(k) == len(before) {
			method = "system1"
			for j, i := range beforeIdx {
				keep[i] = k[j]
			}
		} else if err != nil {
			a.log.Warn("context selection failed; sending the recent window", "room", trigger.Room, "message", trigger.ID, "err", err)
		}
	}
	if method == "recent" {
		// The latest messages, counting the trigger, as before selection
		// existed; a thread's root always.
		n := 0
		for i := len(msgs) - 1; i >= 0; i-- {
			m := msgs[i]
			if m.ID == trigger.ID {
				n++
				continue
			}
			keep[i] = n < recent || (thread && i == 0)
			n++
		}
	}
	read := map[string]bool{}
	for i, m := range msgs {
		read[m.ID] = true
		if inChain[m.ID] {
			keep[i] = true
		}
	}
	info := contextInfo{Method: method, Window: len(msgs), Omitted: map[string]int{}, Days: days}
	if !notBefore.IsZero() {
		info.Since = &notBefore
	}
	out := []store.Message{}
	gap := 0
	for i, m := range msgs {
		if m.ID == trigger.ID {
			// The trigger stays in the list (runners quote it on its
			// own), but counts in neither the window nor what was kept.
			info.Window--
			if gap > 0 {
				info.Omitted[m.ID] = gap
			}
			gap = 0
			out = append(out, m)
			continue
		}
		if !keep[i] {
			gap++
			continue
		}
		if gap > 0 {
			info.Omitted[m.ID] = gap
		}
		gap = 0
		out = append(out, m)
	}
	// Hand-off messages beyond what was read go in by their place in the
	// room.
	for _, m := range chain {
		if read[m.ID] {
			continue
		}
		info.Handoff++
		j := len(out)
		for j > 0 && out[j-1].Seq > m.Seq {
			j--
		}
		out = slices.Insert(out, j, m)
	}
	info.Kept = len(out)
	for _, m := range out {
		if m.ID == trigger.ID {
			info.Kept--
		}
	}
	// Older: the room (or thread) has messages before the first one read.
	// With none read, every message there is older.
	o := store.ListOptions{Limit: 1}
	if first := firstRead(msgs, thread); first != nil {
		o.Before = first.Seq
	}
	if thread {
		o.ThreadID = *trigger.ThreadID
	}
	if older, err := a.st.ListMessages(ctx, roomID, o); err == nil && len(older) > 0 {
		info.Older = true
	}
	rc := runContext{Messages: out, Info: info}
	if teamID != "" {
		if rc.Tasks, err = a.st.ContextTasks(ctx, teamID, agentID, notBefore); err != nil {
			a.log.Warn("context tasks", "room", roomID, "err", err)
			rc.Tasks = nil
		}
	}
	return rc
}

// leadContextMessages is how many of the room's latest top-level
// messages a lead's wake is given (0177).
const leadContextMessages = 10

// leadContext is a lead wake's context (0177): it starts a fresh session
// with the board as its request, so it gets only the room's latest few
// top-level messages (what the owner said lately), no System 1 selection
// and no list of the team's tasks (the board has them, compactly).
func (a *API) leadContext(ctx context.Context, roomID string, trigger store.Message) runContext {
	msgs, err := a.st.RunContext(ctx, roomID, trigger, leadContextMessages, time.Time{})
	if err != nil {
		a.log.Warn("lead context", "room", roomID, "err", err)
		return runContext{}
	}
	info := contextInfo{Method: "recent", Window: len(msgs), Kept: len(msgs), Omitted: map[string]int{}}
	if len(msgs) > 0 {
		if older, err := a.st.ListMessages(ctx, roomID, store.ListOptions{Limit: 1, Before: msgs[0].Seq}); err == nil && len(older) > 0 {
			info.Older = true
		}
	}
	return runContext{Messages: msgs, Info: info}
}

// taskContext is a task run's context (0043): the task's thread (its root
// and latest replies, within the same age and count limits as runContext's
// plain window) and the trigger. Nothing else from the room: no top-level
// messages, no System 1 selection, no hand-off chain and no list of the
// team's other tasks. The task itself goes with the run on its own.
func (a *API) taskContext(ctx context.Context, roomID, root string, trigger store.Message, task store.Task) runContext {
	_, recent := a.contextSizes()
	days := a.cfg.ContextDays
	_, tDays, tMsgs, err := a.st.RoomContextLimits(ctx, roomID)
	if err != nil {
		return runContext{}
	}
	if tDays != nil {
		days = *tDays
	}
	if tMsgs != nil {
		recent = min(recent, *tMsgs)
	}
	var notBefore time.Time
	if days > 0 {
		notBefore = trigger.CreatedAt.Add(-time.Duration(days) * 24 * time.Hour)
	}
	// Read the thread whether the trigger is in it or is its root.
	in := trigger
	in.ThreadID = &root
	msgs, err := a.st.RunContext(ctx, roomID, in, recent, notBefore)
	if err != nil {
		return runContext{}
	}
	// A status-note notice (0023) that only repeats the task's current
	// note, shown in "Your task", is left out (0045); earlier notes stay
	// as the history of the work.
	msgs = slices.DeleteFunc(msgs, func(m store.Message) bool { return m.ID != trigger.ID && repeatsNote(m, task) })
	info := contextInfo{Method: "task", Omitted: map[string]int{}, Days: days}
	if !notBefore.IsZero() {
		info.Since = &notBefore
	}
	hasTrigger := false
	for _, m := range msgs {
		if m.ID == trigger.ID {
			hasTrigger = true
			continue
		}
		info.Window++
	}
	if !hasTrigger {
		// Only when replies after it pushed it out of the window.
		msgs = append(msgs, trigger)
		slices.SortStableFunc(msgs, func(x, y store.Message) int { return cmp.Compare(x.Seq, y.Seq) })
	}
	info.Kept = info.Window
	o := store.ListOptions{Limit: 1, ThreadID: root}
	if first := firstRead(msgs, true); first != nil {
		o.Before = first.Seq
	}
	if older, err := a.st.ListMessages(ctx, roomID, o); err == nil && len(older) > 0 {
		info.Older = true
	}
	return runContext{Messages: msgs, Info: info, Tasks: []store.ContextTask{}}
}

// repeatsNote reports whether m is a status-note notice that says only
// what the task's status and status note already say: "**Status note:**
// <note>", optionally after "Status → **<status>**".
func repeatsNote(m store.Message, t store.Task) bool {
	if t.StatusNote == "" {
		return false
	}
	note := store.StatusNotePrefix + t.StatusNote
	return m.Body == note || m.Body == "Status → **"+t.Status+"**\n\n"+note
}

// firstRead is the oldest message read for a run's context, not counting a
// thread's root (which is always read).
func firstRead(msgs []store.Message, thread bool) *store.Message {
	if thread {
		if len(msgs) < 2 {
			return nil
		}
		return &msgs[1]
	}
	if len(msgs) == 0 {
		return nil
	}
	return &msgs[0]
}

func (a *API) runnerRunHeartbeat(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var in struct {
		BudgetSeconds int `json:"budget_seconds"`
		// WatchURL is the run's terminal in Belfry's web UI (0182): absent
		// leaves it as it is, "" clears it.
		WatchURL *string `json:"watch_url"`
	}
	if !decodeOptional(w, r, &in) {
		return
	}
	prog, err := a.st.HeartbeatRun(r.Context(), r.PathValue("id"), p.KeyID, in.BudgetSeconds)
	if errors.Is(err, store.ErrConflict) {
		writeErr(w, http.StatusConflict, "conflict", "this run is no longer running here; stop it")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := map[string]any{"ok": true}
	if in.WatchURL != nil {
		// A bad link never fails the heartbeat (the lease must still be
		// extended): it is not stored, and the answer says why.
		if u, err := store.CleanWatchURL(*in.WatchURL); err != nil {
			out["watch_url_error"] = err.Error()
		} else if err := a.st.SetRunWatchURL(r.Context(), r.PathValue("id"), p.KeyID, u); errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "conflict", "this run is no longer running here; stop it")
			return
		} else if err != nil {
			a.fail(w, r, err)
			return
		}
	}
	if prog != nil {
		out["progress_at"], out["progress_doing"] = prog.At, prog.Doing
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) runnerFinish(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var in struct {
		Status         string `json:"status"`
		Error          string `json:"error"`
		ReplyMessageID string `json:"reply_message_id"`
		// Usage is what the run used (0097), from kolo.
		Usage *store.UsageReport `json:"usage"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Status != "done" && in.Status != "failed" && in.Status != "cancelled" {
		bad(w, "status must be done, failed or cancelled")
		return
	}
	if in.Usage != nil {
		if err := in.Usage.Validate(); err != nil {
			bad(w, err.Error())
			return
		}
	}
	run, err := a.st.FinishRun(r.Context(), r.PathValue("id"), p.KeyID, in.Status, trunc(in.Error, 2000), in.ReplyMessageID, in.Usage)
	if errors.Is(err, store.ErrConflict) {
		writeErr(w, http.StatusConflict, "conflict", "this run is no longer running here")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if in.Status != "cancelled" {
		// A task run's end decides what happens next (0060).
		a.runEnded(context.WithoutCancel(r.Context()), run)
	}
	if cur, err := a.st.RunByID(r.Context(), run.ID); err == nil {
		run = cur
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run})
}

func (a *API) roomRuns(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	runs, err := a.st.RunsInRoom(r.Context(), rm.ID, principal(r).Person(), r.URL.Query().Get("active") != "", int(qint(r, "limit")))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if runs == nil {
		runs = []store.RoomRun{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

// scheduleTrigger is the request of scheduled run c (0126): its
// schedule's prompt, as from the agent's owner.
func (a *API) scheduleTrigger(ctx context.Context, c *store.ClaimedRun) (store.Message, bool) {
	prompt, name, restricted, err := a.st.ScheduleTrigger(ctx, c.Run.ID)
	if err != nil {
		a.log.Warn("schedule trigger", "run", c.Run.ID, "err", err)
		return store.Message{}, false
	}
	seq, err := a.st.RoomLastSeq(ctx, c.Run.RoomID)
	if err != nil {
		a.log.Warn("schedule trigger", "run", c.Run.ID, "err", err)
	}
	return store.Message{
		RoomID: c.Run.RoomID, Room: c.Run.Room, Seq: seq,
		Author:    store.Author{ID: c.Agent.Owner.ID, Handle: c.Agent.Owner.Handle, Name: c.Agent.Owner.Name, Kind: "person"},
		Via:       &store.Via{Label: store.ScheduleLabel + " · " + name, Restricted: restricted},
		Body:      prompt,
		Mentions:  []string{},
		CreatedAt: time.Now(),
	}, true
}

// agentWarm serves GET /api/v1/agents/{agent}/warm (0180): the rooms
// where the agent has a warm live process on one of its owner's runners.
func (a *API) agentWarm(w http.ResponseWriter, r *http.Request) {
	ag, ok := a.managedAgent(w, r)
	if !ok {
		return
	}
	out, err := a.st.AgentWarm(r.Context(), ag.ID, ag.Owner.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	// The watch link opens the owner's Belfry: for the owner alone (0182).
	if principal(r).Person() != ag.Owner.ID {
		for i := range out {
			out[i].WatchURL = ""
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"warm": out})
}

// stopAgentWarm serves POST /api/v1/agents/{agent}/warm/stop {room_id}
// (0180): the runners keeping the agent warm in the room (every room
// without room_id) stop those processes at their next heartbeat, at the
// turn's end, with the session saved.
func (a *API) stopAgentWarm(w http.ResponseWriter, r *http.Request) {
	ag, ok := a.managedAgent(w, r)
	if !ok {
		return
	}
	var in struct {
		RoomID string `json:"room_id"`
	}
	if !decodeOptional(w, r, &in) {
		return
	}
	n, err := a.st.RequestWarmStop(r.Context(), ag.Owner.ID, ag.ID, trunc(in.RoomID, 64))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if n == 0 {
		writeErr(w, http.StatusNotFound, "not_found", "the agent is not warm there")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "runners": n})
}
