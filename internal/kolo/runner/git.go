package runner

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Kolonnade/Agora/internal/gitstatus"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/confine"
)

// Git status relay (0034): when a run's room is linked to a repository,
// the runner finds the agent's checkout of it, tells the agent where it is,
// and reports a summary of it (branch, ahead/behind, counts, recent
// commits; never paths, diffs or file contents) when it claims and when it
// finishes the run, and when someone in the room asks (a git_status claim,
// which starts no model). Only read-only git commands with fixed
// arguments run, in the checkout, within gitstatus.DefaultTimeout.

// RunRepo is a room's repository, as a claim carries it.
type RunRepo struct {
	Remote string `json:"remote"`
	Branch string `json:"branch"`
	Name   string `json:"name"`
	URL    string `json:"url"`
}

// KindGitStatus is a claim that asks for the git status of the owner's
// agents' checkouts in a room, without starting a model.
const KindGitStatus = "git_status"

// gitState is the runner's git relay state.
type gitState struct {
	once     sync.Once
	salt     []byte
	throttle *gitstatus.Throttle
	mu       sync.Mutex
	found    map[string]foundCheckout // by handle and remote
	pending  map[string]bool          // reports waiting for the throttle
	noted    map[string]bool          // log lines said once
	// ctx ends when Run returns; wg counts the reports in the background,
	// which Run waits for.
	ctx context.Context
	wg  sync.WaitGroup
}

type foundCheckout struct {
	dir string
	at  time.Time
}

func (r *Runner) git() *gitState {
	g := &r.gitst
	g.once.Do(func() {
		g.throttle = &gitstatus.Throttle{Every: r.GitEvery}
		g.found = map[string]foundCheckout{}
		g.pending = map[string]bool{}
		g.noted = map[string]bool{}
		if s, err := gitstatus.LoadSalt(r.Dir); err == nil {
			g.salt = s
		} else {
			r.logf("git status: %v", err)
		}
	})
	return g
}

// noteOnce logs a line once per key.
func (r *Runner) noteOnce(key, format string, args ...any) {
	g := r.git()
	g.mu.Lock()
	seen := g.noted[key]
	g.noted[key] = true
	g.mu.Unlock()
	if !seen {
		r.logf(format, args...)
	}
}

// agentWorkspace is the directory an agent works in when it has a shared
// workspace ("" for its private work directories).
func (r *Runner) agentWorkspace(handle string) string {
	if d, ok := r.WorkspaceFor[handle]; ok {
		return d
	}
	return r.Workspace
}

// CheckoutFor finds an agent's checkout of remote: the path configured for
// the agent (--repo-path-for), else for everyone (--repo-path), else the
// first repository in the agent's workspace with remote among its remotes.
// A configured path whose remotes do not match is not used. It returns ""
// when there is none.
func (r *Runner) CheckoutFor(handle, remote string) string {
	if d, named := r.namedCheckout(handle, remote); named || remote == "" {
		return d
	}
	return r.foundCheckout(handle, remote)
}

// OwnerCheckout is the checkout of remote that the owner named for the agent,
// "" if there is none. Only in that one does the runner start git outside the
// sandbox: any other in the workspace may have been brought by an agent, with
// settings that name programs.
func (r *Runner) OwnerCheckout(handle, remote string) string {
	d, _ := r.namedCheckout(handle, remote)
	if d == "" && remote != "" {
		if f := r.foundCheckout(handle, remote); f != "" {
			r.noteOnce("unnamed "+handle+" "+remote, "%s is a checkout of %s, but an agent could have put it there, so kolo doesn't work in it. If it is yours: kolo config set --repo-path %s=%s", f, remote, remote, f)
		}
	}
	return d
}

// namedCheckout is the configured checkout; named also when it can't be used.
func (r *Runner) namedCheckout(handle, remote string) (dir string, named bool) {
	if remote == "" {
		return "", false
	}
	try := func(d, from string) string {
		d = confine.ExpandHome(d, r.Home)
		if d == "" {
			return ""
		}
		if !gitstatus.HasRemote(d, remote) {
			r.noteOnce("mismatch "+handle+" "+d, "git status: %s for %s is not a checkout of %s; ignoring it", from, remote, remote)
			return ""
		}
		return d
	}
	if m, ok := r.RepoPathsFor[handle]; ok {
		if d, ok := m[remote]; ok {
			return try(d, "--repo-path-for @"+handle), true
		}
	}
	if d, ok := r.RepoPaths[remote]; ok {
		return try(d, "--repo-path"), true
	}
	return "", false
}

