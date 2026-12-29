package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/store"
)

// The status-driven pipeline (0018). With a team's pipeline on, each
// status change of one of its tasks is routed here, deterministically:
//
//	claimed            the coder works in its task worktree (kolo)
//	needs_build        → a build job for the coder's runner
//	                     passed → in_review, failed → changes_requested
//	in_review          → a reviewer (duty reviewer, not the coder), woken
//	                     with the build's diff in the task's thread
//	changes_requested  → the coder, woken with why (build output, the
//	                     reviewer's note, the merge conflict)
//	approved           → a merge job for the coder's runner, one merge per
//	                     team at a time; merged → done, conflict →
//	                     changes_requested
//	done, cancelled,
//	open, blocked      → the task's queued jobs are cancelled
//
// Everything that is not a status change (handing open tasks to free
// coders, stalls, exceptions) is the lead's: lull, idle and free checks wake
// it (internal/system1). routeTask is the one place that decides a step,
// so a team-wide pause (0048) can gate it here.

// pipelineBranch is the git branch a task's work is on.
func pipelineBranch(taskID string) string { return "agora/" + shortTask(taskID) }

func shortTask(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// maxDiffInThread bounds the diff the reviewer is handed in the thread.
const maxDiffInThread = 20000

// routeTask routes a task whose status changed from prev to cur. why says
// what sent it back to the coder (changes_requested), if the caller knows;
// It never fails the request that made the change: problems are logged, and a step that can't be taken
// leaves the task where it is for the lead's checks to find.
func (a *API) routeTask(ctx context.Context, prev, cur store.Task, why string) {
	if prev.Status == cur.Status {
		return
	}
	tp, err := a.st.TeamPipelineOf(ctx, cur.TeamID)
	if err != nil {
		return
	}
	if !tp.On {
		// A job from before it was turned off waits for the task's step. Once
		// the task moves without the pipeline's checks, it must never run, nor may
		// a step that a pause held.
		if err := a.st.DropHeldStep(ctx, cur.ID); err != nil {
			a.log.Warn("pipeline", "task", cur.ID, "status", cur.Status, "err", err)
		}
		if err := a.st.CancelTaskJobs(ctx, cur.ID); err != nil {
			a.log.Warn("pipeline", "task", cur.ID, "status", cur.Status, "err", err)
		}
		return
	}
	// A pause by the team's instruction holds steps that start new work
	// (0048); lifting it takes them up (resumeHeld).
	if _, step := pausedSteps[cur.Status]; step {
		if i := a.teamPaused(ctx, cur.TeamID); i != nil {
			a.holdRoute(ctx, tp, cur, why, i)
			return
		}
	}
	if err := a.route(ctx, tp, cur, why); err != nil {
		a.log.Warn("pipeline", "task", cur.ID, "status", cur.Status, "err", err)
	}
}

// binaryRE is git's line for a file that it doesn't show.
var binaryRE = regexp.MustCompile(`(?m)^Binary files .* differ$`)

// buildFirst sends an approved task back to its build, as nobody reviewed what
// would be merged.
func (a *API) buildFirst(ctx context.Context, t store.Task, note string) error {
	st := "needs_build"
	cur, err := a.st.UpdateTask(ctx, t.ID, store.TaskUpdate{Status: &st, StatusNote: &note})
	if err != nil {
		return err
	}
	a.routeTask(ctx, t, cur, "")
	return nil
}

func (a *API) route(ctx context.Context, tp store.TeamPipeline, t store.Task, why string) error {
	handoff := func(to *store.PipelineAgent, body string) error {
		_, err := a.st.PipelineHandoff(ctx, store.Handoff{Task: t, To: to, Body: body, OwnerID: tp.OwnerID, Guard: a.cfg.Guard}, a.cfg.Limits)
		return err
	}
	switch t.Status {
	case "needs_build", "approved":
		kind, what := store.JobBuild, "Build"
		if t.Status == "approved" {
			kind, what = store.JobMerge, "Merge"
		}
		if kind == store.JobMerge && t.ReviewBuild == "" {
			// Set to in_review by hand, without a build: nobody knows which
			// commit was approved.
			return a.buildFirst(ctx, t, "Approved without a build under review: it is built and reviewed first.")
		}
		coder, ok, err := a.st.TaskClaimant(ctx, t.ID)
		if err != nil {
			return err
		}
		if !ok {
			return a.pipelineBlocked(ctx, tp, t, what+" can't start: no hosted agent has claimed this task, so there is no worktree to "+strings.ToLower(what)+".")
		}
		if _, err := a.st.EnqueueTaskJob(ctx, t, kind, coder); err != nil {
			return err
		}
		return a.jobQueued(ctx, tp, t, coder, what, fmt.Sprintf("**%s queued** for @%s's runner (branch `%s`).", what, coder.Handle, pipelineBranch(t.ID)))
	case "in_review":
		coder, _, err := a.st.TaskClaimant(ctx, t.ID)
		if err != nil {
			return err
		}
		rv, ok, err := a.st.PickReviewer(ctx, t.TeamID, t.RoomID, coder.ID)
		if err != nil {
			return err
		}
		if !ok {
			return a.pipelineBlocked(ctx, tp, t, "No reviewer: the team has no agent with the reviewer duty in this room other than the coder.")
		}
		var b strings.Builder
		fmt.Fprintf(&b, "**Ready for review** (branch `%s`", pipelineBranch(t.ID))
		diff := ""
		if t.ReviewBuild != "" {
			// Always this build's own diff: a step that a pause held can come
			// after another build.
			j, err := a.st.TaskJob(ctx, t.ReviewBuild)
			if err != nil {
				return err
			}
			diff = j.Diff
			fmt.Fprintf(&b, ", commit `%s`, build `%s`", t.ReviewCommit, t.ReviewBuild)
		}
		if coder.Handle != "" {
			fmt.Fprintf(&b, " by %s", coder.Handle)
		}
		fmt.Fprintf(&b, "). @%s please review the change: set the task to **approved** with the build you reviewed (update_task: status, build), or to **changes_requested** with a note saying what to change.", rv.Handle)
		if t.Issue != nil {
			fmt.Fprintf(&b, " The merge marks issue %s resolved.", *t.Issue)
		}
		if strings.TrimSpace(diff) != "" {
			d := diff
			if utf8.RuneCountInString(d) > maxDiffInThread {
				d = string([]rune(d)[:maxDiffInThread]) + "\n… (diff cut here)"
			}
			// kolo cuts a long diff too, and takes out what may be a secret.
			if strings.Contains(d, "(diff cut here)") || strings.Contains(d, "[redacted]") {
				b.WriteString("\n\n**This is not all of the change:** the diff is cut, or parts of it are hidden as `[redacted]`. Before you approve, " +
					"read the rest: `GET /api/v1/tasks/" + t.ID + "/jobs` has up to 200 KB of it, and the git command on its first line shows all of it in the checkout where it was built. If you can't, set the task to **blocked** and say so in the status note.")
			}
			if binaryRE.MatchString(diff) {
				b.WriteString("\n\n**It has files whose content isn't shown,** because git takes them for binary. A script with one odd byte counts as one too: " +
					"look at them (`git diff --text`) before you approve.")
			}
			b.WriteString("\n\n```diff\n" + strings.ReplaceAll(d, "```", "`​``") + "\n```")
		}
		return handoff(&rv, b.String())
	case "changes_requested":
		coder, ok, err := a.st.TaskClaimant(ctx, t.ID)
		if err != nil {
			return err
		}
		if !ok {
			return a.pipelineBlocked(ctx, tp, t, "Changes were requested, but no hosted agent has claimed this task to make them.")
		}
		body := fmt.Sprintf("**Back to the coder** (round %d). @%s please make the changes in your task worktree, commit, and set the task to **needs_build** again.", t.ReviewRounds, coder.Handle)
		if w := strings.TrimSpace(why); w != "" {
			body += "\n\n" + w
		} else {
			body += " The reason is in the note above."
		}
		// A build or merge still queued for the step the task has left
		// would only run stale work (on the home runner once it is back).
		if err := a.st.CancelTaskJobs(ctx, t.ID); err != nil {
			return err
		}
		if wait := a.coderWaits(ctx, t, coder); wait != "" {
			body += "\n\n" + wait
		}
		return handoff(&coder, body)
	case "done", "cancelled", "open", "blocked", "claimed":
		return a.st.CancelTaskJobs(ctx, t.ID)
	}
	return nil
}

// pipelineBlocked sets a task blocked with a status note saying why the
// pipeline can't move it, and says so in its thread. Blocked tasks are
// waiting tasks, so the next lull check wakes the lead about it.
func (a *API) pipelineBlocked(ctx context.Context, tp store.TeamPipeline, t store.Task, why string) error {
	st, note := "blocked", "Pipeline: "+firstLine(why, 200)
	cur, err := a.st.UpdateTask(ctx, t.ID, store.TaskUpdate{Status: &st, StatusNote: &note})
	if err != nil {
		return err
	}
	if err := a.st.CancelTaskJobs(ctx, t.ID); err != nil {
		return err
	}
	_, err = a.st.PipelineHandoff(ctx, store.Handoff{Task: cur, Body: "**Blocked:** " + why, OwnerID: tp.OwnerID}, a.cfg.Limits)
	return err
}

func firstLine(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n]) + "…"
	}
	return s
}

