package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// Team instructions (0048). A team has at most one instruction in force: a
// short directive every agent working the team's tasks sees at the top of
// its prompt (writeClaim), with an optional expiry and an optional time to
// pause new work. While paused, the server wakes no agent for new work of
// the team: assignment wakes are held, new claims are refused, the
// pipeline's next steps wait (routeTask), and lull and free checks don't
// wake the lead (internal/system1). Runs in progress and replies in threads
// already underway go on. Lifting the pause (clearing, replacing, expiry)
// takes up what it held.

// maxInstructionAhead bounds how far ahead an expiry or pause may be set.
const maxInstructionAhead = 90 * 24 * time.Hour

// mayInstruct says whether the caller may set or clear team t's
// instruction, and why not. A hosted agent may as the team's lead, or with
// teams:instruct (only its owner grants that, 0020). A person must be the
// owner or allowed by them; with a key, it also needs teams:instruct or
// teams:manage.
func mayInstruct(p *authz.Principal, t store.Team) (bool, string) {
	if p.IsAgent() {
		if t.LeadID != nil && *t.LeadID == p.MemberID {
			return true, ""
		}
		if p.Has(authz.TeamsInstruct) {
			return true, ""
		}
		return false, "an agent can set team " + t.Slug + "'s instruction only as its lead, or with the teams:instruct scope from its owner"
	}
	if t.Role != "owner" && !t.CanInstruct {
		return false, "only the owner of team " + t.Slug + ", and the people they allow, can set its instruction"
	}
	if p.IsKey() && !p.Has(authz.TeamsInstruct) && !p.Has(authz.TeamsManage) {
		return false, "setting a team's instruction with a key needs the teams:instruct or teams:manage scope"
	}
	return true, ""
}

// teamLocation is the team's time zone (its owner's), UTC when unknown.
func (a *API) teamLocation(ctx context.Context, teamID string) *time.Location {
	tz, err := a.st.TeamTimeZone(ctx, teamID)
	if err == nil && tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.UTC
}

// localTime is how a time is written for agents and in notices.
func localTime(t time.Time, loc *time.Location) string {
	return t.In(loc).Format("Mon 2 Jan 2006 15:04 MST")
}

func (a *API) getTeamInstruction(w http.ResponseWriter, r *http.Request) {
	t, ok := a.team(w, r, r.PathValue("team"))
	if !ok {
		return
	}
	ctx := r.Context()
	now := a.now()
	cur, err := a.st.ActiveInstruction(ctx, t.ID, now)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	hist, err := a.st.InstructionHistory(ctx, t.ID, 10, now)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	who, err := a.st.TeamInstructors(ctx, t.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if hist == nil {
		hist = []store.TeamInstruction{}
	}
	if who == nil {
		who = []string{}
	}
	can, _ := mayInstruct(principal(r), t)
	loc := a.teamLocation(ctx, t.ID)
	writeJSON(w, http.StatusOK, map[string]any{"instruction": cur, "history": hist, "instructors": who, "can_set": can,
		"time_zone": loc.String(), "now": localTime(now, loc)})
}

func (a *API) putTeamInstruction(w http.ResponseWriter, r *http.Request) {
	t, ok := a.team(w, r, r.PathValue("team"))
	if !ok {
		return
	}
	p := principal(r)
	if ok, why := mayInstruct(p, t); !ok {
		writeErr(w, http.StatusForbidden, "forbidden", why)
		return
	}
	var in struct {
		Text           string     `json:"text"`
		ExpiresAt      *time.Time `json:"expires_at"`
		PauseNewWorkAt *time.Time `json:"pause_new_work_at"`
	}
	if !decode(w, r, &in) {
		return
	}
	text, msg := cleanInstruction(in.Text)
	if msg != "" {
		bad(w, msg)
		return
	}
	now := a.now()
	if in.ExpiresAt != nil && (!in.ExpiresAt.After(now) || in.ExpiresAt.Sub(now) > maxInstructionAhead) {
		bad(w, "expires_at must be in the future, within 90 days")
		return
	}
	if in.PauseNewWorkAt != nil && in.PauseNewWorkAt.Sub(now) > maxInstructionAhead {
		bad(w, "pause_new_work_at must be within 90 days (a time already past pauses new work now)")
		return
	}
	if in.PauseNewWorkAt != nil && in.ExpiresAt != nil && !in.PauseNewWorkAt.Before(*in.ExpiresAt) {
		bad(w, "pause_new_work_at must be before expires_at")
		return
	}
	ctx := r.Context()
	_, cur, err := a.st.SetInstruction(ctx, store.InstructionSet{TeamID: t.ID, Text: text, ByID: p.MemberID, ByLabel: p.KeyLabel,
		ExpiresAt: in.ExpiresAt, PauseAt: in.PauseNewWorkAt, Now: now})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "team.instruction.set", "", t.Slug)
	loc := a.teamLocation(ctx, t.ID)
	body := "**Team instruction** set by " + cur.Who() + ":\n\n" + quoteBlock(text)
	if cur.PauseNewWorkAt != nil {
		if cur.Paused {
			body += "\n\nNew work is **paused** from now: no agent is woken for new tasks, and new claims are refused, until this is cleared."
		} else {
			body += "\n\nNew work **pauses at " + localTime(*cur.PauseNewWorkAt, loc) + "**: from then no agent is woken for new tasks, and new claims are refused, until this is cleared."
		}
	}
	if cur.ExpiresAt != nil {
		body += "\n\nIt expires " + localTime(*cur.ExpiresAt, loc) + "."
	}
	a.instructionNotice(ctx, t.ID, p, body)
	if !cur.Paused {
		a.resumeHeld(ctx, t.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"instruction": cur})
}

