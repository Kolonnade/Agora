package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// Schedules (0126): an agent runs in a room at set local times with a
// fixed prompt. Whoever may change the agent manages its schedules: its
// owner, the owner's agents with agents:manage, the admin in a browser.
// An agent manages its own schedules without agents:manage, only in a run
// its owner started with a message of their own (0137); each change is
// posted in that thread and put in the owner's inbox.

// scheduleWriter checks that the caller may add, change, run or remove
// ag's schedules. A schedule's prompt runs as its owner's request, so an
// agent may only do that when the owner asked for it: in a run they
// started with a message of their own, and for another agent of theirs
// with agents:manage too (0221). It then returns that request (the run and
// thread) the change answers. less says the change only takes away (a
// pause, a removal), which agents:manage alone allows.
func (a *API) scheduleWriter(w http.ResponseWriter, r *http.Request, ag store.Agent, less bool) (*store.OwnerRequest, bool) {
	p := principal(r)
	if !p.Has(authz.AgentsManage) && !(p.IsAgent() && p.MemberID == ag.ID) {
		writeErr(w, http.StatusForbidden, "insufficient_scope", "this needs scope agents:manage (a hosted agent may change its own schedules when its owner asks)")
		return nil, false
	}
	if !p.IsAgent() {
		return nil, true
	}
	req, err := a.st.OwnerRequestedRun(r.Context(), p.KeyID, p.OwnerID)
	switch {
	case err == nil:
		return &req, true
	case !errors.Is(err, store.ErrNotFound):
		a.fail(w, r, err)
		return nil, false
	case less && p.Has(authz.AgentsManage):
		return nil, true
	}
	a.audit(r, "agent.schedule.refused", "", "@"+ag.Handle+": @"+p.Handle+" was not asked by the owner")
	writeErr(w, http.StatusForbidden, "not_from_owner",
		"an agent adds, changes, runs or removes schedules only in a run its owner started with a message of their own; ask your owner to request it themselves")
	return nil, false
}

// scheduleNotice tells the owner, in the thread they asked in, what their
// agent did to its schedules.
func (a *API) scheduleNotice(r *http.Request, req *store.OwnerRequest, ag store.Agent, verb string, sc store.Schedule, body map[string]any) {
	if req == nil {
		return
	}
	p := principal(r)
	var b strings.Builder
	fmt.Fprintf(&b, "**%s a schedule** at @%s's request: %q in #%s, %s %s (%s)", verb, ag.Owner.Handle, sc.Name, sc.Room,
		strings.Join(sc.Times, ", "), sc.Days, sc.TZ)
	if !sc.Enabled && verb != "Removed" {
		b.WriteString(", paused")
	}
	if verb != "Removed" {
		prompt := strings.Join(strings.Fields(sc.Prompt), " ")
		if r := []rune(prompt); len(r) > 200 {
			prompt = string(r[:199]) + "…"
		}
		fmt.Fprintf(&b, ".\n\nPrompt: %s", prompt)
		if sc.Restricted {
			b.WriteString("\n\nI set it up after reading mail (or another connected service) in this run, so its runs are limited the same way: " +
				"they can read your connected services and post here, but not run commands, share, or change settings.")
		}
		fmt.Fprintf(&b, "\n\nChange or remove it on @%s's page under Schedules, or ask me.", sc.Agent)
	} else {
		b.WriteString(". Its past runs stay in the history.")
	}
	base := store.Post{AuthorID: p.MemberID, KeyID: p.KeyID, KeyLabel: p.KeyLabel}
	m, err := a.st.OwnerNotice(r.Context(), base, p.OwnerID, *req, b.String(), a.cfg.Limits)
	if err != nil {
		a.log.Warn("schedule notice", "agent", p.Handle, "err", err)
		return
	}
	body["notice_id"] = m.ID
}

type scheduleInput struct {
	Room    *string  `json:"room"`
	Name    *string  `json:"name"`
	Prompt  *string  `json:"prompt"`
	Times   []string `json:"times"`
	Days    *string  `json:"days"`
	TZ      *string  `json:"tz"`
	Enabled *bool    `json:"enabled"`
	// Restricted (0162): kolo sets it on a schedule its agent makes after
	// reading a connected server's content. Only a person (the owner)
	// clears it; an agent's false is ignored.
	Restricted *bool `json:"restricted"`
}

// onlyPauses: the change does nothing but pause the schedule.
func (in scheduleInput) onlyPauses() bool {
	return in.Enabled != nil && !*in.Enabled && in.Room == nil && in.Name == nil && in.Prompt == nil && in.Times == nil &&
		in.Days == nil && in.TZ == nil && in.Restricted == nil
}

func (in scheduleInput) store(p *authz.Principal) store.ScheduleInput {
	restricted := in.Restricted
	if restricted != nil && !*restricted && p.IsAgent() {
		restricted = nil
	}
	return store.ScheduleInput{Name: in.Name, Prompt: in.Prompt, Times: in.Times, Days: in.Days, TZ: in.TZ, Enabled: in.Enabled, Restricted: restricted}
}

