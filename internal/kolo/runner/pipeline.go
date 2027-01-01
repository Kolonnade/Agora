package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/Kolonnade/Agora/internal/gitstatus"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/issuesync"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Klimax/filelock"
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

// KindTaskReview tells the server that this kolo merges only what was reviewed
// and reports the main that a build was compared with. It gives jobs to no other.
const KindTaskReview = "task_review"

// RunPipeline is what a task run's claim says about the pipeline.
type RunPipeline struct {
	// Role is the agent's role on the task: coder, reviewer or planner.
	Role   string   `json:"role"`
	Branch string   `json:"branch"`
	Base   string   `json:"base"`
	Repo   *RunRepo `json:"repo"`
	// Move is set when the task's worktree was moved to this runner and
	// is not made here yet (0055).
	Move *WorktreeMove `json:"move"`
}

// WorktreeMove is a move of a task's worktree to this runner (0055): fetch
// the task's branch from Remote of the coder's checkout ("" for origin),
// or with Main start again from the main branch.
type WorktreeMove struct {
	From   string `json:"from"`
	Remote string `json:"remote"`
	Main   bool   `json:"main"`
}

// PinnedWork is queued work of the owner's that another of their runners
// holds the task's worktree for (0055), as the heartbeat lists it.
type PinnedWork struct {
	TaskID string `json:"task_id"`
	Title  string `json:"title"`
	Kind   string `json:"kind"` // build, merge, or run (the coder's run)
	Agent  string `json:"agent"`
	Runner string `json:"runner"`
	Online bool   `json:"online"`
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
	// Commit is the one that was built and reviewed: what a merge takes. Main
	// is the main branch's commit that the review compared it with.
	Commit string `json:"commit"`
	Main   string `json:"main"`
	// Reviews: the server takes Main with a build's result. An older one
	// refuses fields that it doesn't know.
	Reviews bool `json:"reviews"`
	// Move: the task was moved to this runner, which has no worktree for
	// it yet (0055).
	Move *WorktreeMove `json:"move"`
}

// JobResult is a job's outcome, as the runner reports it.
type JobResult struct {
	Status string `json:"status"` // passed, failed, conflict, error
	Output string `json:"output"`
	Diff   string `json:"diff"`
	Commit string `json:"commit"`
	Main   string `json:"main,omitempty"` // what a build was compared with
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
//
// It trusts the repository's own config: dir must be a checkout that the owner
// named (OwnerCheckout), whose config the sandbox closes, or a worktree the runner made and no agent has touched.
// For an agent's worktree, pass linkedEnv to gitEnv.
func (r *Runner) gitRun(ctx context.Context, dir string, args ...string) (string, error) {
	var env []string
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
		if env, err = gitstatus.Pin(dir); err != nil {
			return "", fmt.Errorf("git %s: %w", args[0], err)
		}
	}
	return r.gitEnv(ctx, dir, env, args...)
}

func (r *Runner) gitEnv(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, "git", append(ownGit(), args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_EDITOR=true", "GIT_SEQUENCE_EDITOR=true", "LC_ALL=C")
	cmd.Env = append(cmd.Env, env...)
	if ident := r.identity(ctx, dir); ident != nil {
		cmd.Env = append(cmd.Env, ident...)
	}
	out, errb := capped{max: gitOutputMax}, capped{max: 1 << 20}
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		return out.String(), fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// ownGit are the settings for every git that the runner runs outside the sandbox.
func ownGit() []string {
	return []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "commit.gpgsign=false",
		"-c", "tag.gpgsign=false", "-c", "safe.bareRepository=explicit", "-c", "protocol.file.allow=always", "-c", "advice.detachedHead=false",
		// Git runs a process in a submodule, with the settings of its own.
		"-c", "submodule.recurse=false", "-c", "push.recurseSubmodules=no", "-c", "diff.submodule=short", "-c", "status.submoduleSummary=false"}
}

// gitOutputMax is the most kolo reads from one git command: an agent's commits
// can make a diff of any length.
const gitOutputMax = 64 << 20

// capped keeps what is written to it up to max bytes, and then fails.
// (The buffer isn't embedded: io.Copy would use its ReadFrom, which has no limit.)
type capped struct {
	buf bytes.Buffer
	max int
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); len(p) > room {
		c.buf.Write(p[:max(room, 0)])
		return 0, fmt.Errorf("more than %d bytes of output", c.max)
	}
	return c.buf.Write(p)
}

func (c *capped) Bytes() []byte  { return c.buf.Bytes() }
func (c *capped) String() string { return c.buf.String() }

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

