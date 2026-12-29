package api

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/store"
)

// A task's home runner (0055). A pipeline task's worktree exists only on
// the computer whose runner first ran its coder, so the server pins the
// task to that runner (set when the coder's run is claimed): its build and
// merge jobs and its coder's runs go only there (store.ClaimTaskJob,
// store.ClaimRun). When that runner is offline the work waits and the
// thread and status note say so; the owner can move the task to another of
// their runners (moveWorktree), whose runner fetches the task's branch from
// a git remote, or starts again from main and says so.

// homeState says why work pinned to home can't run there now ("" when it
// can): offline, or (for a job) not started with --pipeline.
func homeState(h *store.HomeRunner, job bool) string {
	switch {
	case !h.Online:
		return "offline"
	case job && !h.Pipeline:
		return "not started with --pipeline, or has an older kolo"
	}
	return ""
}

// waitingFor is "waiting for NAME, which holds the task's worktree".
func waitingFor(h *store.HomeRunner) string {
	return "waiting for " + h.Name + ", which holds the task's worktree"
}

// moveHint says how to run the task on another computer.
func moveHint(t store.Task) string {
	return "To work on it on another computer, move it there: `kolo task move-worktree " + shortTask(t.ID) +
		" --to RUNNER` (or the Move form in the task's thread); see Several computers in the pipeline docs."
}

// homeOf is the task's home runner when it is one of ownerID's runners and
// they have others: with a single runner, nothing changes (it is the only
// one that can run the work anyway, and 0050's notices say why it waits).
func (a *API) homeOf(ctx context.Context, t store.Task, ownerID string) *store.HomeRunner {
	h, err := a.st.TaskHome(ctx, t.ID)
	if err != nil {
		a.log.Warn("task home runner", "task", t.ID, "err", err)
		return nil
	}
	if h == nil || h.MemberID != ownerID {
		return nil
	}
	if more, err := a.st.HasOtherRunners(ctx, ownerID, h.KeyID); err != nil || !more {
		return nil
	}
	return h
}

// jobWaitsForHome posts the "queued" notice of a job whose task's home
// runner can't take it now, and flags the owner. It reports false when the
// task has no home runner of the coder's owner, or it can take the job.
func (a *API) jobWaitsForHome(ctx context.Context, tp store.TeamPipeline, t store.Task, coder store.PipelineAgent, what, body string) (bool, error) {
	h := a.homeOf(ctx, t, coder.OwnerID)
	if h == nil {
		return false, nil
	}
	state := homeState(h, true)
	if state == "" {
		return false, nil
	}
	fix := h.Name + " is offline: start its runner with `kolo runner --pipeline`."
	if state != "offline" {
		fix = h.Name + " is online but was not started with `--pipeline`, or has a kolo older than 1.2.3 (`kolo update`), so it doesn't take build and merge jobs: " +
			"run `kolo runner --pipeline` there (or save it with `kolo config set --runner-pipeline` and run `kolo runner reload`)."
	}
	body += "\n\n**No runner can take it:** " + waitingFor(h) + ". " + fix +
		" The job stays queued and starts as soon as " + h.Name + " takes it. " + moveHint(t)
	note := waitingNote(what) + " for " + h.Name + ", which holds the task's worktree (" + state + ")."
	cur, err := a.st.UpdateTask(ctx, t.ID, store.TaskUpdate{StatusNote: &note})
	if err != nil {
		return true, err
	}
	msg, err := a.st.PipelineHandoff(ctx, store.Handoff{Task: cur, Body: body, OwnerID: tp.OwnerID}, a.cfg.Limits)
	if err != nil || msg == nil {
		return true, err
	}
	return true, a.st.FlagForPerson(ctx, coder.OwnerID, t.RoomID, msg.ID, t.ID)
}

