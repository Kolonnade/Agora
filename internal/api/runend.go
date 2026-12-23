package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
)

// Run ends (0060). When a task run finishes, whatever way it ended, the
// server decides once what happens next (system1.DecideRunEnd: the coder's
// next step, the task's status, or Laya) and acts on it here: a continue
// run of the same agent, the pipeline, a lead wake, an inbox item for the
// agent's owner, or nothing. It says what it did in a short line in the
// task's thread, labelled "via run end", and records the decision on the
// run (Agents → Activity shows it).

// maxNext bounds an explicit next step, in characters.
const maxNext = 300

// checkNext validates update_task's next: one of the five steps. It
// writes the error and reports false for a bad one.
func checkNext(w http.ResponseWriter, next *string) bool {
	if next == nil {
		return true
	}
	*next = strings.Join(strings.Fields(*next), " ")
	if _, ok := system1.ParseNext(*next); !ok || utf8.RuneCountInString(*next) > maxNext {
		bad(w, "next must be continue, review, blocked: <why>, waiting: <on what> or done (up to 300 characters)")
		return false
	}
	return true
}

// recordNext stores the next step the caller's run gave for task t. It
// reports whether a running run took it (a person's key has no run).
func (a *API) recordNext(ctx context.Context, keyID string, t store.Task, next string) bool {
	ok, err := a.st.SetRunNext(ctx, keyID, t.ID, next)
	if err != nil {
		a.log.Warn("run next step", "task", t.ID, "err", err)
	}
	return ok
}

// runEnded decides and acts on a finished run's end, if it is a task run
// of the task's worker. It never fails the finish.
func (a *API) runEnded(ctx context.Context, run store.Run) {
	if run.Status != "done" && run.Status != "failed" {
		return
	}
	var trigger *store.Message
	if run.MessageID != nil {
		if m, err := a.st.MessageByID(ctx, *run.MessageID); err == nil {
			trigger = &m
		}
	}
	task, root, err := a.st.RunTask(ctx, run, trigger)
	if err != nil || task == nil {
		if err != nil {
			a.log.Warn("run end: task", "run", run.ID, "err", err)
		}
		return
	}
	f, err := a.st.RunEnd(ctx, run, *task, root)
	if err != nil {
		a.log.Warn("run end", "run", run.ID, "err", err)
		return
	}
	if !f.Pipeline {
		// Without the pipeline, fixed rules only (0153, 0154).
		a.ruleRunEnd(ctx, run, *task, f)
		return
	}
	if !f.Pending && !(f.StartStatus != "" && f.StartStatus != task.Status) && a.startFailed(ctx, run, *task, f) {
		why := system1.StartFailureWhy(run.Error)
		d := system1.RunEndDecision{Action: system1.NextBlocked, By: system1.ByRule, P: -1, Why: "the run could not start on its runner"}
		if _, err := a.st.RecordRunEnd(ctx, run.ID, d.Action, d.Why, d.By); err != nil {
			a.log.Warn("run end: record", "run", run.ID, "err", err)
		}
		// On a pipeline team the lead hears it from the run end, with the
		// runner's error.
		x := runEnd{a: a, run: run, task: *task, root: root, f: f, d: d}
		x.wakeLead(ctx, "blocked: "+inertText(why), false)
		return
	}
	if !f.Worker {
		return // another agent's run in the task's thread (a reviewer, the lead)
	}
	if f.Pending {
		// Someone already woke it again on the task (the pipeline, a
		// mention): that run goes on with the work.
		if _, err := a.st.RecordRunEnd(ctx, run.ID, system1.EndNone, "another run of it on this task is already queued", system1.ByStatus); err != nil {
			a.log.Warn("run end: record", "run", run.ID, "err", err)
		}
		return
	}
	if f.StartStatus != "" && f.StartStatus != task.Status {
		// The run changed its task's status: that is the next step, and
		// System 1 is never asked about it (0153).
		if _, err := a.st.RecordRunEnd(ctx, run.ID, system1.EndNone, "the run set the task "+task.Status, system1.ByStatus); err != nil {
			a.log.Warn("run end: record", "run", run.ID, "err", err)
		}
		return
	}
	e := system1.RunEnd{Agent: run.AgentHandle, Task: task.Title, Status: task.Status, StatusNote: task.StatusNote,
		End: store.RunEndKind(run.Status, run.Error), Error: run.Error, Final: f.Final, Next: f.Next,
		Continues: f.Continues, MaxContinues: f.MaxContinues, Errors: f.Errors, Pipeline: f.Pipeline}
	d := system1.DecideRunEnd(ctx, a.cfg.RunEndAsk, e, system1.RunEndSettings{})
	if ok, err := a.st.RecordRunEnd(ctx, run.ID, d.Action, d.Why, d.By); err != nil || !ok {
		if err != nil {
			a.log.Warn("run end: record", "run", run.ID, "err", err)
		}
		return
	}
	x := runEnd{a: a, run: run, task: *task, root: root, f: f, d: d}
	x.act(ctx)
	a.log.Info("run end", "run", run.ID, "agent", run.AgentHandle, "task", task.ID, "end", e.End, "next", f.Next,
		"action", x.d.Action, "by", x.d.By, "why", x.d.Why)
}