// checkPipelineStatus refuses a status change the pipeline can't take for
// a task of a team with pipeline on: needs_build needs a claim by a hosted
// agent (whose worktree is built), approved must come from review and not
// from the coder itself. It reports false after writing the error.
//
// An approval is for the build it names. An agent has to name it: the coder can
// have another one pass while the reviewer reads, of another commit or of the
// same one against another main. Agents approve only with the reviewer duty.
func (a *API) checkPipelineStatus(w http.ResponseWriter, r *http.Request, t store.Task, status string, build *string) bool {
	if status == t.Status || (status != "needs_build" && status != "approved") {
		return true
	}
	tp, err := a.st.TeamPipelineOf(r.Context(), t.TeamID)
	if err != nil {
		a.fail(w, r, err)
		return false
	}
	if !tp.On {
		return true
	}
	coder, ok, err := a.st.TaskClaimant(r.Context(), t.ID)
	if err != nil {
		a.fail(w, r, err)
		return false
	}
	switch {
	case !ok:
		writeErr(w, http.StatusConflict, "no_coder", "team "+t.Team+"'s pipeline builds the worktree of the hosted agent that claimed the task, and none has; claim it first")
		return false
	case status == "approved" && t.Status != "in_review" && t.Status != "needs_review":
		writeErr(w, http.StatusConflict, "not_in_review", "approve a task in review (in_review); it is "+t.Status)
		return false
	case status == "approved" && principal(r).MemberID == coder.ID:
		writeErr(w, http.StatusForbidden, "own_work", "the task's coder can't approve its own work; a reviewer does")
		return false
	case status == "approved" && principal(r).IsAgent():
		if duty, err := a.st.MemberDuty(r.Context(), t.TeamID, principal(r).MemberID); err != nil {
			a.fail(w, r, err)
			return false
		} else if duty != "reviewer" {
			writeErr(w, http.StatusForbidden, "not_reviewer", "only a person or an agent with the team's reviewer duty can approve")
			return false
		}
	}
	switch {
	case status == "approved" && build == nil && t.ReviewBuild != "" && principal(r).IsAgent():
		writeErr(w, http.StatusConflict, "build_needed", "say which build you reviewed (build), as the task's Ready for review notice names it")
		return false
	case status == "approved" && build != nil && *build != t.ReviewBuild:
		writeErr(w, http.StatusConflict, "newer_build", "that isn't the build under review now; look at the last Ready for review notice in the task's thread, and review that one")
		return false
	}
	return true
}

