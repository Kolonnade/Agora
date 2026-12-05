package system1

import (
	"context"
	"fmt"
	"strings"

	"github.com/Kolonnade/Agora/internal/store"
)

// Dispatch checks (0142): when a team's tasks change and one of its agents
// is free, the lead is woken with the whole queue to hand out the next
// work. Like free checks it is a fact, not a judgment, so the model is not
// asked, and the lead is woken once per state.

// DispatchResult is one team's dispatch check.
type DispatchResult struct {
	Team    string
	Free    []string
	Why     string
	Message *store.Message
	Runs    []store.Run
}

// DispatchTick runs one pass of dispatch checks.
func (s *Lulls) DispatchTick(ctx context.Context) ([]DispatchResult, error) {
	teams, err := s.Store.DispatchTeams(ctx)
	if err != nil {
		return nil, err
	}
	var out []DispatchResult
	for _, t := range teams {
		r, err := s.dispatch(ctx, t)
		if err != nil {
			s.log().Warn("dispatch check", "team", t.Slug, "err", err)
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *Lulls) dispatch(ctx context.Context, t store.DispatchTeam) (DispatchResult, error) {
	res := DispatchResult{Team: t.Slug, Free: t.Free}
	switch {
	case len(t.Rooms) == 0:
		res.Why = "no room of the team where the team's owner can wake the lead"
	case !t.RunnerOnline:
		res.Why = "the lead's runner is offline"
	case !t.RunsLeft:
		res.Why = "the lead has used its runs for today"
	}
	if res.Why == "" {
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
		return res, nil
	}
	if ok, err := s.Store.ClaimDispatchCheck(ctx, t.ID, t.Before, t.State); err != nil || !ok {
		if err == nil {
			res.Why = "another server is checking this team"
		}
		return res, err
	}
	rm := t.Rooms[0]
	p := store.Post{RoomID: rm.ID, AuthorID: t.OwnerID, KeyLabel: store.DispatchLabel, Check: true, Body: DispatchBody(t)}
	if s.Guard != nil {
		p = s.Guard(ctx, p)
	}
	lim := s.Limits
	if lim == (store.Limits{}) {
		lim = store.DefaultLimits
	}
	msg, err := s.Store.PostMessage(ctx, p, lim)
	if err != nil {
		if uerr := s.Store.UnclaimDispatchCheck(ctx, t.ID, t.Before, t.State); uerr != nil {
			s.log().Warn("dispatch check: unclaim", "team", t.Slug, "err", uerr)
		}
		return res, err
	}
	res.Message = &msg
	if res.Runs, err = s.Store.RunsForMessage(ctx, msg.ID); err != nil {
		return res, err
	}
	s.log().Info("system1 dispatch", "team", t.Slug, "lead", t.Lead.Handle, "free", t.Free, "tasks", len(t.Tasks), "runs", len(res.Runs), "held", msg.NeedsHuman)
	return res, nil
}

// DispatchBody is the check's message: it wakes the lead (the only
// @mention) with the free agents and the team's queue by status.
func DispatchBody(t store.DispatchTeam) string {
	var b strings.Builder
	who := t.Free[0] + " is"
	if len(t.Free) > 1 {
		who = strings.Join(t.Free, ", ") + " are"
	}
	fmt.Fprintf(&b, "@%s %s free. Team %s's tasks:\n", t.Lead.Handle, inert(who), t.Slug)
	groups := []struct{ status, label string }{
		{"open", "Open"}, {"changes_requested", "Changes requested"}, {"claimed", "In progress"},
		{"needs_review", "Needs review"}, {"needs_build", "Needs build"}, {"in_review", "In review"}, {"approved", "Approved"},
		{"blocked", "Blocked (their people were already notified; don't wait on them)"},
	}
	for _, g := range groups {
		var lines []string
		for _, k := range t.Tasks {
			if k.Status != g.status {
				continue
			}
			l := fmt.Sprintf("- **%s** (`%s`, [thread](/r/%s/t/%s))", inert(oneLineTitle(k.Title)), shortID(k.ID), k.Room, k.MessageID)
			if k.Assignee != nil {
				l += ", " + inert(*k.Assignee)
			}
			if k.Issue != nil {
				l += ", issue " + *k.Issue
			}
			if g.status == "blocked" && k.StatusNote != "" {
				l += ": " + inert(oneLineTitle(k.StatusNote))
			}
			lines = append(lines, l)
		}
		if len(lines) == 0 {
			continue
		}
		if len(lines) > 12 {
			lines = append(lines[:12], fmt.Sprintf("- … and %d more", len(lines)-12))
		}
		fmt.Fprintf(&b, "\n%s:\n%s\n", g.label, strings.Join(lines, "\n"))
	}
	if t.Done > 0 {
		fmt.Fprintf(&b, "\nDone recently: %d.\n", t.Done)
	}
	if len(t.Tasks) == 0 {
		b.WriteString("\nNo task is waiting.\n")
	}
	b.WriteString("\nAs the team's lead, keep every free agent busy now: give each one unblocked task (update_task with the task's id and assignee; that wakes it, so do not also @mention it). " +
		"Independent tasks run in parallel, one per agent. Never wait on a blocked task. " +
		"If no open task is left, create tasks for the next issues of the plan (the next milestone when the current one has only blocked or finished work) and assign them. " +
		"Do not do the tasks yourself, and end your run once work is handed out: you are woken again when a task changes. " +
		"Answer exactly NO_REPLY if nothing can start now.")
	if in := t.Instruction; in != nil {
		b.WriteString(instructionLine(in.Text, in.Who()))
	}
	return b.String()
}