// runEnd is one run end being acted on.
type runEnd struct {
	a    *API
	run  store.Run
	task store.Task
	root string
	f    store.RunEndFacts
	d    system1.RunEndDecision
}

func (x *runEnd) act(ctx context.Context) {
	a, t := x.a, x.task
	switch x.d.Action {
	case system1.NextContinue:
		x.continueRun(ctx)
	case system1.NextReview:
		x.review(ctx)
	case system1.NextBlocked:
		why := x.d.Step.Detail
		if why == "" {
			why = t.StatusNote
		}
		what := "blocked"
		if why != "" {
			what += ": " + inertText(why)
		}
		x.wakeLead(ctx, what, x.d.Person)
	case system1.NextWaiting:
		what := "waiting"
		if x.d.Step.Detail != "" {
			what += ": " + inertText(x.d.Step.Detail)
		}
		x.line(ctx, what+". Nothing to do now; the idle check looks at the task later.")
	case system1.NextDone:
		x.line(ctx, "done. Nothing to do.")
	case system1.EndWakeLead:
		x.wakeLead(ctx, inertText(x.d.Why), false)
	case system1.EndNotifyOwner:
		if msg := x.line(ctx, "it needs a person ("+inertText(x.d.Why)+"); told "+x.ownerName(ctx)+"."); msg != nil {
			x.attention(ctx, msg.ID)
		}
		x.markOpen(ctx)
	case system1.EndLeave:
		x.line(ctx, "left as it is ("+inertText(x.d.Why)+"); the idle check looks at it again soon.")
		x.markOpen(ctx)
	case system1.EndNone:
		// Handed on (needs_build, in review, done…): the pipeline or the
		// lull check takes it from here.
	default:
		a.log.Warn("run end: unknown action", "action", x.d.Action)
	}
}

// line posts a notice (it wakes nobody) in the task's thread on the team
// owner's behalf, labelled "via run end": "Run ended (elliot): …".
func (x *runEnd) line(ctx context.Context, what string) *store.Message {
	p, ok := x.post(ctx, x.f.TeamOwnerID, x.head()+what)
	if !ok {
		return nil
	}
	p.Notice = true
	msg, err := x.a.st.PostMessage(ctx, p, x.a.cfg.Limits)
	if err != nil {
		x.a.log.Warn("run end: line", "task", x.task.ID, "err", err)
		return nil
	}
	return &msg
}

// head starts the line: which agent's run ended, and how.
func (x *runEnd) head() string {
	how := ""
	switch store.RunEndKind(x.run.Status, x.run.Error) {
	case "limit":
		how = ", at its time or turn limit"
	case "error":
		how = ", with an error"
	}
	by := ""
	switch x.d.By {
	case system1.ByAgent:
		by = "Its next step: "
	case system1.ByLaya:
		by = "Laya: "
	}
	return fmt.Sprintf("**Run ended** for %s%s. %s", x.run.AgentHandle, how, by)
}

// post is a run-end post in the task's thread by author, when author can
// post there.
func (x *runEnd) post(ctx context.Context, author, body string) (store.Post, bool) {
	ok, err := x.a.st.IsRoomMember(ctx, x.task.RoomID, author)
	if err != nil || !ok || x.a.st.RoomWritable(ctx, x.task.RoomID) != nil {
		x.a.log.Info("run end: can't post in the task's room", "task", x.task.ID, "author", author)
		return store.Post{}, false
	}
	return store.Post{RoomID: x.task.RoomID, ThreadID: x.root, AuthorID: author, KeyLabel: store.RunEndLabel, Check: true,
		Body: body, TaskID: x.task.ID}, true
}