// foundCheckout is the first checkout of remote in the agent's workspace.
func (r *Runner) foundCheckout(handle, remote string) string {
	ws := r.agentWorkspace(handle)
	if ws == "" {
		return ""
	}
	g := r.git()
	key := handle + "\x00" + remote
	g.mu.Lock()
	f, ok := g.found[key]
	g.mu.Unlock()
	if ok && time.Since(f.at) < 5*time.Minute {
		return f.dir
	}
	// The runner fetches in the checkout and makes worktrees of it, with its
	// config. One that names another folder as its repository may be made by
	// an agent (0257): it counts only when the owner names it.
	found := slices.DeleteFunc(gitstatus.Find([]string{ws}, remote, 3, time.Second), func(d string) bool {
		if gitstatus.PlainCheckout(d) {
			return false
		}
		r.noteOnce("not plain "+d, "git status: ignoring %s: its repository is in another folder (to use it: --repo-path %s=DIR)", d, remote)
		return true
	})
	dir := ""
	if len(found) > 0 {
		dir = found[0]
	}
	if len(found) > 1 {
		r.noteOnce("ambiguous "+key, "git status: @%s's workspace has %d checkouts of %s; using %s (set --repo-path-for %s:%s=DIR to choose)",
			handle, len(found), remote, dir, handle, remote)
	}
	g.mu.Lock()
	g.found[key] = foundCheckout{dir: dir, at: time.Now()}
	g.mu.Unlock()
	return dir
}

// repoNote is the prompt's line about the room's repository.
func (run *Run) repoNote() string {
	if run.projectDir != "" {
		// The room's project folder (0128): the run starts and works there.
		s := fmt.Sprintf("This room's project folder: `%s`. You started there: it is where this room's work lives. "+
			"Follow its AGENTS.md (or CLAUDE.md). You can read and write files there.", run.projectDir)
		if run.Repo != nil && run.Repo.Remote != "" {
			s += fmt.Sprintf(" The room's repository is `%s`.", run.Repo.Remote)
		}
		return s
	}
	if run.Repo == nil || run.Repo.Remote == "" {
		return ""
	}
	s := fmt.Sprintf("This room's repository: `%s` (default branch `%s`).", run.Repo.Remote, orStr(run.Repo.Branch, "main"))
	if run.startDir != "" {
		return s + fmt.Sprintf(" You are working in your own worktree of it: `%s` (it shares the repository of the owner's checkout `%s`). "+
			"Read its AGENTS.md (or CLAUDE.md) for the project's conventions before you change anything. "+
			"Branch there before you commit (`git switch -c agent/%s/<topic>`), or add another worktree next to it for parallel work (`git worktree add --no-track -b <branch> <dir> origin/<default branch>`); "+
			"push with `git push origin <branch>` (the repository's .git/config is read-only to you, so no -u or upstream tracking); "+
			"never switch branches, commit, stash or edit files in the owner's checkout: it is read-only to you. The rest of your workspace is still yours to use.",
			run.startDir, run.repoDir, safeName(run.Agent.Handle, "agent"))
	}
	if run.repoDir != "" {
		return s + fmt.Sprintf(" The owner's checkout: `%s`. Read it, but do not change it: work in a worktree of your own (`git worktree add`) in your directory.", run.repoDir)
	}
	return s + " Your checkout: not found in your workspace."
}

// GitDeny reports whether a changed file (relative to the checkout at
// dir) is on the workspace deny list (DefaultWorkspaceDeny and extra), so
// its name is not sent.
func GitDeny(dir, home string, extra []string) func(string) bool {
	m := confine.NewGlobs(confine.DenyPatterns(dir, home, append(confine.DefaultWorkspaceDeny(), extra...)))
	return func(rel string) bool { return m.Match(filepath.Join(dir, rel)) }
}

// RedactSummary passes a summary's text through the outbound redaction.
func RedactSummary(s *gitstatus.Summary) {
	red := func(p *string) {
		if v, kinds := Redact(*p); len(kinds) > 0 {
			*p = v
		}
	}
	red(&s.Branch)
	red(&s.Upstream)
	for i := range s.Files {
		red(&s.Files[i].Path)
	}
	for i := range s.Commits {
		red(&s.Commits[i].Subject)
		red(&s.Commits[i].Author)
	}
	for i := range s.Worktrees {
		red(&s.Worktrees[i].Branch)
	}
}

