package gitstatus

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// DefaultTimeout bounds collecting one summary.
const DefaultTimeout = 2 * time.Second

// maxOutput bounds what is read from one git command.
const maxOutput = 1 << 20

// Options say what to collect.
type Options struct {
	// Remote is the room's remote (normalized); it is copied into the
	// summary.
	Remote string
	// DefaultBranch, when valid (ValidBranch), is compared with HEAD as
	// refs/remotes/origin/<DefaultBranch>.
	DefaultBranch string
	// Commits is how many recent commits to list (default DefaultCommits,
	// at most MaxCommits).
	Commits int
	// Deny reports whether a changed file's name (relative to the
	// checkout) must not be sent; it is still counted.
	Deny func(rel string) bool
	// Timeout bounds the whole collection (default DefaultTimeout).
	Timeout time.Duration
	// Wrap, when set, puts each git command in a sandbox.
	Wrap func(*exec.Cmd) (*exec.Cmd, error)
	// Git is the git binary (default "git" on PATH).
	Git string
}

// gitArgs come before every command: config that could run programs or
// write files is turned off, whatever the repository's own config says.
var gitArgs = []string{
	"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "-c", "core.untrackedCache=false", "-c", "color.ui=false",
	"-c", "core.quotePath=false", "-c", "log.showSignature=false", "-c", "diff.external=",
	"-c", "safe.bareRepository=explicit", "--no-pager", "--no-optional-locks",
}

// git runs one read-only git command in dir with a fixed argument list.
// Nothing from a message or the server reaches args except a branch name
// checked by ValidBranch, always behind a refs/ prefix.
// env comes from Guard.
func git(ctx context.Context, wrap func(*exec.Cmd) (*exec.Cmd, error), bin, dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, append(append([]string{}, gitArgs...), args...)...)
	cmd.Dir = dir
	cmd.Env = append(append([]string{}, env...), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_PAGER=cat", "PAGER=cat", "LC_ALL=C", "GIT_ASKPASS=", "SSH_ASKPASS=")
	cmd.WaitDelay = 500 * time.Millisecond
	if wrap != nil {
		var err error
		if cmd, err = wrap(cmd); err != nil {
			return nil, err
		}
	}
	var out capped
	cmd.Stdout = &out
	cmd.Stderr = nil
	cmd.Stdin = nil
	err := cmd.Run()
	return out.b.Bytes(), err
}

type capped struct{ b bytes.Buffer }