// continueRun queues a continue run of the agent on the task, in its
// thread, through the limits of a check (the task's review rounds, the
// room budget, the agent's daily runs) and the team pause. A task the
// agent set back to open is claimed for it again.
func (x *runEnd) continueRun(ctx context.Context) {
	a, t := x.a, x.task
	if i := a.teamPaused(ctx, t.TeamID); i != nil {
		x.held(ctx, "new work is paused by the team instruction (set by "+i.Who()+")")
		return
	}
	if t.Status == "open" {
		cur, ok, err := a.st.ReclaimTask(ctx, t.ID, x.run.AgentID)
		if err != nil {
			a.log.Warn("run end: re-claim", "task", t.ID, "err", err)
		} else {
			x.task = cur
			if !ok {
				x.held(ctx, "the task is "+cur.Status+" now")
				return
			}
		}
	}
	n := x.f.Continues + 1
	body := x.head() + fmt.Sprintf("continuing: queued run %d of %d in a row for %s on this task.", n, x.f.MaxContinues, x.run.AgentHandle)
	if note := strings.TrimSpace(x.task.StatusNote); note != "" {
		body += " Last status note: “" + inertText(note) + "”"
	}
	p, ok := x.post(ctx, x.f.TeamOwnerID, body)
	if !ok {
		x.held(ctx, "the team's owner can't post in the task's room")
		return
	}
	p.Notice, p.Assign, p.Continue = true, x.run.AgentID, true
	msg, err := a.st.PostMessage(ctx, p, a.cfg.Limits)
	if err != nil {
		a.log.Warn("run end: continue", "task", t.ID, "err", err)
		x.held(ctx, "the continue could not be posted")
		return
	}
	runs, err := a.st.RunsForMessage(ctx, msg.ID)
	if err != nil {
		a.log.Warn("run end: continue runs", "task", t.ID, "err", err)
		return
	}
	for _, r := range runs {
		if r.AgentID == x.run.AgentID && r.Status == "queued" {
			return
		}
		if r.AgentID == x.run.AgentID && r.Error != "" {
			x.record(ctx, system1.EndLeave, "continue held: "+r.Error, system1.ByLimit)
			x.markOpen(ctx)
			return
		}
	}
	why := "the agent could not be woken"
	if msg.NeedsHuman && msg.HeldReason != "" {
		why = msg.HeldReason
	}
	x.record(ctx, system1.EndLeave, "continue held: "+why, system1.ByLimit)
	x.markOpen(ctx)
}

// held says a continue was held back and leaves the task for the idle
// check's short recheck.
func (x *runEnd) held(ctx context.Context, why string) {
	x.record(ctx, system1.EndLeave, "continue held: "+why, system1.ByLimit)
	x.line(ctx, "would continue, but "+inertText(why)+". The idle check looks at the task again soon.")
	x.markOpen(ctx)
}

// review hands the task on: to the pipeline's build (needs_build) when the
// team has it on, else to the lead.
func (x *runEnd) review(ctx context.Context) {
	a, t := x.a, x.task
	if !x.f.Pipeline {
		x.wakeLead(ctx, "ready for review", false)
		return
	}
	switch t.Status {
	case "needs_build", "in_review", "needs_review", "approved":
		x.line(ctx, "ready for review; the task is already "+t.Status+".")
		return
	case "open":
		if cur, ok, err := a.st.ReclaimTask(ctx, t.ID, x.run.AgentID); err == nil && ok {
			t = cur
		}
	}
	x.line(ctx, "ready for review: handing the task to the pipeline (needs_build).")
	st := "needs_build"
	cur, err := a.st.UpdateTask(ctx, t.ID, store.TaskUpdate{Status: &st})
	if err != nil {
		a.log.Warn("run end: review", "task", t.ID, "err", err)
		return
	}
	a.routeTask(ctx, t, cur, "", "")
}