// linkedEnv names, for git, the repository of wt, a linked worktree of
// checkout that an agent can write in (0257). Git otherwise reads which
// repository it is in, and so its config with the commands it runs, from
// wt's .git file. An error means wt is not checkout's worktree (any more).
func (r *Runner) linkedEnv(ctx context.Context, checkout, wt string) ([]string, error) {
	not := fmt.Errorf("%s is not a worktree of %s", wt, checkout)
	if fi, err := os.Lstat(wt); err != nil || !fi.IsDir() {
		return nil, not
	}
	common, err := r.gitRun(ctx, checkout, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	if common, err = filepath.EvalSymlinks(common); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(wt)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, _, err := openRegular(root, ".git")
	if err != nil {
		return nil, not
	}
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	f.Close()
	gd, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
	if err != nil || !ok {
		return nil, not
	}
	if !filepath.IsAbs(gd) {
		gd = filepath.Join(wt, gd)
	}
	if gd, err = filepath.EvalSymlinks(gd); err != nil || filepath.Dir(gd) != filepath.Join(common, "worktrees") {
		return nil, not
	}
	// With extensions.worktreeConfig git reads this file too, which the
	// agent can write; git worktree add copies the checkout's own.
	if b, err := readRegular(gd, "config.worktree", 1<<20); !errors.Is(err, os.ErrNotExist) {
		own, _ := os.ReadFile(filepath.Join(common, "config.worktree"))
		if err != nil || !bytes.Equal(b, own) {
			return nil, fmt.Errorf("%s has git settings of its own", wt)
		}
	}
	return []string{"GIT_DIR=" + gd, "GIT_COMMON_DIR=" + common, "GIT_WORK_TREE=" + wt}, nil
}

// taskWorktree makes (or finds) the task's worktree for a coder run and
// returns it, with the checkout it shares objects with.
func (r *Runner) taskWorktree(ctx context.Context, run *Run) (wt, checkout string, err error) {
	p := run.Pipeline
	if p == nil || p.Repo == nil || run.TaskID == "" {
		return "", "", errors.New("no pipeline repository")
	}
	checkout = r.OwnerCheckout(run.Agent.Handle, p.Repo.Remote)
	if checkout == "" {
		return "", "", fmt.Errorf("no checkout of %s is set for @%s: kolo config set --repo-path %s=DIR", p.Repo.Remote, run.Agent.Handle, p.Repo.Remote)
	}
	if c, err := filepath.EvalSymlinks(checkout); err == nil {
		checkout = c
	}
	wt = r.WorktreePath(p.Repo.Remote, run.TaskID)
	r.worktreeMu.Lock()
	defer r.worktreeMu.Unlock()
	if fi, err := os.Lstat(filepath.Join(wt, ".git")); err == nil && fi.IsDir() {
		if p.Move != nil {
			r.reportWorktree(ctx, run.TaskID, worktreeReport{Base: "existing"})
		}
		return wt, checkout, nil
	}
	base := orStr(p.Base, "main")
	rep, err := r.makeWorktree(ctx, wt, checkout, run.TaskID, p.Branch, base, p.Move, orStr(run.Agent.Name, run.Agent.Handle), run.Agent.Handle, false)
	if err != nil {
		return "", "", err
	}
	if p.Move != nil && rep.Base == "main" {
		run.wtStart = "This task's worktree was moved to this computer and starts again from " + base + ": the earlier commits were not carried over"
		if rep.Error != "" {
			run.wtStart += " (branch " + p.Branch + " could not be fetched: " + oneLine(rep.Error) + ")"
		}
		run.wtStart += ". Read the task's thread for what was done before, and redo what is still needed."
	}
	r.reportWorktree(ctx, run.TaskID, rep)
	return wt, checkout, nil
}

// worktreeReport is how a task's worktree was made, as the runner reports
// it (POST /api/v1/runner/tasks/{id}/worktree, 0055).
type worktreeReport struct {
	Base   string `json:"base"` // branch (fetched), existing, or main
	Remote string `json:"remote,omitempty"`
	Commit string `json:"commit,omitempty"`
	Error  string `json:"error,omitempty"`
}

// makeWorktree clones checkout into wt (sharing its objects) on branch,
// from the main branch base, or for a move, from the branch fetched from
// the move's remote. mustFetch makes a failed fetch an error instead of a
// start from base.
func (r *Runner) makeWorktree(ctx context.Context, wt, checkout, taskID, branch, base string, mv *WorktreeMove, name, handle string, mustFetch bool) (worktreeReport, error) {
	rep := worktreeReport{Base: "main"}
	if err := os.MkdirAll(filepath.Dir(wt), 0o700); err != nil {
		return rep, err
	}
	_ = os.RemoveAll(wt) // a half-made one
	if r.Outer != "" {
		// The sandbox opens the checkout's own objects only.
		objects, err := gitstatus.Objects(checkout)
		if err != nil {
			return rep, err
		}
		if fi, err := os.Stat(filepath.Join(objects, "info", "alternates")); err == nil && fi.Size() > 0 {
			return rep, fmt.Errorf("%s borrows objects from another repository (git clone --shared or --reference), which agents can't read. Run git repack -a -d in it, then remove %s", checkout, filepath.Join(objects, "info", "alternates"))
		}
	}
	start := "origin/" + base
	if mv != nil && !mv.Main {
		rep.Remote = orStr(mv.Remote, "origin")
		sha, err := r.fetchMoved(ctx, checkout, rep.Remote, branch, taskID)
		if err != nil {
			rep.Error = err.Error()
			r.logf("task %s: moved here, but branch %s could not be fetched from %s: %v", short(taskID), branch, rep.Remote, err)
			if mustFetch {
				return rep, err
			}
		} else {
			start, rep.Base, rep.Commit = sha, "branch", sha
		}
	}
	if _, err := r.gitRun(ctx, filepath.Dir(wt), "clone", "--quiet", "--shared", "--no-checkout", "--origin", "origin", checkout, wt); err != nil {
		return rep, err
	}
	steps := [][]string{
		{"checkout", "--quiet", "-b", branch, start},
		{"config", "user.name", name + " (Agora)"},
		{"config", "user.email", safeName(handle, "agent") + "@agents.agora.invalid"},
		// The clone's origin is the owner's checkout: never push to it.
		{"config", "remote.origin.pushurl", "/dev/null/no-push"},
	}
	for _, s := range steps {
		if _, err := r.gitRun(ctx, wt, s...); err != nil {
			os.RemoveAll(wt)
			return rep, err
		}
	}
	from := base
	if rep.Base == "branch" {
		from = rep.Remote + "/" + branch + " (" + short(rep.Commit) + ")"
	}
	r.logf("task %s: worktree %s (branch %s from %s of %s)", short(taskID), wt, branch, from, checkout)
	return rep, nil
}

// remoteNameRE is a git remote's name as the server passes it.
var remoteNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// fetchMoved fetches a moved task's branch from remote into the checkout
// as refs/agora/<task> and returns its commit: the branch itself (pushed
// with --pipeline-push), else the build ref of another computer's checkout
// (a remote that points at it).
func (r *Runner) fetchMoved(ctx context.Context, checkout, remote, branch, taskID string) (string, error) {
	if !remoteNameRE.MatchString(remote) {
		return "", fmt.Errorf("%q is not a git remote's name", remote)
	}
	ref := "refs/agora/" + safeName(short(taskID), "task")
	var first error
	for _, src := range []string{"refs/heads/" + branch, ref} {
		if _, err := r.gitRun(ctx, checkout, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--force", remote, "+"+src+":"+ref); err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		return r.gitRun(ctx, checkout, "rev-parse", "--verify", ref+"^{commit}")
	}
	return "", first
}

// reportWorktree tells the server how a task's worktree was made here, so
// it becomes the task's home runner and a pending move ends with a notice.
// An Agora from before 0055 has no such route; that is not an error.
func (r *Runner) reportWorktree(ctx context.Context, taskID string, rep worktreeReport) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	_, err := r.Client.JSON(rctx, "POST", "/api/v1/runner/tasks/"+client.Esc(taskID)+"/worktree", rep, nil)
	if err != nil && !client.IsStatus(err, http.StatusNotFound) {
		r.logf("task %s: reporting its worktree: %v", short(taskID), err)
	}
}

// logPinned logs, when it changes, the owner's queued work this runner
// does not take because another of their runners holds the task's
// worktree (0055): the server hands it only to that one.
func (r *Runner) logPinned(ws []PinnedWork) {
	var lines []string
	for _, w := range ws {
		state := "offline"
		if w.Online {
			state = "online"
		}
		if w.Kind == "agent" {
			lines = append(lines, fmt.Sprintf("@%s's runs: it is pinned to runner %s (%s); to run it here instead: kolo agents update %s --runner %s",
				w.Agent, w.Runner, state, w.Agent, orStr(r.Name, r.Hostname)))
			continue
		}
		what := w.Kind
		if what == "run" {
			what = "@" + w.Agent + "'s run"
		}
		lines = append(lines, fmt.Sprintf("task %s (%s): %s waits for runner %s (%s), which holds the task's worktree; to work it here instead: kolo task move-worktree %s --to %s",
			short(w.TaskID), oneLine(w.Title), what, w.Runner, state, short(w.TaskID), orStr(r.Name, r.Hostname)))
	}
	s := strings.Join(lines, "\n")
	r.mu.Lock()
	changed := s != r.pinnedNote
	r.pinnedNote = s
	r.mu.Unlock()
	if !changed {
		return
	}
	if len(lines) == 0 {
		r.logf("no work waits for another runner any more")
		return
	}
	for _, l := range lines {
		r.logf("not taking %s", l)
	}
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
	unlockFile, err := filelock.Lock(filepath.Join(dir, ".merge.lock"))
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
	res.clean()
	if !j.Reviews {
		res.Main = ""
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

// clean makes a result ready to send: secrets out of the output and the
// diff, which goes into the task's thread (0259), before each is cut.
func (res *JobResult) clean() {
	res.Output = tailBytes(redactText(res.Output), maxJobOutput)
	res.Diff = redactDiff(res.Diff)
	if len(res.Diff) > maxJobDiff {
		res.Diff = res.Diff[:maxJobDiff] + "\n… (diff cut here)"
	}
}

func jobErr(format string, a ...any) JobResult {
	return JobResult{Status: "error", Output: fmt.Sprintf(format, a...)}
}

// jobCheckout finds the coder's checkout and the task's worktree. A task
// moved to this runner (0055) that has no worktree here yet gets one, from
// its branch fetched from the move's remote.
func (r *Runner) jobCheckout(ctx context.Context, j *TaskJob) (checkout, wt string, res *JobResult) {
	if j.Repo == nil || j.Repo.Remote == "" {
		x := jobErr("the team has no room linked to a repository")
		return "", "", &x
	}
	checkout = r.OwnerCheckout(j.Agent.Handle, j.Repo.Remote)
	if checkout == "" {
		x := jobErr("runner %s has no checkout of %s set for @%s: kolo config set --repo-path %s=DIR", r.Name, j.Repo.Remote, j.Agent.Handle, j.Repo.Remote)
		return "", "", &x
	}
	if c, err := filepath.EvalSymlinks(checkout); err == nil {
		checkout = c
	}
	wt = r.WorktreePath(j.Repo.Remote, j.Task.ID)
	if fi, err := os.Lstat(filepath.Join(wt, ".git")); err == nil && fi.IsDir() {
		if j.Move != nil {
			r.reportWorktree(ctx, j.Task.ID, worktreeReport{Base: "existing"})
		}
		return checkout, wt, nil
	}
	if j.Move == nil || j.Move.Main {
		x := jobErr("task %s has no worktree on runner %s (%s): the coder has not worked it here", short(j.Task.ID), r.Name, wt)
		return "", "", &x
	}
	r.worktreeMu.Lock()
	rep, err := r.makeWorktree(ctx, wt, checkout, j.Task.ID, j.Branch, orStr(j.Base, "main"), j.Move, orStr(j.Agent.Name, j.Agent.Handle), j.Agent.Handle, true)
	r.worktreeMu.Unlock()
	if err != nil {
		x := jobErr("task %s was moved to runner %s, which has no worktree for it, and its branch %s could not be fetched from %s: %v\n\n"+
			"Push the branch there from the computer that has it (kolo runner --pipeline-push pushes it after each build), "+
			"or move the task again (kolo task move-worktree --from-main starts it again from main).",
			short(j.Task.ID), r.Name, j.Branch, orStr(rep.Remote, "origin"), err)
		return "", "", &x
	}
	r.reportWorktree(ctx, j.Task.ID, rep)
	return checkout, wt, nil
}

// fetchTask fetches the task branch from its worktree into the checkout as
// refs/agora/<task> and returns its commit. The coder can write the
// worktree's .git, and lead git to another repository of the owner's: git
// reads it in the outer sandbox, where only the worktree and the checkout's
// objects are open (see makeBundle).
func (r *Runner) fetchTask(ctx context.Context, checkout, wt string, j *TaskJob) (string, error) {
	ref := "refs/agora/" + safeName(short(j.Task.ID), "task")
	objects, err := gitstatus.Objects(checkout)
	if err != nil {
		return "", err
	}
	if r.Outer == "" {
		if err := gitstatus.OwnObjects(wt, objects); err != nil {
			return "", err
		}
		if _, err := r.gitRun(ctx, checkout, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--force", wt, "refs/heads/"+j.Branch+":"+ref); err != nil {
			return "", err
		}
		return r.gitRun(ctx, checkout, "rev-parse", "--verify", ref+"^{commit}")
	}
	if !gitstatus.ValidBranch(j.Branch) {
		return "", fmt.Errorf("%.80q isn't a branch name", j.Branch)
	}
	base, err := r.gitRun(ctx, checkout, "rev-parse", "--verify", "refs/heads/"+orStr(j.Base, "main")+"^{commit}")
	if err != nil {
		return "", err
	}
	sweepOld(r.Dir, ".task-")
	out, err := os.MkdirTemp(r.Dir, ".task-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(out)
	switch err := makeBundle(ctx, r.Outer, r.Home, wt, j.Branch, out, []string{base}, []string{objects}); {
	case errors.Is(err, errNoCommits):
		if _, err := r.gitRun(ctx, checkout, "update-ref", ref, base); err != nil {
			return "", err
		}
	case err != nil:
		return "", err
	default:
		if _, err := r.readBundle(ctx, checkout, out, j.Branch, ref, base); err != nil {
			return "", err
		}
	}
	return r.gitRun(ctx, checkout, "rev-parse", "--verify", ref+"^{commit}")
}

// scratchTree checks commit out in a throwaway linked worktree of the
// checkout, for building ("build") or merging ("merge"); remove deletes it.
func (r *Runner) scratchTree(ctx context.Context, checkout string, j *TaskJob, kind, commit string) (dir string, remove func(), err error) {
	base := filepath.Join(r.Dir, "worktrees", repoID(j.Repo.Remote))
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", nil, err
	}
	dir = filepath.Join(base, "."+kind+"-"+safeName(short(j.Task.ID), "task"))
	_, _ = r.gitRun(ctx, checkout, "worktree", "remove", "--force", dir)
	_ = os.RemoveAll(dir)
	_, _ = r.gitRun(ctx, checkout, "worktree", "prune")
	remove = func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_, _ = r.gitRun(rctx, checkout, "worktree", "remove", "--force", dir)
		_ = os.RemoveAll(dir)
		_, _ = r.gitRun(rctx, checkout, "worktree", "prune")
	}
	if _, err := r.gitRun(ctx, checkout, "worktree", "add", "--quiet", "--detach", dir, commit); err != nil {
		remove() // git, when it was stopped, leaves what it had written
		return "", nil, err
	}
	return dir, remove, nil
}

func (r *Runner) buildJob(ctx context.Context, j *TaskJob) JobResult {
	checkout, wt, bad := r.jobCheckout(ctx, j)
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
	main, err := r.gitRun(ctx, checkout, "rev-parse", "--verify", "refs/heads/"+base+"^{commit}")
	if err != nil {
		return jobErr("reading %s: %v", base, err)
	}
	n, err := r.gitRun(ctx, checkout, "rev-list", "--count", main+".."+sha)
	if err != nil {
		return jobErr("comparing with %s: %v", base, err)
	}
	if n == "0" {
		return JobResult{Status: "failed", Output: "Nothing to build: branch " + j.Branch + " has no commits beyond " + base + ". Commit your work in the task worktree first."}
	}
	change, bad := r.changeOn(ctx, checkout, j, main, sha)
	if bad != nil {
		return *bad
	}
	diff, err := r.reviewDiff(ctx, checkout, main, sha, change)
	if err != nil {
		return jobErr("the diff for the review: %v", err)
	}
	dir, remove, err := r.scratchTree(ctx, checkout, j, "build", sha)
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
	if r.PipelinePush {
		// The built branch on origin, so the task can move to another
		// computer without losing its work (0055).
		ref := "refs/agora/" + safeName(short(j.Task.ID), "task")
		if po, err := r.gitRun(ctx, checkout, "push", "--quiet", "--force", "origin", ref+":refs/heads/"+j.Branch); err != nil {
			out += "\nBuilt; pushing branch " + j.Branch + " to origin failed: " + err.Error() + po
		}
	}
	return JobResult{Status: "passed", Output: out, Diff: diff, Commit: sha, Main: main}
}

// mergeJob merges the commit that was built and reviewed, and no other. When
// main has moved since, what lands is the reviewed change on the new main, built
// again: the same files as if all that the reviewer saw were applied to it.
func (r *Runner) mergeJob(ctx context.Context, j *TaskJob) JobResult {
	if !objectID.MatchString(j.Commit) || !objectID.MatchString(j.Main) {
		return jobErr("Agora didn't say which commit was built and reviewed. Update the Agora server, then set the task to needs_build")
	}
	checkout, wt, bad := r.jobCheckout(ctx, j)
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
	oldMain, err := r.gitRun(ctx, checkout, "rev-parse", "--verify", "refs/heads/"+base+"^{commit}")
	if err != nil {
		return jobErr("reading %s: %v", base, err)
	}
	if sha == oldMain && r.leadsTo(ctx, checkout, j.Commit, oldMain) {
		sha = j.Commit // merged before; the runner stopped before it said so
	}
	if sha != j.Commit {
		return JobResult{Status: "failed", Output: fmt.Sprintf("%s was built and reviewed, but %s is at %s now. Set the task to needs_build to have that built and reviewed.",
			short(j.Commit), j.Branch, short(sha))}
	}
	head, verifyOut := oldMain, ""
	if !r.leadsTo(ctx, checkout, sha, oldMain) {
		if !r.leadsTo(ctx, checkout, j.Main, oldMain) {
			return JobResult{Status: "failed", Output: fmt.Sprintf("%s was at %s when %s was built, and isn't based on that now (%s). Set the task to needs_build to have it built and reviewed again.",
				base, short(j.Main), short(sha), short(oldMain))}
		}
		// What the reviewer saw, as one commit on the main of that time: with the
		// branch's own history, git would take what the branch undid of a commit
		// that has landed since for a change to make.
		change, bad := r.changeOn(ctx, checkout, j, j.Main, sha)
		if bad != nil {
			return *bad
		}
		if change, err = r.oneCommit(ctx, checkout, j, j.Main, change+"^{tree}"); err != nil {
			return jobErr("%v", err)
		}
		if change, bad = r.changeOn(ctx, checkout, j, oldMain, change); bad != nil {
			return *bad
		}
		built := r.leadsTo(ctx, checkout, oldMain, sha) // with all that main has
		want, err := r.gitRun(ctx, checkout, "rev-parse", "--verify", change+"^{tree}")
		if err != nil {
			return jobErr("%v", err)
		}
		head = sha
		dir := ""
		if !built {
			d, remove, err := r.scratchTree(ctx, checkout, j, "build", sha)
			if err != nil {
				return jobErr("checking out the task branch: %v", err)
			}
			defer remove()
			dir = d
			if head, bad = r.rebase(ctx, dir, j, base, oldMain); bad != nil {
				return *bad
			}
		}
		if got, err := r.gitRun(ctx, checkout, "rev-parse", "--verify", head+"^{tree}"); err != nil {
			return jobErr("%v", err)
		} else if got != want {
			return *conflictWith(j, base, oldMain, "gives something else than what was reviewed. The branch may have merges in it, or changes that are in "+base+" now.")
		}
		if !built {
			out, ok, err := r.verify(ctx, checkout, dir)
			if err != nil {
				return jobErr("%v", err)
			}
			if !ok {
				return JobResult{Status: "failed", Output: "After rebasing on " + base + ":\n" + out}
			}
			verifyOut = out
		}
	}
	code := head
	if j.Task.Issue != "" {
		// In a tree of its own: the build above ran the coder's code in dir,
		// which can have changed what git reads there (0257).
		clean, removeClean, err := r.scratchTree(ctx, checkout, j, "merge", code)
		if err != nil {
			return jobErr("checking out the rebased branch: %v", err)
		}
		defer removeClean()
		if h, err := r.resolveIssue(ctx, clean, j, code, code == oldMain); err != nil {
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
		} else {
			// The task branch pushed after its builds is merged now.
			_, _ = r.gitRun(ctx, checkout, "push", "--quiet", "origin", ":refs/heads/"+j.Branch)
		}
	}
	// The work is in main: remove the worktree and the branch.
	_ = os.RemoveAll(wt)
	_, _ = r.gitRun(ctx, checkout, "update-ref", "-d", "refs/agora/"+safeName(short(j.Task.ID), "task"))
	r.logf("task %s: merged %s into %s as %s; removed %s", short(j.Task.ID), j.Branch, base, short(code), wt)
	return JobResult{Status: "passed", Output: verifyOut, Commit: code}
}

// leadsTo reports whether from has c in its history.
func (r *Runner) leadsTo(ctx context.Context, checkout, c, from string) bool {
	_, err := r.gitRun(ctx, checkout, "merge-base", "--is-ancestor", c, from)
	return err == nil
}

// conflictWith sends the task back to have its branch rebased on main.
func conflictWith(j *TaskJob, base, main, what string) *JobResult {
	return &JobResult{Status: "conflict", Output: "Putting " + j.Branch + " on " + base + " (" + short(main) + ") " + what +
		"\n\nIn your task worktree: git fetch origin && git rebase origin/" + base + ", resolve, commit, and set the task to needs_build again."}
}

// unmerged says which files have conflicts in dir.
func (r *Runner) unmerged(ctx context.Context, dir string) string {
	if files, _ := r.gitRun(ctx, dir, "diff", "--name-only", "--diff-filter=U"); files != "" {
		return "gives conflicts in:\n" + files
	}
	return "gives conflicts"
}

// changeOn is all that merging commit c into main changes, as one commit on
// main: c itself if it is based on main.
func (r *Runner) changeOn(ctx context.Context, checkout string, j *TaskJob, main, c string) (string, *JobResult) {
	if r.leadsTo(ctx, checkout, main, c) {
		return c, nil
	}
	failed := func(err error) *JobResult { x := jobErr("comparing with %s: %v", short(main), err); return &x }
	dir, remove, err := r.scratchTree(ctx, checkout, j, "merge", main)
	if err != nil {
		return "", failed(err)
	}
	defer remove()
	if _, err := r.gitRun(ctx, dir, "-c", "merge.verifySignatures=false", "merge", "--quiet", "--no-commit", "--no-ff", c); err != nil {
		return "", conflictWith(j, orStr(j.Base, "main"), main, r.unmerged(ctx, dir))
	}
	tree, err := r.gitRun(ctx, dir, "write-tree")
	if err != nil {
		return "", failed(err)
	}
	one, err := r.oneCommit(ctx, checkout, j, main, tree)
	if err != nil {
		return "", failed(err)
	}
	return one, nil
}

// oneCommit makes a commit of tree on parent.
func (r *Runner) oneCommit(ctx context.Context, checkout string, j *TaskJob, parent, tree string) (string, error) {
	return r.gitRun(ctx, checkout, "commit-tree", "-m", "All changes of "+j.Branch, "-p", parent, tree)
}

// rebase puts the reviewed commit, checked out in dir, on top of main and
// returns the new head. It takes the commits one by one and leaves merges out,
// with what they changed: the caller compares the result with what was reviewed.
func (r *Runner) rebase(ctx context.Context, dir string, j *TaskJob, base, main string) (string, *JobResult) {
	if _, err := r.gitRun(ctx, dir, "-c", "rebase.backend=merge", "-c", "rebase.autoSquash=false", "-c", "rebase.updateRefs=false", "-c", "rebase.rebaseMerges=false",
		"rebase", "--quiet", main); err != nil {
		what := conflictWith(j, base, main, r.unmerged(ctx, dir))
		_, _ = r.gitRun(ctx, dir, "rebase", "--abort")
		return "", what
	}
	head, err := r.gitRun(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		x := jobErr("%v", err)
		return "", &x
	}
	return head, nil
}

// reviewDiff is what the reviewer reads: all that merging sha into main
// changes, after the git command that shows it, and the commits that would land.
func (r *Runner) reviewDiff(ctx context.Context, checkout, main, sha, change string) (string, error) {
	commits, err := r.gitRun(ctx, checkout, "-c", "log.showSignature=false", "log", "--no-color", "--max-count=51", "--format=%h %an: %s", main+".."+sha)
	if err != nil {
		return "", err
	}
	l := strings.Split(commits, "\n")
	if len(l) > 50 {
		l = append(l[:50], "… (more commits)")
	}
	for i := range l {
		if c := []rune(l[i]); len(c) > 120 {
			l[i] = string(c[:120]) + "…"
		}
	}
	commits = strings.Join(l, "\n")
	// None of the owner's settings may leave a part out.
	diff := func(more ...string) (string, error) {
		return r.gitRun(ctx, checkout, append(append([]string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-relative", "--ignore-submodules=none", "--submodule=short"}, more...), main, change, "--")...)
	}
	stat, err := diff("--stat=200")
	if err != nil {
		return "", err
	}
	patch, err := diff()
	if err != nil {
		return "", err
	}
	return "git diff " + main + " " + change + "\n\n" + visible("Commits:\n"+commits+"\n\n"+stat+"\n\n"+patch), nil
}

// visible writes out the characters that could make a line of a diff look like
// another one, or like several, or that show nothing: control characters as ^M,
// others as <U+202E>.
func visible(s string) string {
	var b strings.Builder
	for _, c := range s {
		switch {
		case c == '\n' || c == '\t':
			b.WriteRune(c)
		case c < 0x20:
			b.WriteByte('^')
			b.WriteRune(c + '@')
		case unicode.IsControl(c) || unicode.In(c, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Variation_Selector) || c == 0x115f || c == 0x1160 || c == 0x3164 || c == 0xffa0:
			fmt.Fprintf(&b, "<U+%04X>", c)
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

// resolveIssue marks the task's issue resolved in a commit of its own on
// top of the rebased work, as the Issues skill's two-commit workflow does,
// and returns the new head ("" when the repository has no such issue, or main had
// all of it before, merged, and says that the issue is resolved).
func (r *Runner) resolveIssue(ctx context.Context, dir string, j *TaskJob, code string, merged bool) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	rel := ""
	for _, n := range []string{j.Task.Issue, fmt.Sprintf("%04s", j.Task.Issue)} {
		p := filepath.Join("issues", strings.ReplaceAll(n, " ", "0")+".md")
		if fi, err := root.Lstat(p); err == nil && fi.Mode().IsRegular() {
			rel = p
			break
		}
	}
	if rel == "" {
		return "", nil
	}
	b, err := readIn(root, rel, 16<<20)
	if err != nil {
		return "", err
	}
	is, err := issuesync.Parse(issuesync.NumberOf(filepath.Base(rel)), b)
	if err != nil {
		return "", err
	}
	if merged && is.Status == "resolved" {
		return "", nil
	}
	nb, err := issuesync.Resolve(b, time.Now().Format("2006-01-02"), short(code)[:min(7, len(short(code)))])
	if err != nil {
		return "", err
	}
	if err := root.WriteFile(rel, nb, 0o644); err != nil {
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

// advanceMain fast-forwards base from old to head: in the checkout when it has
// base checked out and is clean, so its files follow, or by moving the ref when
// nobody has. It never overwrites someone's changes, and never runs git in
// another worktree that has base: an agent can add one (1.2.3).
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
			if where == "" || realPath(cur) == realPath(checkout) {
				where = cur
			}
		}
	}
	if where != "" && realPath(where) != realPath(checkout) {
		return fmt.Errorf("%s is checked out in %s, a worktree and not your checkout %s; remove it or switch it to another branch, then set the task to in_review and approve it again", base, where, checkout)
	}
	if where == "" {
		_, err := r.gitRun(ctx, checkout, "update-ref", "refs/heads/"+base, head, old)
		return err
	}
	if st, err := r.gitRun(ctx, where, "status", "--porcelain", "--untracked-files=no", "--ignore-submodules=all"); err != nil {
		return err
	} else if st != "" {
		return fmt.Errorf("%s is checked out in %s with uncommitted changes; commit or stash them, then set the task to in_review and approve it again", base, where)
	}
	if now, err := r.gitRun(ctx, where, "rev-parse", "HEAD"); err != nil {
		return err
	} else if now != old {
		return fmt.Errorf("%s moved during the merge; set the task to in_review and approve it again", base)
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
	defer removeTree(tmp)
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
	inv := &confine.Command{Bin: prog, Args: args, Dir: dir}
	cleanup := func() {}
	if r.Outer != "" {
		tro, _ := confine.Toolchains(r.Home)
		gitDir := filepath.Join(checkout, ".git")
		j := NewJail(confine.Jail{Home: r.Home, RO: append(append([]string{gitDir, tmp}, tro...), r.SandboxRead...),
			RW: append([]string{dir, scratch}, r.SandboxWrite...), SessionSockets: confine.SessionSocketPaths(r.environ())})
		j.Deny = confine.DenyPatterns(dir, r.Home, append(append([]string{}, confine.DefaultWorkspaceDeny()...), r.WorkspaceDeny...))
		if r.Outer == "seatbelt" {
			if r.postgresOpen() && !r.grantedAnyone(postgresTool) {
				closePostgres(j)
			}
			p := &confine.Proxy{Allow: r.AllowHosts, Logf: r.logf}
			if err := p.Start(); err != nil {
				return "", false, err
			}
			cleanup = p.Close
			j.ProxyPort = p.Port()
			u := p.URL()
			env = append(env, "HTTPS_PROXY="+u, "HTTP_PROXY="+u, "https_proxy="+u, "http_proxy="+u, "NO_PROXY=localhost,127.0.0.1,::1")
		}
		// Caches of this one build: what an agent's code puts in a cache
		// must not reach the next build, or yours. npm and pip read the
		// shared ones, because a build reaches only the hosts you allow.
		own, done, err := j.Own(r.Outer, filepath.Join(scratch, ".caches"), "")
		if err != nil {
			cleanup()
			return "", false, err
		}
		own = slices.DeleteFunc(own, func(kv string) bool {
			return strings.HasPrefix(kv, "npm_config_cache=") || strings.HasPrefix(kv, "PIP_CACHE_DIR=")
		})
		env = append(own, env...)
		stop := cleanup
		cleanup = func() { stop(); done() }
		w, err := j.Wrap(r.Outer, inv)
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

// redactDiff redacts each file of a diff by itself: what looks like the start of
// a key, with no end, must not hide the files after it.
func redactDiff(s string) string {
	const file = "\ndiff --git "
	parts := strings.Split(s, file)
	for i := range parts {
		parts[i] = redactText(parts[i])
	}
	return strings.Join(parts, file)
}

// fetchForWorktree: chatWorktree fetches the default branch first. Tests
// turn it off, so that no test reaches a real remote.
var fetchForWorktree = true

// ChatWorktreeName is the folder, in an agent's directory for a room, of
// its own worktree of the room's repository (0116).
const ChatWorktreeName = "wt-main"

// chatWorktree makes (or refreshes) the agent's own worktree of checkout
// for a run that is not a pipeline coder's (0116): a linked worktree in
// <work>/wt-main, made from origin/<default branch> with a detached HEAD.
// It shares the checkout's .git, so the agent's branches and commits land
// in the same repository, but the owner's working tree, HEAD and index are
// never touched. An existing worktree that is still detached and clean is
// moved to the latest origin/<default branch>; one on a branch, or with
// changes, is the agent's work in progress and is left as it is.
func (r *Runner) chatWorktree(ctx context.Context, run *Run, checkout, work string) (string, error) {
	branch := "main"
	if run.Repo != nil && gitstatus.ValidBranch(run.Repo.Branch) {
		branch = run.Repo.Branch
	}
	base := "origin/" + branch
	wt := filepath.Join(work, ChatWorktreeName)
	r.worktreeMu.Lock()
	defer r.worktreeMu.Unlock()
	exists := false
	var env []string
	if _, err := os.Lstat(filepath.Join(wt, ".git")); err == nil {
		exists = true
		if env, err = r.linkedEnv(ctx, checkout, wt); err != nil {
			return "", err
		}
		if _, err := r.gitEnv(ctx, wt, env, "symbolic-ref", "-q", "HEAD"); err == nil {
			return wt, nil // on the agent's branch
		}
		if st, err := r.gitEnv(ctx, wt, env, "status", "--porcelain", "--ignore-submodules=all"); err != nil || st != "" {
			return wt, nil // work in progress
		}
	}
	// Best effort: a fetch that fails (offline, no credentials) leaves the
	// origin/<branch> the checkout already has.
	if fetchForWorktree {
		fctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		if _, err := r.gitRun(fctx, checkout, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "origin", branch); err != nil {
			r.noteOnce("fetch "+checkout, "run %s: fetching %s in %s: %v", short(run.ID), branch, checkout, err)
		}
		cancel()
	}
	// Without origin/<branch> (no such remote), the local branch, else
	// whatever the checkout has checked out.
	for _, b := range []string{base, branch, "HEAD"} {
		if _, err := r.gitRun(ctx, checkout, "rev-parse", "--verify", "--quiet", b+"^{commit}"); err == nil {
			base = b
			break
		}
	}
	if exists {
		if _, err := r.gitEnv(ctx, wt, env, "checkout", "--quiet", "--no-recurse-submodules", "--detach", base); err != nil {
			r.logf("run %s: moving %s to %s: %v", short(run.ID), wt, base, err)
		}
		return wt, nil
	}
	if fi, err := os.Lstat(wt); err == nil {
		if !fi.IsDir() {
			return "", fmt.Errorf("%s is not a directory", wt)
		}
		if ents, _ := os.ReadDir(wt); len(ents) > 0 {
			return "", fmt.Errorf("%s exists and is not a worktree", wt)
		}
		os.Remove(wt)
	}
	// A worktree whose folder was deleted is still registered; forget it.
	_, _ = r.gitRun(ctx, checkout, "worktree", "prune")
	if _, err := r.gitRun(ctx, checkout, "worktree", "add", "--quiet", "--detach", wt, base); err != nil {
		return "", err
	}
	r.logf("run %s: @%s's worktree %s (detached at %s of %s)", short(run.ID), run.Agent.Handle, wt, base, checkout)
	return wt, nil
}
