package system1

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// Idle checks (0023). A task claimed by a hosted agent whose agent has
// stopped (no run queued or running, and no status note or message in the
// task's thread, for the team's idle minutes) wakes the team's lead with a
// check naming the task, so a claim never sits forgotten. Whether a task is
// idle is a fact the store works out; there is nothing for the model to
// judge, so Laya is not asked. The wake goes through the same limits as a
// lull check's: the guard, the room's hop limit and budget, the lead's daily
// runs and held wakes. The lead is woken once per state of a task: its own
// messages and the checks don't count as a change.

// IdleResult is one team's idle check.
type IdleResult struct {
	Team  string
	Tasks []store.IdleTask
	// Why the lead was not woken ("" when it was).
	Why string
	// Message is the check posted when the lead was woken; Runs are the runs
	// it started (none when a limit held the wake).
	Message *store.Message
	Runs    []store.Run
}

// IdleTick runs one pass of idle checks: one check for each team with
// claimed tasks that went idle since the lead was last woken about them.
func (s *Lulls) IdleTick(ctx context.Context) ([]IdleResult, error) {
	now := s.now()
	teams, err := s.Store.IdleTeams(ctx, now)
	if err != nil {
		return nil, err
	}
	var out []IdleResult
	for _, t := range teams {
		r, err := s.idle(ctx, t, now)
		if err != nil {
			s.log().Warn("idle check", "team", t.Slug, "err", err)
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *Lulls) idle(ctx context.Context, t store.IdleTeam, now time.Time) (IdleResult, error) {
	res := IdleResult{Team: t.Slug, Tasks: t.Tasks}
	ids := make([]string, len(t.Tasks))
	for i, k := range t.Tasks {
		ids[i] = shortID(k.ID)
	}
	// The lead can't be woken now: try again on a later tick, without
	// recording the wake, so the check is not lost.
	switch {
	case len(t.Rooms) == 0:
		res.Why = "no room of the team where the team's owner can wake the lead"
	case !t.RunnerOnline:
		res.Why = "the lead's runner is offline"
	case !t.RunsLeft:
		res.Why = "the lead has used its runs for today"
	}
	if res.Why == "" {
		in, err := s.Store.ActiveInstruction(ctx, t.ID, now)
		if err != nil {
			return res, err
		}
		t.Instruction = in
	}
	if res.Why != "" {
		s.log().Debug("system1 idle", "team", t.Slug, "lead", t.Lead.Handle, "wake", false, "why", res.Why, "tasks", ids)
		return res, nil
	}
	// Claim the tasks first: of two servers on the same pass, only the
	// one that claims a task names it.
	claimed, err := s.Store.ClaimIdle(ctx, t.Tasks, now)
	if err != nil {
		if len(claimed) > 0 {
			_ = s.Store.UnclaimIdle(ctx, claimed)
		}
		return res, err
	}
	if len(claimed) == 0 {
		res.Why = "another server is checking these tasks"
		return res, nil
	}
	t.Tasks, res.Tasks = claimed, claimed
	rm := idleRoom(t)
	p := store.Post{RoomID: rm.ID, AuthorID: t.OwnerID, KeyLabel: store.IdleLabel, Check: true, Body: IdleBody(t, now)}
	if s.Guard != nil {
		p = s.Guard(ctx, p)
	}
	lim := s.Limits
	if lim == (store.Limits{}) {
		lim = store.DefaultLimits
	}
	msg, err := s.Store.PostMessage(ctx, p, lim)
	if err != nil {
		if uerr := s.Store.UnclaimIdle(ctx, claimed); uerr != nil {
			s.log().Warn("idle check: unclaim", "team", t.Slug, "err", uerr)
		}
		return res, err
	}
	res.Message = &msg
	if res.Runs, err = s.Store.RunsForMessage(ctx, msg.ID); err != nil {
		return res, err
	}
	s.log().Info("system1 idle", "team", t.Slug, "lead", t.Lead.Handle, "wake", true, "room", rm.Slug, "tasks", ids,
		"runs", len(res.Runs), "held", msg.NeedsHuman)
	return res, nil
}

// idleRoom is where an idle check goes: of the rooms it can be posted in,
// the one most of the idle tasks are announced in (a work room, usually).
func idleRoom(t store.IdleTeam) store.LullRoom {
	best, n := t.Rooms[0], -1
	for _, rm := range t.Rooms {
		c := 0
		for _, k := range t.Tasks {
			if k.RoomID == rm.ID {
				c++
			}
		}
		if c > n {
			best, n = rm, c
		}
	}
	return best
}

// IdleBody is the check's message: it wakes the lead, names each idle task
// with its agent, thread and status note, and says what to do.
func IdleBody(t store.IdleTeam, now time.Time) string {
	var b strings.Builder
	what := "a claimed task has"
	if len(t.Tasks) > 1 {
		what = fmt.Sprintf("%d claimed tasks have", len(t.Tasks))
	}
	since := minutes(time.Duration(t.Minutes)*time.Minute) + " or more"
	for _, k := range t.Tasks {
		if k.RunEnd {
			since = "a while" // a run-end recheck is sooner (0060)
		}
	}
	fmt.Fprintf(&b, "@%s %s gone idle in team %s: the agent working it has had no run, status note or message in the task's thread for %s.\n",
		t.Lead.Handle, what, t.Slug, since)
	// The agents are named without an @: the check wakes only the lead.
	for _, k := range t.Tasks {
		who := "claimed by " + k.Agent
		if k.RunEnd {
			// 0060: the agent's last run ended unfinished with nothing
			// queued; checked after the team's run_end_minutes.
			who = k.Status + ", " + k.Agent + "'s last run ended with the work unfinished"
		}
		fmt.Fprintf(&b, "\n- **%s** (`%s`, [thread](/r/%s/t/%s) in #%s), %s, idle for %s",
			inert(oneLineTitle(k.Title)), shortID(k.ID), k.Room, k.MessageID, k.Room, who, minutes(now.Sub(k.Since)))
		if note := strings.TrimSpace(k.StatusNote); note != "" {
			fmt.Fprintf(&b, ". Status note: “%s”", inert(short(note)))
		} else {
			b.WriteString(". No status note")
		}
	}
	b.WriteString("\n\nAs the team's lead, please check on each: read its status note and thread, then ask the agent in the task's thread " +
		"(mentioning it wakes it again), release the claim (update_task with status open) or hand the task to another agent, " +
		"or mention a person if it needs one. Reply NO_REPLY if nothing is needed.")
	if in := t.Instruction; in != nil {
		b.WriteString(instructionLine(in.Text, in.Who()))
	}
	return b.String()
}

// inert keeps text someone else wrote (a task's title, an agent's status
// note) from mentioning anyone: the check is posted as the team's owner,
// so an "@handle" in it would wake that member with the owner's authority.
// A word joiner after each @ breaks the mention and is invisible.
func inert(s string) string { return strings.ReplaceAll(s, "@", "@\u2060") }

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func oneLineTitle(s string) string { return strings.Join(strings.Fields(s), " ") }