// wakeLead wakes the team's lead in the task's thread about what happened
// (a check, through the guard and the limits). With no lead, or one that
// can't be woken, the agent's owner is told instead; person also tells
// the owner (a blocked reason only a person can clear). With no lead the
// notice, which is also the owner's inbox item, links to the team's lead
// setting (0063).
func (x *runEnd) wakeLead(ctx context.Context, what string, person bool) {
	a := x.a
	if x.f.LeadID == nil || *x.f.LeadID == x.run.AgentID {
		line := what + ". The team's lead can't be woken about its own run; told " + x.ownerName(ctx) + "."
		if x.f.LeadID == nil {
			line = what + ". The team has no lead to wake, so " + x.ownerName(ctx) + " was told instead; " +
				"[set one](" + leadSettingURL(x.f.TeamSlug) + ") so the lead handles this next time."
		}
		if msg := x.line(ctx, line); msg != nil {
			x.attention(ctx, msg.ID)
		}
		x.record(ctx, system1.EndNotifyOwner, x.d.Why+" (no lead)", x.d.By)
		return
	}
	body := x.head() + what + ".\n\n@" + *x.f.Lead + " as the team's lead, please look at this task: read its status note and thread, then " +
		"tell the agent what to do next in this thread (mentioning it wakes it), hand the task to someone else, or ask a person. " +
		"Reply NO_REPLY if nothing is needed."
	if person {
		body += " " + x.ownerName(ctx) + " has been told too: it looks like it needs a person."
	}
	p, ok := x.post(ctx, x.f.TeamOwnerID, body)
	if !ok {
		if msg := x.line(ctx, what+"."); msg != nil {
			x.attention(ctx, msg.ID)
		}
		return
	}
	if a.cfg.Guard != nil {
		p = a.cfg.Guard(ctx, p)
	}
	msg, err := a.st.PostMessage(ctx, p, a.cfg.Limits)
	if err != nil {
		a.log.Warn("run end: wake the lead", "task", x.task.ID, "err", err)
		return
	}
	runs, _ := a.st.RunsForMessage(ctx, msg.ID)
	woke := false
	for _, r := range runs {
		woke = woke || r.Status == "queued"
	}
	if person || (!woke && !msg.NeedsHuman) {
		x.attention(ctx, msg.ID)
	}
	if !woke {
		x.markOpen(ctx)
	}
}

// attention gives the agent's owner an inbox item for message msgID.
func (x *runEnd) attention(ctx context.Context, msgID string) {
	if x.f.AgentOwnerID == "" {
		return
	}
	if err := x.a.st.AttentionInbox(ctx, x.f.AgentOwnerID, x.task.RoomID, msgID, x.task.ID); err != nil {
		x.a.log.Warn("run end: inbox", "task", x.task.ID, "err", err)
	}
}

// leadSettingURL is the team page's lead setting.
func leadSettingURL(teamSlug string) string {
	return "/teams/" + url.PathEscape(teamSlug) + "#s-team-lead"
}

// ownerName names the agent's owner without mentioning them.
func (x *runEnd) ownerName(ctx context.Context) string {
	if m, err := x.a.st.MemberByID(ctx, x.f.AgentOwnerID); err == nil && m.Handle != "" {
		return "its owner " + inertText(m.Handle)
	}
	return "its owner"
}

// markOpen leaves the task for the idle check's short recheck.
func (x *runEnd) markOpen(ctx context.Context) {
	if err := x.a.st.MarkRunEndOpen(ctx, x.task.ID, x.run.AgentID); err != nil {
		x.a.log.Warn("run end: mark", "task", x.task.ID, "err", err)
	}
}

// record changes the recorded decision to what was done.
func (x *runEnd) record(ctx context.Context, action, why, by string) {
	x.d.Action, x.d.Why, x.d.By = action, why, by
	if err := x.a.st.UpdateRunEnd(ctx, x.run.ID, action, why, by); err != nil {
		x.a.log.Warn("run end: record", "run", x.run.ID, "err", err)
	}
}

// inertText keeps text someone else wrote (a status note, a reason) from
// mentioning anyone in a post made on the team owner's behalf: a word
// joiner after each @ breaks the mention and is invisible.
func inertText(s string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(s), " "), "@", "@⁠")
}

// wakeRefusedWhy is recorded when the agent's wake policy kept a rule from
// waking it (0220).
const wakeRefusedWhy = "not woken: its wake policy doesn't let whoever put the task here wake it"