func (c *capped) Write(p []byte) (int, error) {
	if room := maxOutput - c.b.Len(); room > 0 {
		c.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// Collect summarizes the checkout in dir. It never fails: a checkout that
// cannot be read in time comes back with Unavailable set.
func Collect(ctx context.Context, dir string, o Options) Summary {
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if o.Commits <= 0 {
		o.Commits = DefaultCommits
	}
	o.Commits = min(o.Commits, MaxCommits)
	if o.Git == "" {
		o.Git = "git"
	}
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	s := Summary{Remote: o.Remote, AheadOfDefault: -1, BehindDefault: -1}
	fail := func(err error) Summary {
		reason := "status unavailable"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = "status unavailable: git took longer than " + o.Timeout.String()
		} else if err != nil {
			reason = "status unavailable: not a readable git checkout"
		}
		u := Summary{Remote: o.Remote, Unavailable: reason, AheadOfDefault: -1, BehindDefault: -1}
		u.Clamp()
		return u
	}
	env, err := Guard(ctx, o.Git, dir, os.Environ())
	if err != nil {
		return fail(err)
	}
	if o.Wrap == nil { // no sandbox that keeps git in the repository
		if err := onlyOwn(ctx, o.Git, dir, env); err != nil {
			return fail(err)
		}
	}
	out, err := git(ctx, o.Wrap, o.Git, dir, env, "status", "--porcelain=v2", "--branch", "-z", "--untracked-files=normal", "--ignore-submodules=all")
	if err != nil {
		return fail(err)
	}
	parseStatus(&s, out, o.Deny)
	if !s.Detached && s.Head != "" {
		if o.DefaultBranch != "" && ValidBranch(o.DefaultBranch) {
			s.DefaultBranch = o.DefaultBranch
			if out, err := git(ctx, o.Wrap, o.Git, dir, env, "rev-list", "--left-right", "--count", "refs/remotes/origin/"+o.DefaultBranch+"...HEAD", "--"); err == nil {
				s.BehindDefault, s.AheadOfDefault = parseLeftRight(out)
			}
		}
	}
	if s.Head != "" {
		out, err = git(ctx, o.Wrap, o.Git, dir, env, "log", "-n", strconv.Itoa(o.Commits), "--format=%H%x1f%s%x1f%an%x1f%aI%x1e", "HEAD", "--")
		if err != nil {
			return fail(err)
		}
		s.Commits = parseLog(out)
	}
	if out, err := git(ctx, o.Wrap, o.Git, dir, env, "stash", "list", "--format=%H"); err == nil {
		s.Stashes = len(strings.Fields(string(out)))
	}
	if out, err := git(ctx, o.Wrap, o.Git, dir, env, "worktree", "list", "--porcelain", "-z"); err == nil {
		s.Worktrees = parseWorktrees(out)
	}
	if ctx.Err() != nil {
		return fail(ctx.Err())
	}
	s.Clamp()
	return s
}

// parseStatus reads `git status --porcelain=v2 --branch -z`.
func parseStatus(s *Summary, out []byte, deny func(string) bool) {
	recs := strings.Split(string(out), "\x00")
	add := func(path, state string) {
		if path == "" {
			return
		}
		if deny != nil && deny(path) {
			s.Denied++
			return
		}
		if len(s.Files) >= MaxFiles {
			s.FilesOmitted++
			return
		}
		s.Files = append(s.Files, File{Path: path, State: state})
	}
	for i := 0; i < len(recs); i++ {
		r := recs[i]
		if r == "" {
			continue
		}
		switch {
		case strings.HasPrefix(r, "# branch.oid "):
			if oid := strings.TrimPrefix(r, "# branch.oid "); oid != "(initial)" {
				s.Head = oid
			}
		case strings.HasPrefix(r, "# branch.head "):
			h := strings.TrimPrefix(r, "# branch.head ")
			if h == "(detached)" {
				s.Detached = true
			} else {
				s.Branch = h
			}
		case strings.HasPrefix(r, "# branch.upstream "):
			s.Upstream = strings.TrimPrefix(r, "# branch.upstream ")
		case strings.HasPrefix(r, "# branch.ab "):
			for _, f := range strings.Fields(strings.TrimPrefix(r, "# branch.ab ")) {
				n, _ := strconv.Atoi(f[1:])
				if f[0] == '+' {
					s.Ahead = n
				} else {
					s.Behind = n
				}
			}
		case strings.HasPrefix(r, "1 ") || strings.HasPrefix(r, "2 "):
			// 1 XY sub mH mI mW hH hI path; 2 adds Xscore and the original
			// path as the next record.
			n := 9
			if r[0] == '2' {
				n = 10
				i++ // the original path
			}
			f := strings.SplitN(r, " ", n)
			if len(f) < n || len(f[1]) != 2 {
				continue
			}
			x, y := f[1][0], f[1][1]
			path := f[n-1]
			if x != '.' {
				s.Staged++
			}
			if y != '.' {
				s.Modified++
			}
			state := "modified"
			if x != '.' && y == '.' {
				state = "staged"
			}
			add(path, state)
		case strings.HasPrefix(r, "u "):
			f := strings.SplitN(r, " ", 11)
			s.Conflicted++
			if len(f) == 11 {
				add(f[10], "conflicted")
			}
		case strings.HasPrefix(r, "? "):
			s.Untracked++
			add(strings.TrimPrefix(r, "? "), "untracked")
		}
	}
}

// parseLeftRight reads `git rev-list --left-right --count A...B`: the
// commits only in A, then only in B.
func parseLeftRight(out []byte) (left, right int) {
	f := strings.Fields(string(out))
	if len(f) != 2 {
		return -1, -1
	}
	l, err1 := strconv.Atoi(f[0])
	r, err2 := strconv.Atoi(f[1])
	if err1 != nil || err2 != nil {
		return -1, -1
	}
	return l, r
}

// parseLog reads the log format %H %s %an %aI separated by \x1f, records
// by \x1e.
func parseLog(out []byte) []Commit {
	var cs []Commit
	for _, rec := range strings.Split(string(out), "\x1e") {
		rec = strings.TrimLeft(rec, "\n")
		if rec == "" {
			continue
		}
		f := strings.Split(rec, "\x1f")
		if len(f) != 4 {
			continue
		}
		t, _ := time.Parse(time.RFC3339, strings.TrimSpace(f[3]))
		cs = append(cs, Commit{Hash: f[0], Subject: f[1], Author: f[2], Time: t})
	}
	return cs
}

// parseWorktrees reads `git worktree list --porcelain -z`, keeping each
// worktree's branch and HEAD and dropping its path.
func parseWorktrees(out []byte) []Worktree {
	var ws []Worktree
	var cur *Worktree
	for _, line := range strings.Split(string(out), "\x00") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			ws = append(ws, Worktree{Main: len(ws) == 0})
			cur = &ws[len(ws)-1]
		case cur == nil:
		case strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			cur.Branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		case line == "detached":
			cur.Detached = true
		}
	}
	return ws
}
