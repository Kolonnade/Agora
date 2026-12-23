package api

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// Status-driven tasks (0153, docs/status-driven-tasks.md): a status change
// wakes the one member who acts on it, by a fixed rule (store.WakeOnStatus),
// with a run whose request is the change. Nothing is posted and no model
// is asked.

// WakeLabel is the via label of the request a rule's run is given in
// place of a trigger message.
const WakeLabel = "task status"

// statusChanged wakes whom task cur's change from prev's status is for.
// by is the member who made it ("" for the server's own rules). It never
// fails the change. It returns the handles of agents the change is for
// whose wake policy doesn't let by wake them (0220).
func (a *API) statusChanged(ctx context.Context, prev, cur store.Task, by string) (refused []string) {
	if prev.Status == cur.Status {
		return nil
	}
	ws, err := a.st.WakeOnStatus(ctx, cur, prev.Status, by)
	if err != nil {
		a.log.Warn("status wake", "task", cur.ID, "status", cur.Status, "err", err)
	}
	var woken []store.Wake
	for _, w := range ws {
		if w.Refused {
			refused = append(refused, w.Handle)
		} else {
			woken = append(woken, w)
		}
	}
	if len(woken) > 0 {
		a.log.Info("status wake", "task", cur.ID, "from", prev.Status, "to", cur.Status, "woken", fmt.Sprint(woken))
	}
	return refused
}

// assignRefused is the handle of the hosted agent task t is assigned to
// when its wake policy doesn't let the caller wake it, so the assignment
// didn't (none otherwise).
func (a *API) assignRefused(ctx context.Context, p *authz.Principal, t store.Task) []string {
	if t.Assignee == nil {
		return nil
	}
	id, err := a.st.TaskAssigneeID(ctx, t.ID)
	if err != nil || id == "" {
		return nil
	}
	ok, handle, err := a.st.MayWake(ctx, t.RoomID, id, p.MemberID)
	if err != nil {
		a.log.Warn("assignment wake", "task", t.ID, "err", err)
	}
	if ok || err != nil {
		return nil
	}
	return []string{handle}
}

// notWoken says in an API answer that agents were not woken, since their
// wake policy doesn't let the change's makers wake them.
func notWoken(handles []string) string {
	return "@" + strings.Join(handles, ", @") + " not woken: an agent's wake policy says who may wake it, and it doesn't allow this change to. " +
		"Its owner can act on the task themselves, or let anyone in this room wake it"
}

// wakeTrigger is the request of a run a rule woke (no trigger message):
// its wake text, or for the lead the team's queue as it is now, from the
// member whose change woke it (0220): never from the owner, unless the
// owner made the change and the request has nobody else's words. Otherwise
// it is from Agora, with no id or handle, which every runner takes for
// someone other than the owner. It is not stored.
func (a *API) wakeTrigger(ctx context.Context, c *store.ClaimedRun) (store.Message, bool) {
	teamID, _, ok, err := a.st.RunTeam(ctx, c.Run.ID)
	if err != nil || !ok {
		if err != nil {
			a.log.Warn("wake trigger", "run", c.Run.ID, "err", err)
		}
		return store.Message{}, false
	}
	body := c.Run.WakeText
	if c.Run.Reason == store.ReasonQueue {
		q, err := a.st.TeamLeadQueue(ctx, teamID)
		if err != nil {
			a.log.Warn("wake trigger: queue", "run", c.Run.ID, "err", err)
			return store.Message{}, false
		}
		body = QueueBody(q, c.Run.WakeText)
	}
	seq, err := a.st.RoomLastSeq(ctx, c.Run.RoomID)
	if err != nil {
		a.log.Warn("wake trigger", "run", c.Run.ID, "err", err)
	}
	m := store.Message{RoomID: c.Run.RoomID, Room: c.Run.Room, Seq: seq, ThreadID: c.Run.ThreadID,
		Via: &store.Via{Label: WakeLabel}, Body: body, Mentions: []string{}, CreatedAt: time.Now()}
	m.Author = store.Author{Name: "Agora", Kind: "server"}
	by, err := a.st.RunWake(ctx, c.Run.ID)
	if err != nil {
		a.log.Warn("wake trigger", "run", c.Run.ID, "err", err)
	} else if by != "" {
		if o, err := a.st.MemberByID(ctx, by); err == nil {
			m.Author = store.Author{ID: o.ID, Handle: o.Handle, Name: o.Name, Kind: o.Kind}
		}
	}
	return m, true
}

// The lead's board is bounded so a large project doesn't blow up the
// prompt of a fresh lead wake (0177): at most maxBoardTasks unfinished
// tasks are listed (the most urgent groups first, the rest counted, with
// list_tasks to see them), each title cut at maxBoardTitle runes and each
// status note at maxBoardNote; finished tasks are only counted; coders are
// at most store.MaxBoardCoders and the reasons at most a few lines. In all
// about 30k characters (some 8k tokens) at the very most.
const (
	maxBoardTasks = 60
	maxBoardTitle = 120
	maxBoardNote  = 200
)