// scheduleFail answers a store error: a ScheduleError is the caller's to fix.
func (a *API) scheduleFail(w http.ResponseWriter, r *http.Request, err error) {
	var se *store.ScheduleError
	switch {
	case errors.As(err, &se):
		bad(w, se.Msg)
	case errors.Is(err, store.ErrNotFound):
		notFound(w)
	default:
		a.fail(w, r, err)
	}
}

// listAgentSchedules serves GET /api/v1/agents/{agent}/schedules.
func (a *API) listAgentSchedules(w http.ResponseWriter, r *http.Request) {
	ag, ok := a.managedAgent(w, r)
	if !ok {
		return
	}
	out, err := a.st.SchedulesFor(r.Context(), ag.ID, time.Now())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"schedules": out})
}

// listSchedules serves GET /api/v1/schedules: every schedule of the
// caller's agents (a hosted agent: its owner's), ?room= and ?agent= to
// narrow it.
func (a *API) listSchedules(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	all, err := a.st.SchedulesOwnedBy(r.Context(), p.Person(), time.Now())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	room := strings.TrimPrefix(r.URL.Query().Get("room"), "#")
	agent := strings.TrimPrefix(r.URL.Query().Get("agent"), "@")
	out := []store.Schedule{}
	for _, s := range all {
		if room != "" && s.Room != room && s.RoomID != room {
			continue
		}
		if agent != "" && s.Agent != agent && s.AgentID != agent {
			continue
		}
		out = append(out, s)
	}
	writeJSON(w, http.StatusOK, map[string]any{"schedules": out})
}

// createSchedule serves POST /api/v1/agents/{agent}/schedules.
func (a *API) createSchedule(w http.ResponseWriter, r *http.Request) {
	ag, ok := a.managedAgent(w, r)
	if !ok {
		return
	}
	req, ok := a.scheduleWriter(w, r, ag, false)
	if !ok {
		return
	}
	var in scheduleInput
	if !decode(w, r, &in) {
		return
	}
	if (in.Room == nil || strings.TrimSpace(*in.Room) == "") && req != nil {
		// An agent's schedule defaults to the room its owner asked in.
		in.Room = &req.RoomID
	}
	if in.Room == nil || strings.TrimSpace(*in.Room) == "" {
		bad(w, "give the room the agent runs in")
		return
	}
	p := principal(r)
	if in.TZ == nil || *in.TZ == "" {
		// The caller's time zone, as their browser last reported it.
		tz := "UTC"
		if n, err := a.st.NotifySettingsFor(r.Context(), p.Person()); err == nil && n.Timezone != "" {
			tz = n.Timezone
		}
		in.TZ = &tz
	}
	room := strings.TrimPrefix(strings.TrimSpace(*in.Room), "#")
	sc, err := a.st.CreateSchedule(r.Context(), ag.ID, room, p.MemberID, in.store(p), time.Now())
	if err != nil {
		a.scheduleFail(w, r, err)
		return
	}
	a.auditSchedule(r, ag, "agent.schedule.add", sc)
	body := map[string]any{"schedule": sc}
	a.scheduleNotice(r, req, ag, "Added", sc, body)
	writeJSON(w, http.StatusCreated, body)
}

// managedSchedule loads schedule {id} for a caller who may manage its agent.
func (a *API) managedSchedule(w http.ResponseWriter, r *http.Request) (store.Schedule, store.Agent, bool) {
	sc, err := a.st.ScheduleByID(r.Context(), r.PathValue("id"), time.Now())
	if err != nil {
		a.scheduleFail(w, r, err)
		return sc, store.Agent{}, false
	}
	ag, err := a.st.AgentByRef(r.Context(), sc.AgentID)
	if err != nil {
		a.scheduleFail(w, r, err)
		return sc, ag, false
	}
	if !canManage(principal(r), ag) {
		// Someone else's schedules don't exist for the caller.
		notFound(w)
		return sc, ag, false
	}
	return sc, ag, true
}

// getSchedule serves GET /api/v1/schedules/{id}.
func (a *API) getSchedule(w http.ResponseWriter, r *http.Request) {
	sc, _, ok := a.managedSchedule(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"schedule": sc})
}

// updateSchedule serves PATCH /api/v1/schedules/{id}: any of name, prompt,
// times, days, tz, enabled (false pauses, true resumes).
func (a *API) updateSchedule(w http.ResponseWriter, r *http.Request) {
	cur, ag, ok := a.managedSchedule(w, r)
	if !ok {
		return
	}
	var in scheduleInput
	if !decode(w, r, &in) {
		return
	}
	req, ok := a.scheduleWriter(w, r, ag, in.onlyPauses())
	if !ok {
		return
	}
	if in.Room != nil {
		bad(w, "a schedule's room can't change: remove it and add one in the other room")
		return
	}
	sc, err := a.st.UpdateSchedule(r.Context(), cur.ID, in.store(principal(r)), time.Now())
	if err != nil {
		a.scheduleFail(w, r, err)
		return
	}
	action := "agent.schedule.update"
	switch {
	case in.Enabled != nil && *in.Enabled && !cur.Enabled:
		action = "agent.schedule.resume"
	case in.Enabled != nil && !*in.Enabled && cur.Enabled:
		action = "agent.schedule.pause"
	}
	a.auditSchedule(r, ag, action, sc)
	body := map[string]any{"schedule": sc}
	verb := map[string]string{"agent.schedule.resume": "Resumed", "agent.schedule.pause": "Paused"}[action]
	if verb == "" {
		verb = "Changed"
	}
	a.scheduleNotice(r, req, ag, verb, sc, body)
	writeJSON(w, http.StatusOK, body)
}