func (a *API) deleteTeamInstruction(w http.ResponseWriter, r *http.Request) {
	t, ok := a.team(w, r, r.PathValue("team"))
	if !ok {
		return
	}
	p := principal(r)
	if ok, why := mayInstruct(p, t); !ok {
		writeErr(w, http.StatusForbidden, "forbidden", why)
		return
	}
	ctx := r.Context()
	old, err := a.st.ClearInstruction(ctx, t.ID, p.MemberID, a.now())
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not_found", "team "+t.Slug+" has no instruction")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "team.instruction.clear", "", t.Slug)
	who := "@" + p.Handle
	body := "**Team instruction** cleared by " + who + "."
	if old.Paused {
		body += " New work is no longer paused."
	}
	a.instructionNotice(ctx, t.ID, p, body)
	a.resumeHeld(ctx, t.ID)
	w.WriteHeader(http.StatusNoContent)
}

// cleanInstruction trims an instruction and checks it: 1 to
// MaxInstruction characters, no control characters but line breaks and
// tabs, and no text-direction overrides. It returns why not, or "".
func cleanInstruction(s string) (string, string) {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	if s == "" {
		return "", "text is required: the instruction, up to 1000 characters"
	}
	if utf8.RuneCountInString(s) > store.MaxInstruction {
		return "", "text is at most 1000 characters"
	}
	for _, c := range s {
		if (unicode.IsControl(c) && c != '\n' && c != '\t') || unicode.Is(unicode.Bidi_Control, c) {
			return "", "text has a control or text-direction character"
		}
	}
	return s, ""
}

// quoteBlock quotes text as a Markdown block quote.
func quoteBlock(s string) string {
	return "> " + strings.ReplaceAll(s, "\n", "\n> ")
}

// instructionNotice posts body as a notice in each of the team's linked
// rooms: as the caller where they are a member, else on the team owner's
// behalf. A notice wakes nobody (no mentions, no runs). p nil: the server
// posts it (expiry).
func (a *API) instructionNotice(ctx context.Context, teamID string, p *authz.Principal, body string) {
	actor := ""
	if p != nil {
		actor = p.MemberID
	}
	rooms, owner, err := a.st.InstructionRooms(ctx, teamID, actor)
	if err != nil {
		a.log.Warn("team instruction notice", "team", teamID, "err", err)
		return
	}
	for _, rm := range rooms {
		post := store.Post{RoomID: rm.ID, AuthorID: owner, KeyLabel: store.InstructionLabel, Body: body, Notice: true}
		if p != nil && rm.ActorIn {
			post.AuthorID, post.KeyID, post.KeyLabel = p.MemberID, p.KeyID, p.KeyLabel
		}
		if _, err := a.st.PostMessage(ctx, post, a.cfg.Limits); err != nil {
			a.log.Warn("team instruction notice", "team", teamID, "room", rm.ID, "err", err)
		}
	}
}

// teamPaused is the team's instruction when it pauses new work now, else
// nil.
func (a *API) teamPaused(ctx context.Context, teamID string) *store.TeamInstruction {
	now := a.now()
	i, err := a.st.ActiveInstruction(ctx, teamID, now)
	if err != nil {
		a.log.Warn("team instruction", "team", teamID, "err", err)
		return nil
	}
	if i.PausedAt(now) {
		return i
	}
	return nil
}

// pausedWhy says why new work waits.
func pausedWhy(i *store.TeamInstruction) string {
	return "new work on team " + i.Team + " is paused by its team instruction (set by " + i.Who() + "); it goes on when the instruction or its pause is cleared"
}

