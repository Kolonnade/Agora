package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/issuesync"
)

// The pipeline's runner side (0018). A team with the pipeline on gives
// each task a worktree on the machine of the coder that claimed it, and
// the coder's runner builds, tests and merges it, deterministically (no
// model):
//
//   - Worktree: <dir>/worktrees/<repo>/<task>, made the first time the
//     task's coder runs: a clone of the agent's checkout of the room's
//     repository that shares its objects (git clone --shared), on branch
//     agora/<task>. The coder's CLI works there and its sandbox gets that
//     folder (and read access to the checkout's objects), not the
//     workspace. A clone rather than `git worktree add`: a linked worktree
//     needs write access to the checkout's .git (refs, index, objects),
//     which would let an agent move the main branch itself.
//   - Build (a task_job of kind build, when the task is set needs_build):
//     the runner fetches the task branch into the checkout as
//     refs/agora/<task> (fetching from the clone, never running git inside
//     it, so nothing an agent put in the clone's .git/config or hooks
//     runs), checks it out in a throwaway linked worktree of the checkout
//     and runs the repository's verify script there: the script named
//     "verify" in the checkout's .agora/config.json, approved by the owner
//     with `kolo broker allow` (0022), run from a private copy of the
//     approved bytes, inside the outer sandbox (the build runs the coder's
//     code). Passed: the diff goes to the server, which hands it to a
//     reviewer.
//   - Merge (kind merge, when the task is approved): one at a time per
//     repository. Rebase the task branch on the main branch; on conflict
//     it goes back to the coder; if main moved, verify again. Mark the
//     task's issue resolved in a commit of its own, fast-forward main (in
//     the worktree that has it checked out, if clean, else by ref), push
//     only with --pipeline-push, then remove the worktree and branch.

// KindTaskJob is a claim that asks for a build or merge job, without
// starting a model.
const KindTaskJob = "task_job"

// RunPipeline is what a task run's claim says about the pipeline.
type RunPipeline struct {
	// Role is the agent's role on the task: coder, reviewer or planner.
	Role   string   `json:"role"`
	Branch string   `json:"branch"`
	Base   string   `json:"base"`
	Repo   *RunRepo `json:"repo"`
}

// TaskJob is a pipeline job, as a task_job claim carries it.
type TaskJob struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"` // build or merge
	Attempt int    `json:"attempt"`
	Agent   Person `json:"agent"` // the task's coder
	Task    struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Issue string `json:"issue"`
		Team  string `json:"team"`
	} `json:"task"`
	Branch string   `json:"branch"`
	Base   string   `json:"base"`
	Repo   *RunRepo `json:"repo"`
}

// JobResult is a job's outcome, as the runner reports it.
type JobResult struct {
	Status string `json:"status"` // passed, failed, conflict, error
	Output string `json:"output"`
	Diff   string `json:"diff"`
	Commit string `json:"commit"`
}

// DefaultVerifyTimeout bounds the verify script when it names no timeout.
const DefaultVerifyTimeout = 15 * time.Minute

const (
	maxJobOutput = 64 << 10
	maxJobDiff   = 200 << 10
)

var unsafeRepoRE = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// repoID names a repository's folder under worktrees/.
func repoID(remote string) string {
	s := strings.Trim(unsafeRepoRE.ReplaceAllString(remote, "_"), "_.")
	if s == "" {
		return "repo"
	}
	return s
}

// WorktreePath is where a task's worktree lives.
func (r *Runner) WorktreePath(remote, taskID string) string {
	return filepath.Join(r.Dir, "worktrees", repoID(remote), safeName(short(taskID), "task"))
}

