package system1

import (
	"context"
	"fmt"
	"strings"

	"github.com/Kolonnade/Agora/internal/store"
)

// Free checks (0018). In a team with the pipeline on, a coder that is
// free (no run queued or running, no task of its own being worked, no open
// task assigned to it) while open tasks wait unassigned is idle capacity:
// the server wakes the lead to hand the tasks out. Like idle checks it is a
// fact, not a judgment, so the model is not asked. The lead is woken once
// per state (which coders are free, which tasks are open): its own
// messages and the checks don't change that, so a lead that answers NO_REPLY
// is not woken again until a coder frees up or a task opens or is taken.

// FreeResult is one team's free check.
type FreeResult struct {
	Team string
	Free []string
	Open int
	// Why the lead was not woken ("" when it was).
	Why     string
	Message *store.Message
	Runs    []store.Run
}

// FreeTick runs one pass of free checks.
func (s *Lulls) FreeTick(ctx context.Context) ([]FreeResult, error) {
	teams, err := s.Store.FreeTeams(ctx)
	if err != nil {
		return nil, err
	}
	var out []FreeResult
	for _, t := range teams {
		r, err := s.free(ctx, t)
		if err != nil {
			s.log().Warn("free check", "team", t.Slug, "err", err)
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *Lulls) free(ctx context.Context, t store.FreeTeam) (FreeResult, error) {
	res := FreeResult{Team: t.Slug, Free: t.Free, Open: len(t.Open)}
	switch {
	case len(t.Rooms) == 0:
		res.Why = "no room of the team where the team's owner can wake the lead"
	case !t.RunnerOnline:
		res.Why = "the lead's runner is offline"
	case !t.RunsLeft:
		res.Why = "the lead has used its runs for today"
	}
	if res.Why == "" {
		// A pause by the team's instruction holds hand-outs (0048).
		now := s.now()
		in, err := s.Store.ActiveInstruction(ctx, t.ID, now)
		if err != nil {
			return res, err
		}
		if in.PausedAt(now) {
			res.Why = "new work is paused by the team instruction"
		}
		t.Instruction = in
	}
	if res.Why != "" {
		// Not recorded: tried again on a later pass.
		return res, nil
	}
	if ok, err := s.Store.ClaimFreeCheck(ctx, t.ID, t.Before, t.State); err != nil || !ok {
		if err == nil {
			res.Why = "another server is checking this team"
		}
		return res, err
	}
	rm := t.Rooms[0]
	p := store.Post{RoomID: rm.ID, AuthorID: t.OwnerID, KeyLabel: store.FreeLabel, Check: true, Body: FreeBody(t)}
	if s.Guard != nil {
		p = s.Guard(ctx, p)
	}
	lim := s.Limits
	if lim == (store.Limits{}) {
		lim = store.DefaultLimits
	}
	msg, err := s.Store.PostMessage(ctx, p, lim)
	if err != nil {
		if uerr := s.Store.UnclaimFreeCheck(ctx, t.ID, t.Before, t.State); uerr != nil {
			s.log().Warn("free check: unclaim", "team", t.Slug, "err", uerr)
		}
		return res, err
	}
	res.Message = &msg
	if res.Runs, err = s.Store.RunsForMessage(ctx, msg.ID); err != nil {
		return res, err
	}
	s.log().Info("system1 free", "team", t.Slug, "lead", t.Lead.Handle, "free", t.Free, "open", len(t.Open), "runs", len(res.Runs), "held", msg.NeedsHuman)
	return res, nil
}

// FreeBody is the check's message: it wakes the lead, names the free coders
// (without an @, so only the lead wakes) and the open tasks.
func FreeBody(t store.FreeTeam) string {
	var b strings.Builder
	who := "coder " + t.Free[0] + " is"
	if len(t.Free) > 1 {
		who = "coders " + strings.Join(t.Free, ", ") + " are"
	}
	fmt.Fprintf(&b, "@%s %s free and team %s has %s nobody is assigned:\n", t.Lead.Handle, inert(who), t.Slug, count(len(t.Open), "open task", "open tasks"))
	for i, k := range t.Open {
		if i == 10 {
			fmt.Fprintf(&b, "\n- … and %d more", len(t.Open)-10)
			break
		}
		fmt.Fprintf(&b, "\n- **%s** (`%s`, [thread](/r/%s/t/%s))", inert(oneLineTitle(k.Title)), shortID(k.ID), k.Room, k.MessageID)
		if k.Issue != nil {
			fmt.Fprintf(&b, ", issue %s", *k.Issue)
		}
	}
	// 0049: haiku leads also @mentioned each coder and posted a summary
	// naming them, which woke every coder two more times; and with a
	// planner on the team they still went straight to the coders.
	b.WriteString("\n\nAs the team's lead, please give each free coder one task: update_task with the task's id and assignee " +
		"(that wakes the coder in the task's thread; do not also @mention it, and post no summary: when you only assigned tasks, answer exactly NO_REPLY). " +
		"If the team has a planner, give a task with no plan yet to the planner instead: it plans it and hands it to a coder. " +
		"Reply NO_REPLY if nothing should start now.")
	if in := t.Instruction; in != nil {
		b.WriteString(instructionLine(in.Text, in.Who()))
	}
	return b.String()
}