// refusePaused refuses (409 paused) a new claim on a task of a paused team.
func (a *API) refusePaused(w http.ResponseWriter, r *http.Request, t store.Task) bool {
	i := a.teamPaused(r.Context(), t.TeamID)
	if i == nil {
		return false
	}
	writeErr(w, http.StatusConflict, "paused", "task "+t.ID+" can't be claimed now: "+pausedWhy(i))
	return true
}

// holdAssign records that the pause held back waking the hosted agent a
// task was just assigned to, and says so in the task's thread (a notice:
// it wakes nobody). It returns the message for the API's answer, or "" when
// the assignee is not a hosted agent.
func (a *API) holdAssign(ctx context.Context, p *authz.Principal, t store.Task, i *store.TeamInstruction) string {
	id, err := a.st.TaskAssigneeID(ctx, t.ID)
	if err != nil || id == "" {
		return ""
	}
	m, err := a.st.MemberByID(ctx, id)
	if err != nil || m.Kind != "agent" || t.Assignee == nil || strings.Contains(*t.Assignee, "/") {
		return ""
	}
	if err := a.st.HoldWake(ctx, store.HeldWake{TeamID: t.TeamID, TaskID: t.ID, Kind: "assign", AgentID: id,
		ByMember: p.MemberID, ByKey: p.KeyID, ByLabel: p.KeyLabel}); err != nil {
		a.log.Warn("hold assignment wake", "task", t.ID, "err", err)
		return ""
	}
	why := "@" + m.Handle + " was not woken: " + pausedWhy(i) + ". It is woken here then."
	post := store.Post{RoomID: t.RoomID, ThreadID: a.st.TaskThreadRoot(ctx, t.MessageID), AuthorID: p.MemberID, KeyID: p.KeyID, KeyLabel: p.KeyLabel,
		Body: store.AssignedPrefix + "@" + m.Handle + ". **Paused:** " + why, Notice: true}
	if _, err := a.st.PostMessage(ctx, post, a.cfg.Limits); err != nil {
		a.log.Warn("held assignment notice", "task", t.ID, "err", err)
	}
	return why
}

// pausedSteps are the pipeline statuses whose step is new work: a build or
// merge job, or a hand-off that wakes an agent. The rest only cancel jobs.
var pausedSteps = map[string]string{"needs_build": "the build", "approved": "the merge", "in_review": "the review", "changes_requested": "the hand-back to the coder"}

// holdRoute records a pipeline step the pause holds back, and says so in
// the task's thread.
func (a *API) holdRoute(ctx context.Context, tp store.TeamPipeline, t store.Task, why, diff string, i *store.TeamInstruction) {
	coder, _, err := a.st.TaskClaimant(ctx, t.ID)
	if err != nil {
		a.log.Warn("hold pipeline step", "task", t.ID, "err", err)
	}
	if err := a.st.HoldWake(ctx, store.HeldWake{TeamID: t.TeamID, TaskID: t.ID, Kind: "route", Status: t.Status, AgentID: coder.ID,
		ByMember: tp.OwnerID, Why: why, Diff: diff}); err != nil {
		a.log.Warn("hold pipeline step", "task", t.ID, "err", err)
		return
	}
	body := fmt.Sprintf("**Paused:** %s (status **%s**) waits: %s.", pausedSteps[t.Status], t.Status, pausedWhy(i))
	if _, err := a.st.PipelineHandoff(ctx, store.Handoff{Task: t, Body: body, OwnerID: tp.OwnerID}, a.cfg.Limits); err != nil {
		a.log.Warn("held pipeline notice", "task", t.ID, "err", err)
	}
}

// resumeHeld takes up what the team's pause held, now that it is lifted:
// pipeline steps of tasks still at the status they were held at, and
// assignment wakes of agents still assigned to open work. Nothing happens
// while the team is still paused.
func (a *API) resumeHeld(ctx context.Context, teamID string) {
	if a.teamPaused(ctx, teamID) != nil {
		return
	}
	hs, err := a.st.TakeHeldWakes(ctx, teamID)
	if err != nil || len(hs) == 0 {
		if err != nil {
			a.log.Warn("resume held wakes", "team", teamID, "err", err)
		}
		return
	}
	tp, err := a.st.TeamPipelineOf(ctx, teamID)
	if err != nil {
		a.log.Warn("resume held wakes", "team", teamID, "err", err)
		return
	}
	for _, h := range hs {
		t, err := a.st.Task(ctx, h.TaskID)
		if err != nil || t.TeamID != teamID {
			continue
		}
		switch h.Kind {
		case "route":
			if !tp.On || t.Status != h.Status {
				continue
			}
			if err := a.route(ctx, tp, t, h.Why, h.Diff); err != nil {
				a.log.Warn("resume pipeline step", "task", t.ID, "err", err)
			}
		case "assign":
			if t.Status == "done" || t.Status == "cancelled" || t.Assignee == nil {
				continue
			}
			if id, err := a.st.TaskAssigneeID(ctx, t.ID); err != nil || id != h.AgentID {
				continue
			}
			post := store.Post{RoomID: t.RoomID, ThreadID: a.st.TaskThreadRoot(ctx, t.MessageID), AuthorID: h.ByMember, KeyID: h.ByKey, KeyLabel: h.ByLabel,
				Body: store.AssignedPrefix + "@" + *t.Assignee + " (held while new work was paused; the pause is lifted).", Notice: true, Assign: h.AgentID, TaskID: t.ID}
			if a.cfg.Guard != nil {
				post = a.cfg.Guard(ctx, post)
			}
			if _, err := a.st.PostMessage(ctx, post, a.cfg.Limits); err != nil {
				a.log.Warn("resume assignment wake", "task", t.ID, "err", err)
			}
		}
	}
}