// git runs git with fixed, hardened settings: no hooks, no fsmonitor, no
// signing prompts, no terminal prompts. identity adds a committer (and
// author) when the repository has none configured.
func (r *Runner) gitRun(ctx context.Context, dir string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	full := append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "commit.gpgsign=false",
		"-c", "tag.gpgsign=false", "-c", "protocol.file.allow=always", "-c", "advice.detachedHead=false"}, args...)
	cmd := exec.CommandContext(cctx, "git", full...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_EDITOR=true", "GIT_SEQUENCE_EDITOR=true", "LC_ALL=C")
	if ident := r.identity(ctx, dir); ident != nil {
		cmd.Env = append(cmd.Env, ident...)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		return out.String(), fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// identity is the committer for the runner's own commits (rebase, the
// issue's resolution) when the repository has no user.email.
func (r *Runner) identity(ctx context.Context, dir string) []string {
	cmd := exec.CommandContext(ctx, "git", "config", "user.email")
	cmd.Dir = dir
	if out, err := cmd.Output(); err == nil && strings.TrimSpace(string(out)) != "" {
		return nil
	}
	return []string{"GIT_AUTHOR_NAME=Agora pipeline", "GIT_AUTHOR_EMAIL=pipeline@agora.invalid",
		"GIT_COMMITTER_NAME=Agora pipeline", "GIT_COMMITTER_EMAIL=pipeline@agora.invalid"}
}

// taskWorktree makes (or finds) the task's worktree for a coder run and
// returns it, with the checkout it shares objects with.
func (r *Runner) taskWorktree(ctx context.Context, run *Run) (wt, checkout string, err error) {
	p := run.Pipeline
	if p == nil || p.Repo == nil || run.TaskID == "" {
		return "", "", errors.New("no pipeline repository")
	}
	checkout = r.CheckoutFor(run.Agent.Handle, p.Repo.Remote)
	if checkout == "" {
		return "", "", fmt.Errorf("@%s has no checkout of %s in its workspace", run.Agent.Handle, p.Repo.Remote)
	}
	if c, err := filepath.EvalSymlinks(checkout); err == nil {
		checkout = c
	}
	wt = r.WorktreePath(p.Repo.Remote, run.TaskID)
	r.worktreeMu.Lock()
	defer r.worktreeMu.Unlock()
	if fi, err := os.Lstat(filepath.Join(wt, ".git")); err == nil && fi.IsDir() {
		return wt, checkout, nil
	}
	if err := os.MkdirAll(filepath.Dir(wt), 0o700); err != nil {
		return "", "", err
	}
	_ = os.RemoveAll(wt) // a half-made one
	base := orStr(p.Base, "main")
	if _, err := r.gitRun(ctx, filepath.Dir(wt), "clone", "--quiet", "--shared", "--no-checkout", "--origin", "origin", checkout, wt); err != nil {
		return "", "", err
	}
	steps := [][]string{
		{"checkout", "--quiet", "-b", p.Branch, "origin/" + base},
		{"config", "user.name", orStr(run.Agent.Name, run.Agent.Handle) + " (Agora)"},
		{"config", "user.email", safeName(run.Agent.Handle, "agent") + "@agents.agora.invalid"},
		// The clone's origin is the owner's checkout: never push to it.
		{"config", "remote.origin.pushurl", "/dev/null/no-push"},
	}
	for _, s := range steps {
		if _, err := r.gitRun(ctx, wt, s...); err != nil {
			os.RemoveAll(wt)
			return "", "", err
		}
	}
	r.logf("task %s: worktree %s (branch %s from %s of %s)", short(run.TaskID), wt, p.Branch, base, checkout)
	return wt, checkout, nil
}

// repoLock serializes merges into one repository (and the builds that
// share its refs) within this runner, and across workers by a file lock.
func (r *Runner) repoLock(remote string) func() {
	r.mu.Lock()
	if r.repoMu == nil {
		r.repoMu = map[string]*sync.Mutex{}
	}
	m := r.repoMu[remote]
	if m == nil {
		m = &sync.Mutex{}
		r.repoMu[remote] = m
	}
	r.mu.Unlock()
	m.Lock()
	dir := filepath.Join(r.Dir, "worktrees", repoID(remote))
	_ = os.MkdirAll(dir, 0o700)
	unlockFile, err := lockFile(filepath.Join(dir, ".merge.lock"))
	if err != nil {
		r.logf("merge lock: %v", err)
		unlockFile = func() {}
	}
	return func() { unlockFile(); m.Unlock() }
}

// runJob does a task_job claim and reports its outcome.
func (r *Runner) runJob(ctx context.Context, run *Run) {
	j := run.Job
	if j == nil {
		return
	}
	tag := fmt.Sprintf("job %s (%s of task %s for @%s)", short(j.ID), j.Kind, short(j.Task.ID), j.Agent.Handle)
	r.logf("%s: claimed (attempt %d)", tag, j.Attempt)
	start := time.Now()
	var res JobResult
	switch j.Kind {
	case "build":
		res = r.buildJob(ctx, j)
	case "merge":
		res = r.mergeJob(ctx, j)
	default:
		res = JobResult{Status: "error", Output: "this kolo does not know job kind " + j.Kind}
	}
	res.Output = tailBytes(redactText(res.Output), maxJobOutput)
	if len(res.Diff) > maxJobDiff {
		res.Diff = res.Diff[:maxJobDiff] + "\n… (diff cut here)"
	}
	r.logf("%s: %s after %s", tag, res.Status, time.Since(start).Round(time.Second))
	err := retry(context.WithoutCancel(ctx), func() error {
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, err := r.Client.JSON(fctx, "POST", "/api/v1/runner/jobs/"+client.Esc(j.ID)+"/finish", res, nil)
		return err
	})
	if err != nil {
		r.logf("%s: reporting: %v", tag, err)
	}
}

func jobErr(format string, a ...any) JobResult {
	return JobResult{Status: "error", Output: fmt.Sprintf(format, a...)}
}

// jobCheckout finds the coder's checkout and the task's worktree.
func (r *Runner) jobCheckout(j *TaskJob) (checkout, wt string, res *JobResult) {
	if j.Repo == nil || j.Repo.Remote == "" {
		x := jobErr("the team has no room linked to a repository")
		return "", "", &x
	}
	checkout = r.CheckoutFor(j.Agent.Handle, j.Repo.Remote)
	if checkout == "" {
		x := jobErr("@%s has no checkout of %s on runner %s", j.Agent.Handle, j.Repo.Remote, r.Name)
		return "", "", &x
	}
	if c, err := filepath.EvalSymlinks(checkout); err == nil {
		checkout = c
	}
	wt = r.WorktreePath(j.Repo.Remote, j.Task.ID)
	if fi, err := os.Lstat(filepath.Join(wt, ".git")); err != nil || !fi.IsDir() {
		x := jobErr("task %s has no worktree on runner %s (%s): the coder has not worked it here", short(j.Task.ID), r.Name, wt)
		return "", "", &x
	}
	return checkout, wt, nil
}

// fetchTask fetches the task branch from its worktree into the checkout as
// refs/agora/<task> and returns its commit. Fetching runs upload-pack in
// the worktree, which honours none of the worktree's hooks.
func (r *Runner) fetchTask(ctx context.Context, checkout, wt string, j *TaskJob) (string, error) {
	ref := "refs/agora/" + safeName(short(j.Task.ID), "task")
	if _, err := r.gitRun(ctx, checkout, "fetch", "--quiet", "--no-tags", "--force", wt, "refs/heads/"+j.Branch+":"+ref); err != nil {
		return "", err
	}
	return r.gitRun(ctx, checkout, "rev-parse", "--verify", ref+"^{commit}")
}

// scratchTree checks commit out in a throwaway linked worktree of the
// checkout, for building; remove deletes it.
func (r *Runner) scratchTree(ctx context.Context, checkout string, j *TaskJob, commit string) (dir string, remove func(), err error) {
	base := filepath.Join(r.Dir, "worktrees", repoID(j.Repo.Remote))
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", nil, err
	}
	dir = filepath.Join(base, ".build-"+safeName(short(j.Task.ID), "task"))
	_, _ = r.gitRun(ctx, checkout, "worktree", "remove", "--force", dir)
	_ = os.RemoveAll(dir)
	_, _ = r.gitRun(ctx, checkout, "worktree", "prune")
	if _, err := r.gitRun(ctx, checkout, "worktree", "add", "--quiet", "--detach", dir, commit); err != nil {
		return "", nil, err
	}
	return dir, func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_, _ = r.gitRun(rctx, checkout, "worktree", "remove", "--force", dir)
		_ = os.RemoveAll(dir)
		_, _ = r.gitRun(rctx, checkout, "worktree", "prune")
	}, nil
}