// ruleRunEnd is a run end on a task of a team without the pipeline
// (0153, 0154): fixed rules only, no model, nothing posted.
//
//   - A run that changed its task's status chose its next step; the
//     change already woke whom it is for.
//   - Otherwise its worker's explicit step is honoured when it is not a
//     status: continue queues another run of it (up to the team's
//     max_continues), blocked sets the task blocked. A run that stopped at
//     its time or turn limit goes on the same way; a failed run is retried
//     once, and set blocked when it fails again.
//   - Then the resting rule: a task whose status names someone to act,
//     with nothing queued for them, wakes them once more, and is set
//     blocked when that does not move it.
func (a *API) ruleRunEnd(ctx context.Context, run store.Run, t store.Task, f store.RunEndFacts) {
	action, why, by := "", "", ""
	decide := func(ac, wh, b string) {
		if action == "" {
			action, why, by = ac, wh, b
		}
	}
	changed := f.StartStatus != "" && f.StartStatus != t.Status
	switch {
	case changed:
	case f.Pending:
		decide(system1.EndNone, "another run of it on this task is already queued", system1.ByStatus)
	case a.startFailed(ctx, run, t, f):
		decide(system1.NextBlocked, "the run could not start on its runner", system1.ByRule)
	case f.Worker:
		a.workerStep(ctx, run, t, f, decide)
	}
	if action == "" {
		res, err := a.st.ApplyRestRule(ctx, t.ID)
		if err != nil {
			a.log.Warn("run end: resting rule", "task", t.ID, "err", err)
		}
		switch res.Outcome {
		case store.RestWoken:
			decide(system1.NextContinue, "the task is still "+t.Status+" with nothing queued: its owner is woken once more", system1.ByRule)
		case store.RestBlocked:
			decide(system1.NextBlocked, "the task was left "+t.Status+" again: set blocked", system1.ByRule)
		case store.RestPaused:
			decide(system1.EndLeave, "new work is paused by the team instruction", system1.ByRule)
		case store.RestRefused:
			decide(system1.EndLeave, wakeRefusedWhy, system1.ByRule)
		case store.RestPending:
			decide(system1.EndNone, "a run on the task is queued for its owner ("+t.Status+")", system1.ByStatus)
		default:
			decide(system1.EndNone, "the task rests ("+t.Status+")", system1.ByStatus)
		}
		if changed && action == system1.EndNone {
			why = "the run set the task " + t.Status + "; " + why
		}
	}
	if _, err := a.st.RecordRunEnd(ctx, run.ID, action, why, by); err != nil {
		a.log.Warn("run end: record", "run", run.ID, "err", err)
	}
	a.log.Info("run end", "run", run.ID, "agent", run.AgentHandle, "task", t.ID, "status", t.Status, "action", action, "by", by, "why", why)
	a.queueRunEnd(ctx, run, t)
	// A coder whose queue ran dry while unassigned tasks wait: the lead
	// gives it work (0177). Checked last, after the rules above queued
	// whatever the coder still has.
	if w, err := a.st.WakeLeadIfDry(ctx, t, run.AgentID); err != nil {
		a.log.Warn("lead wake: queue dry", "run", run.ID, "err", err)
	} else if w != nil && !w.Refused {
		a.log.Info("lead wake: queue dry", "run", run.ID, "agent", run.AgentHandle, "lead", w.Handle)
	}
}

// queueRunEnd applies the resting rule to the agent's other tasks in the
// room when its run ends (0175): a coder's run works its queue, so it may
// end with a task ready that it didn't take, or one set aside unfinished.
// Such a task wakes its owner once, as the rule does; a task with a run
// already queued (its assignment's) is left to it.
func (a *API) queueRunEnd(ctx context.Context, run store.Run, t store.Task) {
	ids, err := a.st.QueueTasksBreakingRule(ctx, run.AgentID, t.RoomID, t.ID)
	if err != nil {
		a.log.Warn("run end: queue", "run", run.ID, "err", err)
		return
	}
	for _, id := range ids {
		res, err := a.st.ApplyRestRule(ctx, id)
		if err != nil {
			a.log.Warn("run end: queue", "task", id, "err", err)
			continue
		}
		a.log.Info("run end: queue", "run", run.ID, "task", id, "outcome", res.Outcome)
	}
}