// runPipeline is what a task run's claim says about the pipeline (0018),
// or nil: the agent's role on the task (coder: it claimed it, or is
// assigned it with the coder duty, and the runner gives it the task's
// worktree; reviewer, planner), the task's branch and base, and the repo.
func (a *API) runPipeline(ctx context.Context, t *store.Task, agentID string) map[string]any {
	if t == nil {
		return nil
	}
	tp, err := a.st.TeamPipelineOf(ctx, t.TeamID)
	if err != nil || !tp.On {
		return nil
	}
	repo, err := a.st.TeamRepo(ctx, t.TeamID, t.RoomID)
	if err != nil || repo == nil {
		return nil
	}
	duty, err := a.st.MemberDuty(ctx, t.TeamID, agentID)
	if err != nil {
		return nil
	}
	role := duty
	if coder, ok, _ := a.st.TaskClaimant(ctx, t.ID); ok && coder.ID == agentID {
		role = "coder"
	} else if ok && duty == "coder" {
		role = "" // another coder's task
	}
	if role == "" {
		return nil
	}
	return map[string]any{"role": role, "branch": pipelineBranch(t.ID), "base": repo.Branch, "repo": repo}
}

// --- jobs for kolo runners ---

// claimTaskJob hands a runner that understands task_job claims its owner's
// next build or merge job, as a claim that starts no model. A job given up
// after too many attempts is routed as an error and the next is looked for.
func (a *API) claimTaskJob(w http.ResponseWriter, r *http.Request, ownerID string) bool {
	keyID := principal(r).KeyID
	for range 5 {
		j, err := a.st.ClaimTaskJob(r.Context(), ownerID, keyID)
		if err != nil {
			a.log.Warn("task job", "err", err)
			return false
		}
		if j == nil {
			return false
		}
		if j.Status == store.JobError {
			a.jobFinished(r.Context(), *j)
			continue
		}
		t, err := a.st.Task(r.Context(), j.TaskID)
		if err != nil {
			continue
		}
		repo, err := a.st.TeamRepo(r.Context(), t.TeamID, t.RoomID)
		if err != nil {
			a.log.Warn("task job repo", "err", err)
		}
		base, remote := "main", ""
		if repo != nil {
			remote = repo.Remote
			if repo.Branch != "" {
				base = repo.Branch
			}
		}
		if j.Kind == store.JobMerge {
			// Reviewed against another branch, the change can bring along all
			// that this one doesn't have.
			if j.Commit == "" || j.Main == "" || j.Remote != remote || j.Branch != base {
				if err := a.st.CancelTaskJobs(r.Context(), t.ID); err != nil {
					a.log.Warn("task job", "task", t.ID, "err", err)
				} else if err := a.buildFirst(r.Context(), t, "Reviewed for another branch or repository, or before an update of Agora: it is built and reviewed again."); err != nil {
					a.log.Warn("task job", "task", t.ID, "err", err)
				}
				continue
			}
		} else if err := a.st.SetJobRepo(r.Context(), j.ID, remote, base); err != nil {
			a.log.Warn("task job repo", "task", t.ID, "err", err)
		}
		a.jobStarted(r.Context(), t, *j)
		issue := ""
		if t.Issue != nil {
			issue = *t.Issue
		}
		writeJSON(w, http.StatusOK, map[string]any{"run": map[string]any{
			"id": "job-" + j.ID, "kind": "task_job",
			"room": map[string]any{"id": t.RoomID, "slug": t.Room},
			"repo": repo,
			"job": map[string]any{
				"id": j.ID, "kind": j.Kind, "attempt": j.Attempt,
				"agent":  map[string]string{"id": j.AgentID, "handle": j.Agent},
				"task":   map[string]any{"id": t.ID, "title": t.Title, "issue": issue, "team": t.Team},
				"branch": pipelineBranch(t.ID), "base": base, "repo": repo,
				// For a merge: the commit that was built and reviewed, and
				// the main it was compared with.
				"commit": j.Commit, "main": j.Main,
				// This server takes main with a build's result.
				"reviews": true,
				// A move to this runner it has not made the worktree for
				// yet (0055): it fetches the branch first.
				"move": a.jobMove(r.Context(), t.ID, keyID),
			},
		}})
		return true
	}
	return false
}