// QueueBody is the lead's request (0153, 0177): what woke it, then the
// board (the coders and their queues, every unfinished task with its
// status, assignee, waits_on and status note), ending with what to do. It
// is all a lead woken in a fresh session knows of the team's work.
func QueueBody(q store.LeadQueue, why string) string {
	var b strings.Builder
	if why = strings.TrimSpace(why); why != "" {
		b.WriteString("**What woke you:**\n")
		for _, l := range strings.Split(why, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				b.WriteString("- " + l + "\n")
			}
		}
		b.WriteString("\n")
	}
	b.WriteString("**The board** (the team's work as it is now; you start fresh each wake, so this is what you know of it):\n\n")
	if len(q.Coders) > 0 {
		b.WriteString("Coders:\n")
		for _, c := range q.Coders {
			b.WriteString("- " + c.Handle + ": " + coderState(c) + "\n")
		}
		b.WriteString("\n")
	}
	if len(q.Free) > 0 {
		fmt.Fprintf(&b, "**Free coders:** %s.\n", strings.Join(q.Free, ", "))
	} else {
		b.WriteString("**Free coders:** none (a free coder has worked a task of the team and its queue is empty: nothing ready, nothing to fix or merge, no run).\n")
	}
	groups := []struct{ status, label string }{
		{"blocked", "Blocked (their people were notified; don't wait on them)"},
		{"changes_requested", "Changes requested"},
		{"open-", "Open, unassigned"}, {"open", "Open, assigned (in a coder's queue)"},
		{"claimed", "In progress"}, {"approved", "Approved, to merge"},
		{"needs_review", "Needs review"}, {"in_review", "In review"},
	}
	fmt.Fprintf(&b, "\nUnfinished tasks: %d (unassigned %d); done %d, cancelled %d.\n", len(q.Tasks), q.Unassigned, q.Done, q.Cancelled)
	shown := 0
	for _, g := range groups {
		var lines []string
		more := 0
		for _, k := range q.Tasks {
			unassigned := k.Status == "open" && k.Assignee == nil && k.ClaimedBy == nil
			switch {
			case g.status == "open-" && !unassigned, g.status == "open" && (k.Status != "open" || unassigned), g.status != "open-" && g.status != "open" && k.Status != g.status:
				continue
			}
			if shown >= maxBoardTasks {
				more++
				continue
			}
			shown++
			lines = append(lines, boardLine(q, k))
		}
		if more > 0 {
			lines = append(lines, fmt.Sprintf("- … and %d more (list_tasks with the team and status %s)", more, strings.TrimSuffix(g.status, "-")))
		}
		if len(lines) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n%s:\n%s\n", g.label, strings.Join(lines, "\n"))
	}
	if len(q.FinishedRooms) > 0 {
		fmt.Fprintf(&b, "\nWork rooms whose tasks are all done or cancelled: #%s.\n", strings.Join(q.FinishedRooms, ", #"))
	}
	b.WriteString("\nAs the team's lead you plan once, and are woken only for exceptions (a task blocked, changes asked twice, a coder's queue empty while tasks wait unassigned, new tasks, the project finished), never for each task done. Now:\n" +
		"- Plan unassigned work into queues: give each coder its whole queue at once (update_task with the task's id, assignee, reviewers when the project's workflow reviews, and waits_on for the order), " +
		"keeping a chain of dependent tasks with one coder and spreading independent chains across coders so they run in parallel. Coders take up their queue in order on their own. " +
		"Combine related issues (dependent on each other, or touching the same files) into one task, in order, named in its title (\"#0012 #0013 …\") and listed in its body (\"Issues, in order:\"), sized to finish well inside one session's context; " +
		"Agora doesn't know how issues relate: read the ## Relation block of each issue you are about to plan (issues/NNNN.md). If issues of the current milestone have no task yet, create them (create_task) and plan them the same way.\n" +
		"- A blocked task: its people were notified. Don't wait on it; re-plan only what waits on it, if another order works.\n" +
		"- Changes asked again: read the review in the task's thread; if the coder is going in circles, say in the thread what must change (@mention it), give the task to another coder, or set it blocked for the owner.\n" +
		"- The project finished: retire the work rooms whose tasks are all done or cancelled (retire_room; never the team's own room), and post one short report to the owner at the top level: what landed, what didn't.\n" +
		"- Never review, merge or follow up on a task yourself: its status wakes whoever acts next. Then end the run; answer exactly NO_REPLY if you only planned and assigned tasks.")
	return b.String()
}

// coderState is one coder's queue on the board.
func coderState(c store.CoderQueue) string {
	var parts []string
	if c.Running {
		parts = append(parts, "running")
	}
	for _, p := range []struct {
		n    int
		what string
	}{{c.Active, "in progress"}, {c.Ready, "ready"}, {c.Waiting, "waiting"}, {c.Review, "under review"}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", p.n, p.what))
		}
	}
	switch {
	case len(parts) > 0:
		return strings.Join(parts, ", ")
	case !c.Worked:
		return "no task of the team yet"
	}
	return "queue empty"
}

// boardLine is one unfinished task on the board.
func boardLine(q store.LeadQueue, k store.Task) string {
	l := fmt.Sprintf("- **%s** (`%s`)", inertText(cut(k.Title, maxBoardTitle)), shortTask(k.ID))
	if k.Issue != nil {
		l += ", issue " + *k.Issue
	}
	switch {
	case k.Assignee != nil:
		l += ", " + inertText(*k.Assignee)
	case k.ClaimedBy != nil:
		l += ", " + inertText(*k.ClaimedBy)
	case k.Status == "open":
		l += ", unassigned"
	}
	if k.Reviewer != nil && (k.Status == "needs_review" || k.Status == "in_review") {
		l += ", reviewer " + inertText(*k.Reviewer)
	}
	if k.ReviewRounds >= 2 {
		l += fmt.Sprintf(", changes asked %d times", k.ReviewRounds)
	}
	if len(k.WaitsOn) > 0 {
		l += ", waits on " + shortIDs(k.WaitsOn)
		if q.Stalled[k.ID] {
			l += " (stalled: that task has nobody on it)"
		}
	}
	if n := strings.TrimSpace(k.StatusNote); n != "" {
		l += ": " + inertText(cut(n, maxBoardNote))
	}
	return l
}

// cut shortens s to n runes, on one line.
func cut(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func shortIDs(ids []string) string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = shortTask(id)
	}
	return strings.Join(out, ", ")
}