// workerStep acts on the worker's own next step, when it is not a status
// (continue, blocked), and on a stop at a limit or a failure. It calls
// decide when it acted.
func (a *API) workerStep(ctx context.Context, run store.Run, t store.Task, f store.RunEndFacts, decide func(action, why, by string)) {
	raw := strings.TrimSpace(f.Next)
	if raw == "" {
		raw = system1.FinalNext(f.Final)
	}
	step, _ := system1.ParseNext(raw)
	end := store.RunEndKind(run.Status, run.Error)
	paused := a.teamPaused(ctx, t.TeamID) != nil
	switch {
	case end == system1.EndError && step.Kind != system1.NextBlocked:
		if f.Errors >= 2 {
			a.blockByRule(ctx, t, fmt.Sprintf("the run failed %d times in a row: %s", f.Errors, firstLine(run.Error, 200)))
			decide(system1.NextBlocked, fmt.Sprintf("the run failed %d times in a row", f.Errors), system1.ByLimit)
			return
		}
		if paused {
			return
		}
		w, err := a.st.WakeContinue(ctx, t, run.AgentID, func(store.Task) string {
			return "**Your previous run on this task failed** (" + firstLine(run.Error, 200) + "). " +
				"Go on from where it stopped: read the task's status note and the end of its thread."
		})
		if err != nil {
			a.log.Warn("run end: retry", "task", t.ID, "err", err)
			return
		}
		if w != nil && w.Refused {
			decide(system1.EndLeave, wakeRefusedWhy, system1.ByRule)
			return
		}
		decide(system1.NextContinue, "the run failed: retried once", system1.ByRule)
	case step.Kind == system1.NextContinue || (end == system1.EndLimit && raw == ""):
		if f.Continues >= max(f.MaxContinues, 0) {
			a.blockByRule(ctx, t, fmt.Sprintf("%d automatic continues in a row (the team allows %d); last status note: %s", f.Continues, f.MaxContinues, orStr(t.StatusNote, "none")))
			decide(system1.NextBlocked, fmt.Sprintf("%d automatic continues in a row on this task (the team allows %d)", f.Continues, f.MaxContinues), system1.ByLimit)
			return
		}
		if paused {
			return
		}
		w, err := a.st.WakeContinue(ctx, t, run.AgentID, func(t store.Task) string {
			text := "**Continue your task** (run " + fmt.Sprint(f.Continues+1) + " of up to " + fmt.Sprint(f.MaxContinues) + " in a row)."
			if n := strings.TrimSpace(t.StatusNote); n != "" {
				text += " Last status note: " + n
			}
			return text
		})
		if err != nil {
			a.log.Warn("run end: continue", "task", t.ID, "err", err)
			return
		}
		if w != nil && w.Refused {
			decide(system1.EndLeave, wakeRefusedWhy, system1.ByRule)
			return
		}
		by := system1.ByAgent
		if raw == "" {
			by = system1.ByLimit
		}
		decide(system1.NextContinue, "the agent's next step: continue", by)
	case step.Kind == system1.NextBlocked && t.Status != "blocked":
		note := step.Detail
		if note == "" {
			note = t.StatusNote
		}
		st := "blocked"
		cur, err := a.st.UpdateTask(ctx, t.ID, store.TaskUpdate{Status: &st, StatusNote: &note, NoteBy: run.AgentID, By: run.AgentID})
		if err != nil {
			a.log.Warn("run end: blocked", "task", t.ID, "err", err)
			return
		}
		a.statusChanged(ctx, t, cur, run.AgentID)
		decide(system1.NextBlocked, "the agent's next step: "+step.String(), system1.ByAgent)
	}
}

// startFailed handles a run of the task's owner (its claimer, or its
// assignee before a claim) that could not start on its runner (0196): the
// agent never began, so a retry or another wake fails the same way, once
// more in the thread. The task is blocked with the runner's error as its
// status note, and its people and lead are told, once. It reports
// whether it was such a run.
func (a *API) startFailed(ctx context.Context, run store.Run, t store.Task, f store.RunEndFacts) bool {
	if store.RunEndKind(run.Status, run.Error) != system1.EndError || !system1.StartFailure(run.Error) {
		return false
	}
	owner := f.Worker
	if !owner && t.ClaimedBy == nil && t.Assignee != nil {
		h, _, _ := strings.Cut(strings.TrimPrefix(*t.Assignee, "@"), "/")
		owner = h == strings.TrimPrefix(run.AgentHandle, "@")
	}
	if !owner || t.Status == "blocked" {
		return false
	}
	a.blockByRule(ctx, t, system1.StartFailureWhy(run.Error))
	return true
}

// blockByRule sets task t blocked with why as its status note: its
// people are told (0139) and the lead woken (0153).
func (a *API) blockByRule(ctx context.Context, t store.Task, why string) {
	st, note := "blocked", firstLine(store.StoppedPrefix+why, store.MaxStatusNote-1)
	cur, err := a.st.UpdateTask(ctx, t.ID, store.TaskUpdate{Status: &st, StatusNote: &note})
	if err != nil {
		a.log.Warn("run end: block", "task", t.ID, "err", err)
		return
	}
	a.statusChanged(ctx, t, cur, "")
}

func orStr(s, d string) string {
	if strings.TrimSpace(s) == "" {
		return d
	}
	return s
}