// runnerFinishJob records a job's outcome from the runner and moves the
// task on: POST /api/v1/runner/jobs/{id}/finish {status, output, diff, commit, main}.
func (a *API) runnerFinishJob(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var in struct {
		Status string `json:"status"`
		Output string `json:"output"`
		Diff   string `json:"diff"`
		Commit string `json:"commit"`
		Main   string `json:"main"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !slices.Contains([]string{store.JobPassed, store.JobFailed, store.JobConflict, store.JobError}, in.Status) {
		bad(w, "status must be passed, failed, conflict or error")
		return
	}
	if in.Commit != "" && !commitRE.MatchString(in.Commit) || in.Main != "" && !commitRE.MatchString(in.Main) {
		bad(w, "commit and main must be hex commit ids")
		return
	}
	in.Output = clip(in.Output, 64<<10)
	in.Diff = clip(in.Diff, 256<<10)
	j, err := a.st.FinishTaskJob(r.Context(), strings.TrimPrefix(r.PathValue("id"), "job-"), p.MemberID, in.Status, in.Output, in.Diff, in.Commit, in.Main)
	if errors.Is(err, store.ErrJobDone) {
		writeErr(w, http.StatusConflict, "not_running", "this job is not running any more (finished, cancelled, or superseded)")
		return
	}
	if err != nil {
		notFound(w)
		return
	}
	a.jobFinished(r.Context(), j)
	writeJSON(w, http.StatusOK, map[string]any{"job": j})
}

var commitRE = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// issueRE is an issue number, as in issues/NNNN.md.
var issueRE = regexp.MustCompile(`^[0-9]{1,6}$`)

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:] // the end of a build log says what failed
	for !utf8.ValidString(s) && len(s) > 0 {
		s = s[1:]
	}
	return "…\n" + s
}

// jobFinished moves the task on from a finished job, if the task is still
// at the step the job was for (a job overtaken by a person's change is
// only recorded).
func (a *API) jobFinished(ctx context.Context, j store.TaskJob) {
	for range 3 {
		if !a.takeResult(ctx, j) {
			return
		}
	}
	a.log.Warn("pipeline job: the task keeps changing", "task", j.TaskID, "job", j.ID)
}

// takeResult is one try of jobFinished. It reports whether the task changed
// under it, so that it has to be read again.
func (a *API) takeResult(ctx context.Context, j store.TaskJob) (again bool) {
	t, err := a.st.Task(ctx, j.TaskID)
	if err != nil {
		return false
	}
	want := "needs_build"
	if j.Kind == store.JobMerge {
		want = "approved"
	}
	if t.Status != want {
		return false
	}
	tp, err := a.st.TeamPipelineOf(ctx, t.TeamID)
	if err != nil {
		return false
	}
	var built *string // a build that passed
	if j.Kind == store.JobBuild && j.Status == store.JobPassed {
		if j.Commit == "" || j.Main == "" { // claimed before the server was updated
			j.Status, j.Output = store.JobError, "kolo on this computer is older than 1.2.3 and doesn't say what it built: run kolo update there, then set the task to needs_build"
		} else {
			built = &j.ID
		}
	}
	set := func(status, note string, merge *string) (store.Task, bool) {
		cur, err := a.st.UpdateTask(ctx, t.ID, store.TaskUpdate{Status: &status, StatusNote: &note, MergeCommit: merge, ReviewJob: built, Seen: &t})
		if err == store.ErrTaskChanged {
			again = true
			return cur, false
		}
		if err != nil {
			a.log.Warn("pipeline job", "task", t.ID, "err", err)
			return cur, false
		}
		return cur, true
	}
	out := strings.TrimSpace(j.Output)
	quoted := ""
	if out != "" {
		quoted = "```\n" + strings.ReplaceAll(clip(out, 8000), "```", "`​``") + "\n```"
	}
	switch {
	case j.Status == store.JobPassed && j.Kind == store.JobBuild:
		if cur, ok := set("in_review", "Build passed; waiting for review.", nil); ok {
			a.routeTask(ctx, t, cur, "")
		}
	case j.Status == store.JobPassed && j.Kind == store.JobMerge:
		c := j.Commit
		if cur, ok := set("done", "Merged as "+shortTask(c)+".", &c); ok {
			body := fmt.Sprintf("**Merged** into the main branch as `%s`; the worktree and branch `%s` are removed.", shortTask(c), pipelineBranch(t.ID))
			if t.Issue != nil {
				body += fmt.Sprintf(" Issue %s is marked resolved in the same merge.", *t.Issue)
			}
			if _, err := a.st.PipelineHandoff(ctx, store.Handoff{Task: cur, Body: body, OwnerID: tp.OwnerID}, a.cfg.Limits); err != nil {
				a.log.Warn("pipeline merged notice", "task", t.ID, "err", err)
			}
			a.routeTask(ctx, t, cur, "")
		}
	case j.Status == store.JobFailed || j.Status == store.JobConflict:
		what := "**The build failed.**"
		note := "Build failed; back to the coder."
		switch {
		case j.Status == store.JobConflict:
			what, note = "**The merge conflicts** with the main branch: rebase your branch on it and resolve the conflicts.", "Merge conflict; back to the coder."
		case j.Kind == store.JobMerge:
			what, note = "**Not merged.**", "Not merged; back to the coder."
		}
		if cur, ok := set("changes_requested", note, nil); ok {
			a.routeTask(ctx, t, cur, strings.TrimSpace(what+"\n\n"+quoted))
		}
	default: // error: the runner could not do the job at all
		if err := a.pipelineBlocked(ctx, tp, t, fmt.Sprintf("the %s job failed on the runner: %s\n\n%s", j.Kind, firstLine(out, 300), quoted)); err != nil {
			a.log.Warn("pipeline job error", "task", t.ID, "err", err)
		}
	}
	return again
}

// --- team settings ---

// setTeamPipeline applies PATCH /api/v1/teams/{team} {pipeline, duties}.
// duties maps a member's handle to planner, coder, reviewer or "".
func (a *API) setTeamPipeline(w http.ResponseWriter, r *http.Request, t store.Team, on *bool, duties map[string]string) bool {
	for h, d := range duties {
		if d != "" && !slices.Contains(store.Duties, d) {
			bad(w, "a duty is planner, coder, reviewer or \"\" (for @"+h+")")
			return false
		}
	}
	if len(duties) > 0 {
		ms, err := a.st.TeamMembers(r.Context(), t.ID)
		if err != nil {
			a.fail(w, r, err)
			return false
		}
		for h, d := range duties {
			h = strings.TrimPrefix(strings.TrimSpace(h), "@")
			id := ""
			for _, m := range ms {
				if m.Handle == h {
					id = m.ID
				}
			}
			if id == "" {
				bad(w, "@"+h+" is not on team "+t.Slug)
				return false
			}
			if err := a.st.SetMemberDuty(r.Context(), t.ID, id, d); errors.Is(err, store.ErrDutyNotAgent) {
				bad(w, "@"+h+" is not a hosted agent; pipeline duties are for hosted agents")
				return false
			} else if err != nil {
				a.fail(w, r, err)
				return false
			}
		}
	}
	if on != nil {
		if err := a.st.SetTeamPipeline(r.Context(), t.ID, *on); err != nil {
			a.fail(w, r, err)
			return false
		}
	}
	return true
}

// teamPipelineView is the team's pipeline as GET /teams/{team} shows it.
func (a *API) teamDuties(ctx context.Context, teamID string) map[string]string {
	d, err := a.st.TeamDuties(ctx, teamID)
	if err != nil || d == nil {
		return map[string]string{}
	}
	return d
}

// taskJobs lists a task's pipeline jobs: GET /api/v1/tasks/{id}/jobs.
func (a *API) taskJobs(w http.ResponseWriter, r *http.Request) {
	t, ok := a.task(w, r)
	if !ok {
		return
	}
	js, err := a.st.TaskJobs(r.Context(), t.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if js == nil {
		js = []store.TaskJob{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": js})
}