// deleteSchedule serves DELETE /api/v1/schedules/{id}.
func (a *API) deleteSchedule(w http.ResponseWriter, r *http.Request) {
	sc, ag, ok := a.managedSchedule(w, r)
	if !ok {
		return
	}
	req, ok := a.scheduleWriter(w, r, ag, true)
	if !ok {
		return
	}
	if err := a.st.DeleteSchedule(r.Context(), sc.ID); err != nil {
		a.scheduleFail(w, r, err)
		return
	}
	a.auditSchedule(r, ag, "agent.schedule.delete", sc)
	if req != nil {
		body := map[string]any{}
		a.scheduleNotice(r, req, ag, "Removed", sc, body)
		writeJSON(w, http.StatusOK, body)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// runScheduleNow serves POST /api/v1/schedules/{id}/run: run it now, for
// testing, paused or not. Any of the owner's runners may run it.
func (a *API) runScheduleNow(w http.ResponseWriter, r *http.Request) {
	sc, ag, ok := a.managedSchedule(w, r)
	if !ok {
		return
	}
	if _, ok := a.scheduleWriter(w, r, ag, false); !ok {
		return
	}
	runID, err := a.st.RunScheduleNow(r.Context(), sc.ID, time.Now())
	if err != nil {
		a.scheduleFail(w, r, err)
		return
	}
	a.auditSchedule(r, ag, "agent.schedule.run", sc)
	writeJSON(w, http.StatusAccepted, map[string]any{"run_id": runID})
}

// scheduleHistory serves GET /api/v1/schedules/{id}/history.
func (a *API) scheduleHistory(w http.ResponseWriter, r *http.Request) {
	sc, _, ok := a.managedSchedule(w, r)
	if !ok {
		return
	}
	days := int(qint(r, "days"))
	if days <= 0 {
		days = 7
	}
	days = min(days, 90)
	now := time.Now()
	fires, err := a.st.ScheduleHistory(r.Context(), sc, now.AddDate(0, 0, -days), now, int(qint(r, "limit")))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"schedule": sc, "history": fires})
}

// runnerSchedules serves GET /api/v1/runner/schedules: what the runner
// installs as OS jobs.
func (a *API) runnerSchedules(w http.ResponseWriter, r *http.Request) {
	xs, v, err := a.st.RunnerSchedules(r.Context(), principal(r).MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	type job struct {
		ID    string   `json:"id"`
		Agent string   `json:"agent"`
		Room  string   `json:"room"`
		Name  string   `json:"name"`
		Times []string `json:"times"`
		Days  string   `json:"days"`
		TZ    string   `json:"tz"`
	}
	out := make([]job, 0, len(xs))
	for _, x := range xs {
		out = append(out, job{x.ID, x.Agent, x.Room, x.Name, x.Times, x.Days, x.TZ})
	}
	writeJSON(w, http.StatusOK, map[string]any{"schedules": out, "version": v})
}

// runnerFireSchedule serves POST /api/v1/runner/schedules/{id}/fire.
func (a *API) runnerFireSchedule(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	d, err := a.st.FireSchedule(r.Context(), r.PathValue("id"), p.KeyID, p.MemberID, time.Now())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.log.Info("schedule fire", "schedule", r.PathValue("id"), "runner", p.KeyID, "run", d.Run, "reason", d.Reason)
	writeJSON(w, http.StatusOK, d)
}

// runnerScheduleFailed serves POST /api/v1/runner/schedules/{id}/failed.
func (a *API) runnerScheduleFailed(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var in struct {
		At    *time.Time `json:"at"`
		Error string     `json:"error"`
	}
	if !decode(w, r, &in) {
		return
	}
	at := time.Now()
	if in.At != nil && in.At.Before(at) && in.At.After(at.AddDate(0, 0, -7)) {
		at = *in.At
	}
	if err := a.st.ReportFireFailure(r.Context(), r.PathValue("id"), p.KeyID, p.MemberID, at, in.Error); err != nil {
		a.scheduleFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// auditSchedule records a schedule change in the owner's activity, as
// profile changes are: an agent's change shows under its owner too.
func (a *API) auditSchedule(r *http.Request, ag store.Agent, action string, sc store.Schedule) {
	what := `"` + sc.Name + `" in #` + sc.Room + " at " + strings.Join(sc.Times, ", ") + " " + sc.Days + " " + sc.TZ
	if !sc.Enabled {
		what += " (paused)"
	}
	a.auditProfile(r, ag, action, what)
}