// ExpireTeamInstructions clears every instruction past its expiry, with a
// notice in the team's rooms, and takes up what a pause held. The server
// runs it every minute.
func (a *API) ExpireTeamInstructions(ctx context.Context) {
	now := a.now()
	xs, err := a.st.ExpiredInstructions(ctx, now)
	if err != nil {
		a.log.Error("expired team instructions", "err", err)
		return
	}
	for _, i := range xs {
		ok, err := a.st.ExpireInstruction(ctx, i.ID, now)
		if err != nil {
			a.log.Warn("expire team instruction", "team", i.Team, "err", err)
			continue
		}
		if !ok {
			continue
		}
		_, owner, _ := a.st.InstructionRooms(ctx, i.TeamID, "")
		if owner != "" {
			a.st.Audit(ctx, owner, "", store.InstructionLabel, "team.instruction.expire", "", i.Team)
		}
		body := "**Team instruction** from " + i.Who() + " expired."
		if i.PauseNewWorkAt != nil && !now.Before(*i.PauseNewWorkAt) {
			body += " New work is no longer paused."
		}
		a.instructionNotice(ctx, i.TeamID, nil, body)
		a.resumeHeld(ctx, i.TeamID)
	}
}

// runInstruction is a team's instruction as a run is given it, with the
// times written in the team's time zone so an agent can follow "by 7pm".
type runInstruction struct {
	Team      string     `json:"team"`
	Text      string     `json:"text"`
	SetBy     string     `json:"set_by"`
	SetByName string     `json:"set_by_name"`
	SetAt     time.Time  `json:"set_at"`
	ExpiresAt *time.Time `json:"expires_at"`
	// PauseNewWorkAt and Paused as in store.TeamInstruction.
	PauseNewWorkAt *time.Time `json:"pause_new_work_at"`
	Paused         bool       `json:"paused"`
	// TimeZone is the team's (its owner's, else UTC); Now, SetAtLocal,
	// ExpiresLocal and PauseLocal are written in it.
	TimeZone     string `json:"time_zone"`
	Now          string `json:"now"`
	SetAtLocal   string `json:"set_at_local"`
	ExpiresLocal string `json:"expires_local,omitempty"`
	PauseLocal   string `json:"pause_local,omitempty"`
}

// runTeamInstruction is the instruction a run in roomID (of task, if it
// is a task run) is given: its team's, or nil.
func (a *API) runTeamInstruction(ctx context.Context, roomID string, task *store.Task) *runInstruction {
	now := a.now()
	var i *store.TeamInstruction
	var err error
	if task != nil {
		i, err = a.st.ActiveInstruction(ctx, task.TeamID, now)
	} else {
		i, err = a.st.RoomInstruction(ctx, roomID, now)
	}
	if err != nil {
		a.log.Warn("run team instruction", "room", roomID, "err", err)
		return nil
	}
	if i == nil {
		return nil
	}
	loc := a.teamLocation(ctx, i.TeamID)
	out := &runInstruction{Team: i.Team, Text: i.Text, SetBy: i.Who(), SetByName: i.SetByName, SetAt: i.SetAt, ExpiresAt: i.ExpiresAt,
		PauseNewWorkAt: i.PauseNewWorkAt, Paused: i.Paused, TimeZone: loc.String(), Now: localTime(now, loc), SetAtLocal: localTime(i.SetAt, loc)}
	if i.ExpiresAt != nil {
		out.ExpiresLocal = localTime(*i.ExpiresAt, loc)
	}
	if i.PauseNewWorkAt != nil {
		out.PauseLocal = localTime(*i.PauseNewWorkAt, loc)
	}
	return out
}
