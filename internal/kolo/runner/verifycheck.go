package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Klimax/filelock"
)

// VerifyCheck is the result of CheckVerify: one run of a repository's
// approved verify script, as a pipeline build would run it (0056).
type VerifyCheck struct {
	Checkout string        `json:"checkout"`
	Ref      string        `json:"ref"`
	Commit   string        `json:"commit"`
	Passed   bool          `json:"passed"`
	Duration time.Duration `json:"-"`
	Seconds  float64       `json:"seconds"`
	// Sandbox is the outer sandbox it ran in ("" for none).
	Sandbox string `json:"sandbox"`
	// Output is the script's output (its tail, redacted), Failures the
	// lines of it that look like what failed.
	Output   string   `json:"output"`
	Failures []string `json:"failures"`
}

// verifyMaxTimeout is the longest timeout a repository's "verify" script
// may name in .agora/config.json; other scripts stop at brokerMaxTimeout.
const verifyMaxTimeout = time.Hour

// ErrNotApproved means the checkout's verify script is not approved, or
// changed since it was.
var ErrNotApproved = errors.New("not approved")

// CheckVerify runs the checkout's approved verify script once on ref
// (default HEAD), exactly as a pipeline build does: in a throwaway
// detached worktree of the commit under the runner's directory, through
// verify (the same approval check, private copy of the script, sandbox,
// proxy, environment and timeout). Only committed work is built, as in a
// build. The worktree is removed afterwards.
func (r *Runner) CheckVerify(ctx context.Context, checkout, ref string) (*VerifyCheck, error) {
	root, err := RepoRoot(checkout)
	if err != nil {
		return nil, err
	}
	if ref == "" {
		ref = "HEAD"
	}
	res := &VerifyCheck{Checkout: root, Ref: ref, Sandbox: r.Outer}
	if err := r.approvedVerify(root); err != nil {
		return res, err
	}
	commit, err := r.gitRun(ctx, root, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return res, fmt.Errorf("%s is not a commit in %s: %v", ref, root, err)
	}
	res.Commit = commit
	remote, _ := r.gitRun(ctx, root, "remote", "get-url", "origin")
	if remote == "" {
		remote = root
	}
	base := filepath.Join(r.Dir, "worktrees", repoID(remote))
	if err := os.MkdirAll(base, 0o700); err != nil {
		return res, err
	}
	dir := filepath.Join(base, ".check-"+strconv.Itoa(os.Getpid()))
	_, _ = r.gitRun(ctx, root, "worktree", "remove", "--force", dir)
	_ = os.RemoveAll(dir)
	if _, err := r.gitRun(ctx, root, "worktree", "add", "--quiet", "--detach", dir, commit); err != nil {
		return res, fmt.Errorf("checking out %s: %v", short(commit), err)
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_, _ = r.gitRun(rctx, root, "worktree", "remove", "--force", dir)
		_ = os.RemoveAll(dir)
		_, _ = r.gitRun(rctx, root, "worktree", "prune")
	}()
	start := time.Now()
	out, ok, err := r.verify(ctx, root, dir)
	res.Duration = time.Since(start).Round(100 * time.Millisecond)
	res.Seconds = res.Duration.Seconds()
	res.Output = redactText(tailBytes(out, maxJobOutput))
	res.Passed = ok && err == nil
	if !res.Passed {
		res.Failures = failureLines(res.Output)
	}
	return res, err
}

// approvedVerify says clearly why the verify script would be refused.
func (r *Runner) approvedVerify(root string) error {
	path := r.PipelineApprovals
	if path == "" && r.Broker != nil {
		path = r.Broker.Approvals
	}
	a, err := LoadApprovals(path)
	if err != nil {
		return err
	}
	ap, ok := a.Repos[root]
	if !ok {
		return fmt.Errorf("%w: %s's %s is not approved; read it and its scripts, then run kolo broker allow %s (your decision: they run as you)", ErrNotApproved, root, RepoConfigPath, root)
	}
	snap, err := ReadRepo(root)
	if err != nil {
		return err
	}
	if err := ap.Check(snap); err != nil {
		return fmt.Errorf("%w: %v; read what changed, then run kolo broker allow %s again", ErrNotApproved, err, root)
	}
	if _, ok := snap.Config.Scripts["verify"]; !ok {
		return fmt.Errorf("%s lists no \"verify\" script for the pipeline's builds", RepoConfigPath)
	}
	return nil
}

var failureRE = regexp.MustCompile(`(?i)(^--- FAIL|^FAIL\b|^panic:|\berror\b|\bfailed\b|^\(verify (exited|timed out))`)

// failureLines picks the lines of a build's output that say what failed.
func failureLines(out string) []string {
	var got []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimRight(l, " \t\r")
		if l != "" && failureRE.MatchString(strings.TrimSpace(l)) {
			got = append(got, l)
		}
	}
	if len(got) > 30 {
		got = append(got[:15], got[len(got)-15:]...)
	}
	if got == nil {
		got = []string{}
	}
	return got
}

// PeekParents lists the live runner parents like LiveParents, but never
// removes the status files of dead ones (kolo doctor is read-only).
func PeekParents(dir string) ([]ParentStatus, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []ParentStatus
	for _, e := range ents {
		n := e.Name()
		if !strings.HasSuffix(n, ".json") || strings.HasPrefix(n, ".") {
			continue
		}
		p := filepath.Join(dir, n)
		if held, err := filelock.Held(p + ".lock"); err != nil || !held {
			continue
		}
		st, err := ReadStatus(p)
		if err != nil || st.Pid <= 0 {
			continue
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out, nil
}
