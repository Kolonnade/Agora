package api

import (
	"context"
	"fmt"
	"strings"
	"time"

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
// fails the change.
func (a *API) statusChanged(ctx context.Context, prev, cur store.Task, by string) {
	if prev.Status == cur.Status {
		return
	}
	ws, err := a.st.WakeOnStatus(ctx, cur, prev.Status, by)
	if err != nil {
		a.log.Warn("status wake", "task", cur.ID, "status", cur.Status, "err", err)
	}
	if len(ws) > 0 {
		a.log.Info("status wake", "task", cur.ID, "from", prev.Status, "to", cur.Status, "woken", fmt.Sprint(ws))
	}
}

// wakeTrigger is the request of a run a rule woke (no trigger message):
// its wake text, or for the lead the team's queue as it is now, from the
// team's owner whom the server acts for. It is not stored.
func (a *API) wakeTrigger(ctx context.Context, c *store.ClaimedRun) (store.Message, bool) {
	teamID, ownerID, ok, err := a.st.RunTeam(ctx, c.Run.ID)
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
	if o, err := a.st.MemberByID(ctx, ownerID); err == nil {
		m.Author = store.Author{ID: o.ID, Handle: o.Handle, Name: o.Name, Kind: "person"}
	}
	return m, true
}

// QueueBody is the lead's request (0153): what changed, the free coders,
// and the team's tasks by status, ending with what to do.
func QueueBody(q store.LeadQueue, why string) string {
	var b strings.Builder
	if why = strings.TrimSpace(why); why != "" {
		b.WriteString(why + "\n\n")
	}
	if len(q.Free) > 0 {
		fmt.Fprintf(&b, "**Free coders:** %s.\n", strings.Join(q.Free, ", "))
	} else {
		b.WriteString("**Free coders:** none (a free coder is an agent of the team that has worked one of its tasks and has nothing waiting on it).\n")
	}
	groups := []struct{ status, label string }{
		{"open", "Open"}, {"claimed", "In progress"}, {"changes_requested", "Changes requested"},
		{"needs_review", "Needs review"}, {"in_review", "In review"}, {"approved", "Approved, to merge"},
		{"blocked", "Blocked (their people were notified; don't wait on them)"},
	}
	for _, g := range groups {
		var lines []string
		for _, k := range q.Tasks {
			if k.Status != g.status {
				continue
			}
			l := fmt.Sprintf("- **%s** (`%s`)", inertText(k.Title), shortTask(k.ID))
			if k.Issue != nil {
				l += ", issue " + *k.Issue
			}
			if k.Assignee != nil {
				l += ", " + inertText(*k.Assignee)
			} else if g.status == "open" {
				l += ", unassigned"
			}
			if k.Reviewer != nil && (g.status == "needs_review" || g.status == "in_review") {
				l += ", reviewer " + inertText(*k.Reviewer)
			}
			if len(k.WaitsOn) > 0 {
				l += ", waiting on " + shortIDs(k.WaitsOn)
				if q.Stalled[k.ID] {
					l += " (stalled: that task has nobody on it)"
				}
			}
			if g.status == "blocked" && k.StatusNote != "" {
				l += ": " + inertText(k.StatusNote)
			}
			lines = append(lines, l)
		}
		if len(lines) == 0 {
			continue
		}
		if len(lines) > 15 {
			lines = append(lines[:15], fmt.Sprintf("- … and %d more", len(lines)-15))
		}
		fmt.Fprintf(&b, "\n%s:\n%s\n", g.label, strings.Join(lines, "\n"))
	}
	if q.Done > 0 {
		fmt.Fprintf(&b, "\nDone recently: %d.\n", q.Done)
	}
	b.WriteString("\nAs the team's lead: give each free coder one open task (update_task with the task's id and assignee, and reviewers when the project's workflow reviews), " +
		"oldest first. If no open task is left, create tasks for the next issues of the current milestone that have none yet, and assign them. " +
		"Combine related issues (dependent on each other, or touching the same files) into one task, in order, named in its title (\"#0012 #0013 …\") and listed in its body (\"Issues, in order:\"); " +
		"keep unrelated ones in separate tasks so they run in parallel, and size each to finish well inside one session's context. " +
		"Agora doesn't know how issues relate: read the ## Relation block of each issue you are about to hand out (issues/NNNN.md) before grouping. " +
		"Never review, merge or follow up on a task yourself: its status wakes whoever acts next. Then end the run; answer exactly NO_REPLY if you only assigned tasks.")
	return b.String()
}

func shortIDs(ids []string) string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = shortTask(id)
	}
	return strings.Join(out, ", ")
}