// RelayGit collects and reports the git status of an agent's checkout of
// the room's repository, unless it is unchanged since the last report or
// was reported less than GitEvery ago (force, for an explicit request,
// skips both). A report held back by the throttle is sent when the
// throttle allows, with the status as it is then.
func (r *Runner) RelayGit(ctx context.Context, room Room, agent Agent, repo *RunRepo, force bool) {
	if r.GitOff || repo == nil || repo.Remote == "" || room.ID == "" && room.Slug == "" {
		return
	}
	dir := r.roomCheckout(room, agent.Handle, repo.Remote)
	if dir == "" {
		r.noteOnce("none "+agent.Handle+" "+repo.Remote, "git status: no checkout of %s for @%s (set kolo config set --repo-path %s=DIR, or put one in its workspace)",
			repo.Remote, agent.Handle, repo.Remote)
		return
	}
	g := r.git()
	if g.salt == nil {
		return
	}
	s := CollectGit(ctx, r.Outer, r.Home, dir, gitstatus.Options{Remote: repo.Remote, DefaultBranch: repo.Branch, Commits: r.GitCommits, Deny: GitDeny(dir, r.Home, r.WorkspaceDeny)})
	RedactSummary(&s)
	s.Clamp()
	checkout := gitstatus.CheckoutID(g.salt, dir)
	roomRef := orStr(room.ID, room.Slug)
	agentRef := orStr(agent.ID, agent.Handle)
	key := roomRef + "/" + agentRef + "/" + checkout
	send, wait := g.throttle.Decide(key, s.Hash(), time.Now(), force)
	if !send {
		if wait > 0 {
			g.mu.Lock()
			already := g.pending[key]
			g.pending[key] = true
			g.mu.Unlock()
			if !already {
				r.goGit(func(bg context.Context) {
					ok := sleep(bg, wait)
					g.mu.Lock()
					delete(g.pending, key)
					g.mu.Unlock()
					if ok {
						r.RelayGit(bg, room, agent, repo, false)
					}
				})
			}
		}
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err := r.Client.JSON(pctx, "POST", "/api/v1/runner/git", map[string]any{"room": roomRef, "agent": agentRef, "checkout": checkout, "summary": s}, nil)
	switch {
	case err == nil:
		g.throttle.Mark(key, s.Hash(), time.Now())
	case client.IsStatus(err, http.StatusNotFound) || client.IsStatus(err, http.StatusConflict):
		r.noteOnce("refused "+key, "git status for @%s in #%s not taken: %v", agent.Handle, orStr(room.Slug, room.ID), err)
	default:
		if ctx.Err() == nil {
			r.logf("git status for @%s in #%s: %v", agent.Handle, orStr(room.Slug, room.ID), err)
		}
	}
}

// goGit runs fn in the background with the runner's lifetime context;
// Run waits for it before returning.
func (r *Runner) goGit(fn func(ctx context.Context)) {
	g := r.git()
	ctx := g.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		fn(ctx)
	}()
}

// answerGit answers a git_status claim: a fresh report for each of the
// owner's agents in the room, without starting a model.
func (r *Runner) answerGit(ctx context.Context, run *Run) {
	r.logf("git status asked for #%s (%d agents)", run.roomRef(), len(run.Agents))
	for _, a := range run.Agents {
		r.RelayGit(ctx, run.Room, Agent{ID: a.ID, Handle: a.Handle, Name: a.Name}, run.Repo, true)
	}
}

// roomFolder is the room's project folder on this computer (0128), when it
// is a folder inside the agent's workspace; "" otherwise.
func (r *Runner) roomFolder(room Room, handle string) string {
	p := strings.TrimSpace(room.ProjectPath)
	ws := r.agentWorkspace(handle)
	if p == "" || ws == "" {
		return ""
	}
	dir, root := realPath(confine.ExpandHome(p, r.Home)), realPath(confine.ExpandHome(ws, r.Home))
	if dir == "" || root == "" || (dir != root && !within(dir, root)) {
		return ""
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return ""
	}
	return dir
}

// roomCheckout is the agent's checkout of the room's repository: the
// room's project folder when it is one (0128), else CheckoutFor.
func (r *Runner) roomCheckout(room Room, handle, remote string) string {
	if f := r.roomFolder(room, handle); f != "" && gitstatus.HasRemote(f, remote) {
		return f
	}
	return r.CheckoutFor(handle, remote)
}

// folderRepo is the repository of a room's project folder (0128), when it
// is a git checkout: its first remote, and origin's default branch when
// git knows it. nil when it isn't a checkout.
func folderRepo(ctx context.Context, dir string) *RunRepo {
	remotes := gitstatus.Remotes(dir)
	if len(remotes) == 0 {
		return nil
	}
	if _, err := gitstatus.Pin(dir); err != nil {
		return nil // another repository's remotes, for one
	}
	repo := &RunRepo{Remote: remotes[0]}
	repo.Branch = gitstatus.DefaultBranch(dir)
	return repo
}
