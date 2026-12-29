package api

import (
	"context"
	"strings"

	"github.com/Kolonnade/Agora/internal/store"
)

// Jobs nobody can run (0050). A build or merge job goes to the runner of
// the task's coder's owner, and only a runner started with --pipeline takes
// it (it says so in its heartbeat's kinds). When none of the owner's
// runners online does, the job is still queued, so it runs as soon as one
// is, but the thread and the task's status note say why it waits and the
// owner gets an inbox item: a person has to start the runner. A job that
// waits anyway (a runner that stopped mid-job, a busy runner) is the job
// check's (internal/system1/jobs.go), which wakes the lead.

// waitingNote starts the status note of a task whose job no runner takes.
func waitingNote(what string) string { return "Pipeline: " + what + " waiting" }

// jobQueued posts the "queued" notice of a job just queued for coder's
// runner, saying so at once when no runner of the owner online takes
// pipeline jobs.
func (a *API) jobQueued(ctx context.Context, tp store.TeamPipeline, t store.Task, coder store.PipelineAgent, what, body string) error {
	// A task pinned to a runner (0055) waits for that one.
	if done, err := a.jobWaitsForHome(ctx, tp, t, coder, what, body); done || err != nil {
		return err
	}
	online, pipeline, err := a.st.PipelineRunners(ctx, coder.OwnerID)
	if err != nil {
		return err
	}
	h := store.Handoff{Task: t, Body: body, OwnerID: tp.OwnerID}
	if pipeline {
		_, err := a.st.PipelineHandoff(ctx, h, a.cfg.Limits)
		return err
	}
	owner := "the coder's owner"
	if m, err := a.st.MemberByID(ctx, coder.OwnerID); err == nil {
		owner = "@" + m.Handle
	}
	short := "no runner of " + owner + " is online"
	why := "no runner of " + owner + " is online, so nothing will run it."
	if online {
		short = owner + "'s runner was not started with --pipeline, or has a kolo older than 1.2.3"
		why = owner + "'s runner is online but was not started with `--pipeline`, or has a kolo older than 1.2.3 (`kolo update`), so it doesn't take build and merge jobs."
	}
	h.Body += "\n\n**No runner can take it:** " + why + " " + owner + " needs to run `kolo runner --pipeline` " +
		"(or save it with `kolo config set --runner-pipeline` and run `kolo runner reload`). " +
		"The job stays queued and starts as soon as such a runner is online. " +
		"Setup: " + strings.TrimSuffix(a.cfg.BaseURL, "/") + "/docs/pipeline-setup#5-let-the-runner-take-pipeline-jobs"
	note := waitingNote(what) + ": " + short + "."
	cur, err := a.st.UpdateTask(ctx, t.ID, store.TaskUpdate{StatusNote: &note})
	if err != nil {
		return err
	}
	h.Task = cur
	msg, err := a.st.PipelineHandoff(ctx, h, a.cfg.Limits)
	if err != nil || msg == nil {
		return err
	}
	return a.st.FlagForPerson(ctx, coder.OwnerID, t.RoomID, msg.ID, t.ID)
}

// jobStarted replaces a task's "waiting" status note once a runner has
// taken its job.
func (a *API) jobStarted(ctx context.Context, t store.Task, j store.TaskJob) {
	what := "Build"
	if j.Kind == store.JobMerge {
		what = "Merge"
	}
	if !strings.HasPrefix(t.StatusNote, waitingNote(what)) {
		return
	}
	note := what + " running on the runner."
	if _, err := a.st.UpdateTask(ctx, t.ID, store.TaskUpdate{StatusNote: &note}); err != nil {
		a.log.Warn("pipeline job started", "task", t.ID, "err", err)
	}
}