func (r *Runner) buildJob(ctx context.Context, j *TaskJob) JobResult {
	checkout, wt, bad := r.jobCheckout(j)
	if bad != nil {
		return *bad
	}
	unlock := r.repoLock(j.Repo.Remote)
	defer unlock()
	sha, err := r.fetchTask(ctx, checkout, wt, j)
	if err != nil {
		return jobErr("fetching the task branch: %v", err)
	}
	base := orStr(j.Base, "main")
	n, err := r.gitRun(ctx, checkout, "rev-list", "--count", "refs/heads/"+base+".."+sha)
	if err != nil {
		return jobErr("comparing with %s: %v", base, err)
	}
	if n == "0" {
		return JobResult{Status: "failed", Output: "Nothing to build: branch " + j.Branch + " has no commits beyond " + base + ". Commit your work in the task worktree first."}
	}
	dir, remove, err := r.scratchTree(ctx, checkout, j, sha)
	if err != nil {
		return jobErr("checking out the task branch: %v", err)
	}
	defer remove()
	out, ok, err := r.verify(ctx, checkout, dir)
	if err != nil {
		return jobErr("%v", err)
	}
	if !ok {
		return JobResult{Status: "failed", Output: out, Commit: sha}
	}
	stat, _ := r.gitRun(ctx, checkout, "diff", "--stat", base+"..."+sha)
	diff, _ := r.gitRun(ctx, checkout, "diff", base+"..."+sha)
	return JobResult{Status: "passed", Output: out, Diff: strings.TrimSpace(stat + "\n\n" + diff), Commit: sha}
}