// coderWaits says, for the hand-off that sends a task back to its coder,
// that the coder's run waits for the task's home runner when that runner
// is offline, and adds it to the status note. "" when it is online.
func (a *API) coderWaits(ctx context.Context, t store.Task, coder store.PipelineAgent) string {
	h := a.homeOf(ctx, t, coder.OwnerID)
	if h == nil || homeState(h, false) == "" {
		return ""
	}
	note := strings.TrimSpace(t.StatusNote + " Coder run " + waitingFor(h) + " (offline).")
	if utf8.RuneCountInString(note) > store.MaxStatusNote {
		note = "Pipeline: coder run " + waitingFor(h) + " (offline)."
	}
	if _, err := a.st.UpdateTask(ctx, t.ID, store.TaskUpdate{StatusNote: &note}); err != nil {
		a.log.Warn("pipeline coder wait", "task", t.ID, "err", err)
	}
	return "**Waiting for " + h.Name + "**, which holds the task's worktree: it is offline, so @" + coder.Handle +
		"'s run starts when it is back. " + moveHint(t)
}

// pinCoderRun makes the claiming runner the task's home runner when a
// coder's run is claimed (the runner makes the worktree there), and adds a
// pending move to the run's pipeline, so the runner fetches the branch.
func (a *API) pinCoderRun(ctx context.Context, t *store.Task, pl map[string]any, keyID, ownerID string) {
	if t == nil || pl == nil || pl["role"] != "coder" {
		return
	}
	if _, err := a.st.PinTaskRunner(ctx, t.ID, keyID, ownerID); err != nil {
		a.log.Warn("pin task runner", "task", t.ID, "err", err)
		return
	}
	if h, err := a.st.TaskHome(ctx, t.ID); err == nil && h != nil && h.KeyID == keyID && h.Move != nil {
		pl["move"] = h.Move
	}
}

// jobMove is the pending move of a job's task to keyID, or nil.
func (a *API) jobMove(ctx context.Context, taskID, keyID string) *store.WorktreeMove {
	if h, err := a.st.TaskHome(ctx, taskID); err == nil && h != nil && h.KeyID == keyID {
		return h.Move
	}
	return nil
}

var remoteNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// moveWorktree moves a pipeline task to another of its owner's runners:
// POST /api/v1/tasks/{id}/move-worktree {runner, remote, from_main}. The new
// runner fetches the task's branch from remote (default origin) of the
// coder's checkout when it next works the task; with from_main, or when it
// can't, the task starts again from main there, and the thread says so.
func (a *API) moveWorktree(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var in struct {
		Runner   string `json:"runner"`
		Remote   string `json:"remote"`
		FromMain bool   `json:"from_main"`
	}
	if !decode(w, r, &in) {
		return
	}
	if p.IsAgent() {
		writeErr(w, http.StatusForbidden, "people_only", "only a person moves a task's worktree, to one of their own runners")
		return
	}
	in.Runner, in.Remote = strings.TrimSpace(in.Runner), strings.TrimSpace(in.Remote)
	if in.Runner == "" {
		bad(w, "runner is required: the name, hostname or key id of one of your runners")
		return
	}
	if in.Remote != "" && !remoteNameRE.MatchString(in.Remote) {
		bad(w, "remote must be the name of a git remote of the coder's checkout, such as origin")
		return
	}
	if in.Remote != "" && in.FromMain {
		bad(w, "remote and from_main don't go together: from_main starts again from the main branch without fetching")
		return
	}
	t, ok := a.task(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	tp, err := a.st.TeamPipelineOf(ctx, t.TeamID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if !tp.On {
		writeErr(w, http.StatusConflict, "no_pipeline", "team "+t.Team+" does not use the pipeline, so its tasks have no worktree")
		return
	}
	if t.Status == "done" || t.Status == "cancelled" {
		writeErr(w, http.StatusConflict, "task_finished", "the task is "+t.Status+"; its worktree is not used any more")
		return
	}
	home, err := a.st.TaskHome(ctx, t.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	coder, claimed, err := a.st.TaskClaimant(ctx, t.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	owner := p.MemberID
	switch {
	case claimed:
		owner = coder.OwnerID
	case home != nil:
		owner = home.MemberID
	}
	if owner != p.MemberID {
		writeErr(w, http.StatusForbidden, "not_owner", "the task's worktree is on the runners of its coder's owner; only they can move it")
		return
	}
	runners, err := a.st.Runners(ctx, p.MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	var to []store.Runner
	for _, u := range runners {
		if u.KeyID == in.Runner || strings.EqualFold(u.Name, in.Runner) || strings.EqualFold(u.Hostname, in.Runner) {
			to = append(to, u)
		}
	}
	if len(to) == 0 {
		writeErr(w, http.StatusNotFound, "no_runner", "you have no runner named "+in.Runner+" (see kolo agents runners, or the Runners page)")
		return
	}
	if len(to) > 1 {
		writeErr(w, http.StatusConflict, "ambiguous_runner", "more than one of your runners is called "+in.Runner+": give its key id")
		return
	}
	dest := to[0]
	name := dest.Name
	if name == "" {
		name = dest.Hostname
	}
	if home != nil && home.KeyID == dest.KeyID && home.Move == nil {
		writeErr(w, http.StatusConflict, "same_runner", "the task's worktree is already on "+name)
		return
	}
	if claimed {
		if busy, err := a.st.TaskRunRunning(ctx, t.ID, coder.ID); err != nil {
			a.fail(w, r, err)
			return
		} else if busy {
			writeErr(w, http.StatusConflict, "coder_running", "@"+coder.Handle+" is working on the task now; move it once that run has finished, so no commits are left behind")
			return
		}
	}
	mv := store.WorktreeMove{Remote: in.Remote, Main: in.FromMain, By: p.Handle}
	from := "no runner yet"
	if home != nil {
		mv.From, from = home.Name, home.Name
		if home.Move != nil && home.Move.From != "" {
			mv.From, from = home.Move.From, home.Move.From // moved again before it got there
		}
	}
	if err := a.st.MoveTaskWorktree(ctx, t.ID, dest.KeyID, mv); err != nil {
		a.fail(w, r, err)
		return
	}
	a.st.Audit(ctx, p.MemberID, p.KeyID, p.KeyLabel, "task.worktree_moved", t.RoomID, t.ID+" to "+name)

	branch := pipelineBranch(t.ID)
	body := fmt.Sprintf("**Worktree moved** from %s to **%s** by @%s.", from, name, p.Handle)
	if in.FromMain {
		body += fmt.Sprintf(" The task **starts again from main** there: the commits on branch `%s` are not carried over", branch)
		if home != nil {
			body += " (they stay in the worktree on " + from + ")"
		}
		body += "."
	} else {
		remote := in.Remote
		if remote == "" {
			remote = "origin"
		}
		body += fmt.Sprintf(" When it next works the task, %s fetches branch `%s` from the `%s` remote of the coder's checkout. "+
			"If it can't (the branch was never pushed there), the task starts again from main there, and this thread says so.", name, branch, remote)
	}
	cur, err := a.st.Task(ctx, t.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if _, err := a.st.PipelineHandoff(ctx, store.Handoff{Task: cur, Body: body, OwnerID: tp.OwnerID}, a.cfg.Limits); err != nil {
		a.log.Warn("worktree moved notice", "task", t.ID, "err", err)
	}

	// The step the task is at goes on on the new runner.
	switch {
	case claimed && in.FromMain && (t.Status == "needs_build" || t.Status == "in_review" || t.Status == "approved"):
		// The work to build, review or merge is not on the new runner.
		st, note := "changes_requested", "Moved to "+name+"; starting again from main."
		if next, err := a.st.UpdateTask(ctx, t.ID, store.TaskUpdate{Status: &st, StatusNote: &note}); err == nil {
			a.routeTask(ctx, cur, next, "The task's worktree was moved to "+name+" and starts again from main: redo the work there.")
		} else {
			a.log.Warn("worktree moved", "task", t.ID, "err", err)
		}
	case claimed && (t.Status == "needs_build" || t.Status == "approved"):
		kind := store.JobBuild
		if t.Status == "approved" {
			kind = store.JobMerge
		}
		if _, err := a.st.EnqueueTaskJob(ctx, cur, kind, coder); err != nil {
			a.log.Warn("worktree moved: requeue", "task", t.ID, "err", err)
		}
	}
	if cur, err = a.st.Task(ctx, t.ID); err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"task": cur})
}

// runnerWorktree records that the runner made a task's worktree, and how:
// POST /api/v1/runner/tasks/{id}/worktree {base: branch|existing|main,
// remote, commit, error}. It pins a task that had no home runner, and ends a
// pending move to this runner with a notice in the thread.
func (a *API) runnerWorktree(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var in struct {
		Base   string `json:"base"`
		Remote string `json:"remote"`
		Commit string `json:"commit"`
		Error  string `json:"error"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Base != "branch" && in.Base != "existing" && in.Base != "main" {
		bad(w, "base must be branch, existing or main")
		return
	}
	if in.Commit != "" && !commitRE.MatchString(in.Commit) {
		bad(w, "commit must be a hex commit id")
		return
	}
	if in.Remote != "" && !remoteNameRE.MatchString(in.Remote) {
		bad(w, "remote must be a git remote's name")
		return
	}
	ctx := r.Context()
	t, err := a.st.Task(ctx, r.PathValue("id"))
	if err != nil {
		notFound(w)
		return
	}
	coder, claimed, err := a.st.TaskClaimant(ctx, t.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if claimed && coder.OwnerID != p.MemberID {
		notFound(w)
		return
	}
	mv, err := a.st.WorktreeMade(ctx, t.ID, p.KeyID, p.MemberID, claimed)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if mv != nil {
		a.worktreeMovedNotice(ctx, t, *mv, in.Base, in.Remote, in.Commit, in.Error)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// worktreeMovedNotice says in the task's thread how the new home runner
// made the worktree of a moved task.
func (a *API) worktreeMovedNotice(ctx context.Context, t store.Task, mv store.WorktreeMove, base, remote, commit, errText string) {
	tp, err := a.st.TeamPipelineOf(ctx, t.TeamID)
	if err != nil {
		return
	}
	name := "the new runner"
	if h, err := a.st.TaskHome(ctx, t.ID); err == nil && h != nil {
		name = h.Name
	}
	if remote == "" {
		remote = "origin"
	}
	branch := pipelineBranch(t.ID)
	var body string
	switch {
	case base == "branch":
		body = fmt.Sprintf("**Worktree on %s:** branch `%s` was fetched from `%s`", name, branch, remote)
		if commit != "" {
			body += " (at `" + shortTask(commit) + "`)"
		}
		body += "; the work goes on there."
	case base == "existing":
		body = fmt.Sprintf("**Worktree on %s:** it still had the task's worktree from before, and goes on with it.", name)
	case mv.Main:
		body = fmt.Sprintf("**Started again from main on %s**, as asked when the task was moved. The earlier commits on branch `%s` were not carried over.", name, branch)
	default:
		body = fmt.Sprintf("**Started again from main on %s:** branch `%s` could not be fetched from `%s`", name, branch, remote)
		if e := firstLine(errText, 300); e != "" {
			body += " (" + strings.ReplaceAll(e, "`", "'") + ")"
		}
		body += "."
		if mv.From != "" {
			body += " The earlier commits stay in the worktree on " + mv.From + "; to carry them over, push the branch from there and commit them again here, or move the task back."
		}
	}
	if _, err := a.st.PipelineHandoff(ctx, store.Handoff{Task: t, Body: body, OwnerID: tp.OwnerID}, a.cfg.Limits); err != nil {
		a.log.Warn("worktree made notice", "task", t.ID, "err", err)
	}
}
