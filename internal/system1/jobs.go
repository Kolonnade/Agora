package system1

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// Job checks (0050). In a team with the pipeline on, a build or merge job
// is run by the runner of the task's coder's owner. A job still queued
// after store.JobWaitLimit (no runner of the owner takes pipeline jobs, or
// it is busy), or running past its lease (the runner stopped mid-job),
// leaves the task in needs_build or approved with nobody working it, which
// lull checks don't count as waiting (a healthy build looks the same). The
// server wakes the lead about those jobs, saying why each waits, once per
// state (which jobs wait); like idle and free checks it is a fact, so the
// model is not asked.

// JobResult is one team's job check.
type JobResult struct {
	Team string
	Jobs int
	// Why the lead was not woken ("" when it was).
	Why     string
	Message *store.Message
	Runs    []store.Run
}

// JobTick runs one pass of job checks.
func (s *Lulls) JobTick(ctx context.Context) ([]JobResult, error) {
	teams, err := s.Store.JobTeams(ctx, s.JobWait)
	if err != nil {
		return nil, err
	}
	var out []JobResult
	for _, t := range teams {
		r, err := s.jobCheck(ctx, t)
		if err != nil {
			s.log().Warn("job check", "team", t.Slug, "err", err)
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *Lulls) jobCheck(ctx context.Context, t store.JobTeam) (JobResult, error) {
	res := JobResult{Team: t.Slug, Jobs: len(t.Jobs)}
	switch {
	case len(t.Rooms) == 0:
		res.Why = "no room of the team where the team's owner can wake the lead"
	case !t.RunnerOnline:
		res.Why = "the lead's runner is offline"
	case !t.RunsLeft:
		res.Why = "the lead has used its runs for today"
	}
	if res.Why != "" {
		return res, nil // tried again on a later pass
	}
	if ok, err := s.Store.ClaimJobCheck(ctx, t.ID, t.Before, t.State); err != nil || !ok {
		if err == nil {
			res.Why = "another server is checking this team"
		}
		return res, err
	}
	wait := s.JobWait
	if wait <= 0 {
		wait = store.JobWaitLimit
	}
	p := store.Post{RoomID: t.Rooms[0].ID, AuthorID: t.OwnerID, KeyLabel: store.JobLabel, Check: true, Body: JobBody(t, wait)}
	if s.Guard != nil {
		p = s.Guard(ctx, p)
	}
	lim := s.Limits
	if lim == (store.Limits{}) {
		lim = store.DefaultLimits
	}
	msg, err := s.Store.PostMessage(ctx, p, lim)
	if err != nil {
		if uerr := s.Store.UnclaimJobCheck(ctx, t.ID, t.Before, t.State); uerr != nil {
			s.log().Warn("job check: unclaim", "team", t.Slug, "err", uerr)
		}
		return res, err
	}
	res.Message = &msg
	if res.Runs, err = s.Store.RunsForMessage(ctx, msg.ID); err != nil {
		return res, err
	}
	s.log().Info("system1 jobs", "team", t.Slug, "lead", t.Lead.Handle, "jobs", len(t.Jobs), "runs", len(res.Runs), "held", msg.NeedsHuman)
	return res, nil
}

// JobWhy says why a waiting job has not run.
func JobWhy(j store.WaitingJob) string {
	owner := inert(j.Owner)
	switch {
	case j.Status == "running":
		return "the runner that took it stopped reporting it (attempt " + fmt.Sprint(j.Attempt) + ")"
	case j.Home != nil && !j.Home.Online:
		return "waiting for " + inert(j.Home.Name) + ", which holds the task's worktree (offline; or move the task: kolo task move-worktree)"
	case j.Home != nil && !j.Home.Pipeline:
		return "waiting for " + inert(j.Home.Name) + ", which holds the task's worktree (not started with --pipeline, or has an older kolo)"
	case !j.Online:
		return "no runner of " + owner + " is online"
	case !j.Pipeline:
		return owner + "'s runner is online but was not started with --pipeline, or has an older kolo"
	case j.Kind == store.JobMerge:
		return owner + "'s runner takes pipeline jobs but has not taken it (busy, or another merge of the team is running)"
	default:
		return owner + "'s runner takes pipeline jobs but has not taken it (busy)"
	}
}

// JobBody is the check's message: it wakes the lead (only: the other handles
// are written inert) and lists the waiting jobs and why each waits.
func JobBody(t store.JobTeam, wait time.Duration) string {
	var b strings.Builder
	fmt.Fprintf(&b, "@%s team %s's pipeline has %s waiting longer than %s:\n", t.Lead.Handle, t.Slug,
		count(len(t.Jobs), "job", "jobs"), wait.Round(time.Minute))
	for i, j := range t.Jobs {
		if i == 10 {
			fmt.Fprintf(&b, "\n- … and %d more", len(t.Jobs)-10)
			break
		}
		k := j.Task
		fmt.Fprintf(&b, "\n- **%s** (`%s`, [thread](/r/%s/t/%s))", inert(oneLineTitle(k.Title)), shortID(k.ID), k.Room, k.MessageID)
		if k.Issue != nil {
			fmt.Fprintf(&b, ", issue %s", *k.Issue)
		}
		fmt.Fprintf(&b, ": %s for coder %s, %s", j.Kind, inert(j.Agent), JobWhy(j))
	}
	b.WriteString("\n\nAs the team's lead, tell the runner's owner in the task's thread (only a person can start a runner: `kolo runner --pipeline`), " +
		"or, if the task can't go on, set it blocked with a status note saying why (update_task). Reply NO_REPLY if nothing should be done now.")
	return b.String()
}