func (r *Runner) mergeJob(ctx context.Context, j *TaskJob) JobResult {
	checkout, wt, bad := r.jobCheckout(j)
	if bad != nil {
		return *bad
	}
	unlock := r.repoLock(j.Repo.Remote)
	defer unlock()
	sha, err := r.fetchTask(ctx, checkout, wt, j)
	if err != nil {
		return jobErr("fetching the task branch: %v", err)
	}
	base := orStr(j.Base, "main")
	oldMain, err := r.gitRun(ctx, checkout, "rev-parse", "--verify", "refs/heads/"+base)
	if err != nil {
		return jobErr("reading %s: %v", base, err)
	}
	dir, remove, err := r.scratchTree(ctx, checkout, j, sha)
	if err != nil {
		return jobErr("checking out the task branch: %v", err)
	}
	defer remove()
	if _, err := r.gitRun(ctx, dir, "rebase", "--quiet", oldMain); err != nil {
		files, _ := r.gitRun(ctx, dir, "diff", "--name-only", "--diff-filter=U")
		_, _ = r.gitRun(ctx, dir, "rebase", "--abort")
		out := "Rebasing " + j.Branch + " on " + base + " (" + short(oldMain) + ") conflicts"
		if files != "" {
			out += " in:\n" + files
		}
		return JobResult{Status: "conflict", Output: out + "\n\nIn your task worktree: git fetch origin && git rebase origin/" + base + ", resolve, commit, and set the task to needs_build again."}
	}
	head, err := r.gitRun(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return jobErr("%v", err)
	}
	verifyOut := ""
	if mb, _ := r.gitRun(ctx, checkout, "merge-base", sha, oldMain); mb != oldMain {
		// main moved since the build: test the rebased work again.
		out, ok, err := r.verify(ctx, checkout, dir)
		if err != nil {
			return jobErr("%v", err)
		}
		if !ok {
			return JobResult{Status: "failed", Output: "After rebasing on " + base + ":\n" + out}
		}
		verifyOut = out
	}
	code := head
	if j.Task.Issue != "" {
		if h, err := r.resolveIssue(ctx, dir, j, code); err != nil {
			return jobErr("marking issue %s resolved: %v", j.Task.Issue, err)
		} else if h != "" {
			head = h
		}
	}
	if err := r.advanceMain(ctx, checkout, base, oldMain, head); err != nil {
		return jobErr("%v", err)
	}
	if r.PipelinePush {
		if out, err := r.gitRun(ctx, checkout, "push", "--quiet", "origin", "refs/heads/"+base+":refs/heads/"+base); err != nil {
			verifyOut += "\nMerged locally; pushing failed: " + err.Error() + out
		}
	}
	// The work is in main: remove the worktree and the branch.
	_ = os.RemoveAll(wt)
	_, _ = r.gitRun(ctx, checkout, "update-ref", "-d", "refs/agora/"+safeName(short(j.Task.ID), "task"))
	r.logf("task %s: merged %s into %s as %s; removed %s", short(j.Task.ID), j.Branch, base, short(code), wt)
	return JobResult{Status: "passed", Output: verifyOut, Commit: code}
}

// resolveIssue marks the task's issue resolved in a commit of its own on
// top of the rebased work, as the Issues skill's two-commit workflow does,
// and returns the new head ("" when the repository has no such issue).
func (r *Runner) resolveIssue(ctx context.Context, dir string, j *TaskJob, code string) (string, error) {
	rel := ""
	for _, n := range []string{j.Task.Issue, fmt.Sprintf("%04s", j.Task.Issue)} {
		p := filepath.Join("issues", strings.ReplaceAll(n, " ", "0")+".md")
		if fi, err := os.Lstat(filepath.Join(dir, p)); err == nil && fi.Mode().IsRegular() {
			rel = p
			break
		}
	}
	if rel == "" {
		return "", nil
	}
	b, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		return "", err
	}
	is, err := issuesync.Parse(issuesync.NumberOf(filepath.Base(rel)), b)
	if err != nil {
		return "", err
	}
	nb, err := issuesync.Resolve(b, time.Now().Format("2006-01-02"), short(code)[:min(7, len(short(code)))])
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, rel), nb, 0o644); err != nil {
		return "", err
	}
	if _, err := r.gitRun(ctx, dir, "add", "--", rel); err != nil {
		return "", err
	}
	msg := fmt.Sprintf("#%s Resolve: %s\n\nMerged by the Agora pipeline; code commit %s (task %s).", is.Number, is.Title, short(code), short(j.Task.ID))
	if _, err := r.gitRun(ctx, dir, "commit", "--quiet", "--cleanup=verbatim", "-m", msg); err != nil {
		return "", err
	}
	return r.gitRun(ctx, dir, "rev-parse", "HEAD")
}

// advanceMain fast-forwards base from old to head: in the worktree that
// has base checked out (when it is clean), so its files follow, or by
// moving the ref when none has. It never overwrites someone's changes.
func (r *Runner) advanceMain(ctx context.Context, checkout, base, old, head string) error {
	list, err := r.gitRun(ctx, checkout, "worktree", "list", "--porcelain")
	if err != nil {
		return err
	}
	where := ""
	cur := ""
	for _, l := range strings.Split(list, "\n") {
		switch {
		case strings.HasPrefix(l, "worktree "):
			cur = strings.TrimPrefix(l, "worktree ")
		case l == "branch refs/heads/"+base:
			where = cur
		}
	}
	if where == "" {
		_, err := r.gitRun(ctx, checkout, "update-ref", "refs/heads/"+base, head, old)
		return err
	}
	if st, err := r.gitRun(ctx, where, "status", "--porcelain", "--untracked-files=no"); err != nil {
		return err
	} else if st != "" {
		return fmt.Errorf("%s is checked out in %s with uncommitted changes; commit or stash them, then set the task back to approved", base, where)
	}
	if now, err := r.gitRun(ctx, where, "rev-parse", "HEAD"); err != nil {
		return err
	} else if now != old {
		return fmt.Errorf("%s moved during the merge; set the task back to approved to merge again", base)
	}
	_, err = r.gitRun(ctx, where, "merge", "--ff-only", "--quiet", head)
	return err
}

// verify runs the repository's approved verify script in dir and reports
// its output and whether it passed. The script comes from the checkout's
// .agora/config.json as the owner approved it (never from the task
// branch, which the coder controls), runs from a private copy of the
// approved bytes, and runs inside the outer sandbox when there is one,
// since the build runs the coder's code.
func (r *Runner) verify(ctx context.Context, checkout, dir string) (string, bool, error) {
	approvals := r.PipelineApprovals
	if approvals == "" && r.Broker != nil {
		approvals = r.Broker.Approvals
	}
	if approvals == "" {
		return "", false, errors.New("no approvals file: the verify script must be approved with `kolo broker allow`")
	}
	a, err := LoadApprovals(approvals)
	if err != nil {
		return "", false, err
	}
	ap, ok := a.Repos[checkout]
	if !ok {
		return "", false, fmt.Errorf("%s's %s is not approved: run `kolo broker allow` there", checkout, RepoConfigPath)
	}
	snap, err := ReadRepo(checkout)
	if err != nil {
		return "", false, err
	}
	if err := ap.Check(snap); err != nil {
		return "", false, err
	}
	sc, ok := snap.Config.Scripts["verify"]
	if !ok {
		return "", false, fmt.Errorf("%s lists no \"verify\" script for the pipeline's builds", RepoConfigPath)
	}
	var args []string
	for _, x := range sc.Args {
		if x.Name != "" {
			return "", false, errors.New("the verify script takes no arguments from agents; give it fixed ones only")
		}
		args = append(args, x.Literal)
	}
	timeout := DefaultVerifyTimeout
	if r.VerifyTimeout > 0 {
		timeout = r.VerifyTimeout
	}
	if sc.Timeout != "" {
		if d, err := time.ParseDuration(sc.Timeout); err == nil && d > 0 {
			timeout = d
		}
	}
	execDir := filepath.Join(r.Dir, ".pipeline")
	if err := os.MkdirAll(execDir, 0o700); err != nil {
		return "", false, err
	}
	tmp, err := os.MkdirTemp(execDir, "verify-")
	if err != nil {
		return "", false, err
	}
	defer os.RemoveAll(tmp)
	prog := filepath.Join(tmp, filepath.Base(sc.Run))
	if err := os.WriteFile(prog, snap.bodies[filepath.Clean(sc.Run)], 0o700); err != nil {
		return "", false, err
	}
	scratch := filepath.Join(tmp, "tmp")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		return "", false, err
	}
	env := []string{"PATH=" + envValue(r.environ(), "PATH"), "HOME=" + r.Home, "TMPDIR=" + scratch, "LANG=" + orStr(envValue(r.environ(), "LANG"), "C.UTF-8"),
		"AGORA_REPO=" + dir, "AGORA_PIPELINE=1", "CI=1", "NO_COLOR=1"}
	for k, v := range sc.Env {
		env = append(env, k+"="+v)
	}
	inv := &Invocation{Bin: prog, Args: args, Dir: dir}
	cleanup := func() {}
	if r.Outer != "" {
		tro, trw := toolchains(r.Home)
		gitDir := filepath.Join(checkout, ".git")
		j := &Jail{Home: r.Home, RO: append(append([]string{gitDir, tmp}, tro...), r.SandboxRead...),
			RW: append(append([]string{dir, scratch}, trw...), r.SandboxWrite...)}
		j.Deny = DenyPatterns(dir, r.Home, append(append([]string{}, DefaultWorkspaceDeny...), r.WorkspaceDeny...))
		if r.Outer == "seatbelt" {
			p := &Proxy{Allow: r.AllowHosts, Logf: r.logf}
			if err := p.Start(); err != nil {
				return "", false, err
			}
			cleanup = p.Close
			j.ProxyPort = p.Port()
			u := p.URL()
			env = append(env, "HTTPS_PROXY="+u, "HTTP_PROXY="+u, "https_proxy="+u, "http_proxy="+u, "NO_PROXY=localhost,127.0.0.1,::1")
		}
		w, err := j.wrap(r.Outer, inv)
		if err != nil {
			cleanup()
			return "", false, err
		}
		inv = w
	}
	defer cleanup()
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, inv.Bin, inv.Args...)
	cmd.Dir, cmd.Env = dir, env
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killGroup(cmd, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	out := &tail{n: maxJobOutput}
	cmd.Stdout, cmd.Stderr = out, out
	runErr := cmd.Run()
	text := string(out.b)
	if cctx.Err() != nil && ctx.Err() == nil {
		return text + fmt.Sprintf("\n(verify timed out after %s)", timeout), false, nil
	}
	if ctx.Err() != nil {
		return text, false, ctx.Err()
	}
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			return text + fmt.Sprintf("\n(verify exited with %d)", ee.ExitCode()), false, nil
		}
		return text, false, fmt.Errorf("running verify: %v", runErr)
	}
	return text, true, nil
}

// environ is the runner's environment.
func (r *Runner) environ() []string {
	if r.Environ != nil {
		return r.Environ
	}
	return os.Environ()
}

func tailBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…\n" + s[len(s)-n:]
}

// redactText redacts secrets from job output with the runner's redactor.
func redactText(s string) string { s, _ = Redact(s); return s }
