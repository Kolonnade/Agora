package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Kolonnade/Karyatid/confine"

	"github.com/Kolonnade/Agora/internal/gitstatus"
)

// Git runs programs that a repository's settings name, outside the sandbox when
// the owner, their editor or their shell prompt asks it for a status. The
// sandbox closes the ways to that it can. After each run in the owner's
// workspace the runner looks for repositories that are prepared all the same,
// and says so in the log and in the room.

const (
	repoLookFirst = 30 * time.Second
	repoLookAfter = 10 * time.Second
)

type repoLooks struct {
	mu    sync.Mutex
	known map[string]map[string]bool // workspace → what was found so far
}

// reposBefore looks at the workspace before the first run in it. A chat run
// counts: it can write there too, and Codex has a shell even then.
func (r *Runner) reposBefore(run *Run) {
	dir := r.agentWorkspace(run.Agent.Handle)
	if dir == "" {
		return
	}
	r.repos.mu.Lock()
	defer r.repos.mu.Unlock()
	if r.repos.known[dir] != nil {
		return
	}
	if r.repos.known == nil {
		r.repos.known = map[string]map[string]bool{}
	}
	look := confine.LookAtRepositories(dir, repoLookFirst)
	known := map[string]bool{}
	for _, s := range look.All() {
		known[s] = true
		r.logf("workspace %s: already there before the first run: %s", dir, repoLine(s))
	}
	r.repos.known[dir] = known
	r.repoLookCut(dir, look)
}

func (r *Runner) repoLookCut(dir string, look *confine.Repositories) {
	if !look.Full() {
		r.noteOnce("repos "+dir, "workspace %s is too large to look through all of it for prepared git repositories after each run", dir)
	}
}

// reposAfter keeps what is new since on the run, for sayRepos.
func (r *Runner) reposAfter(run *Run) {
	dir := r.agentWorkspace(run.Agent.Handle)
	if dir == "" {
		return
	}
	r.repos.mu.Lock()
	defer r.repos.mu.Unlock()
	known := r.repos.known[dir]
	if known == nil {
		return
	}
	look := confine.LookAtRepositories(dir, repoLookAfter)
	r.repoLookCut(dir, look)
	for _, s := range look.All() {
		if !known[s] {
			known[s] = true
			run.newRepos = append(run.newRepos, s)
			r.logf("run %s: WARNING: new in workspace %s: %s", short(run.ID), dir, repoLine(s))
		}
	}
}

// repoLine is one find for a message or the log: its name comes from files in
// the workspace, so it may hold an address with a token, be very long, or read
// like a message of kolo's own. It is one line of code, never formatted text.
func repoLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '`' || !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, redactText(s))
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	return s
}

// sayRepos posts what reposAfter found as a message of its own, so it doesn't
// depend on what the agent answered, or whether it did. What can't be posted,
// as after a cancelled run (post is nil), is new again for the next run.
func (r *Runner) sayRepos(run *Run, post func(string) error) {
	found := run.newRepos
	if len(found) == 0 {
		return
	}
	run.newRepos = nil
	if post != nil {
		more := ""
		var show []string
		for _, s := range found[:min(len(found), 5)] {
			show = append(show, "`"+repoLine(s)+"`")
		}
		if len(found) > 5 {
			more = fmt.Sprintf("\n- and %d more, in the runner's log", len(found)-5)
		}
		err := post("**From kolo, not the agent:** git could run a program from these new places in the workspace. Don't use git there, or open them in an editor or a shell that asks git for the status, before you have looked at them:\n- " +
			strings.Join(show, "\n- ") + more)
		if err == nil {
			return
		}
		r.logf("run %s: posting what is new in the workspace: %v", short(run.ID), err)
	}
	r.repos.mu.Lock()
	defer r.repos.mu.Unlock()
	for _, s := range found {
		delete(r.repos.known[r.agentWorkspace(run.Agent.Handle)], s)
	}
}

// CollectGit is gitstatus.Collect for a checkout an agent may have written to,
// for a summary that goes to a room: git runs in the outer sandbox and can read
// nothing but the checkout and its repository, wherever links in them lead, and
// a copy of the owner's settings that a status needs (see statusSettings).
func CollectGit(ctx context.Context, outer, home, dir string, o gitstatus.Options) gitstatus.Summary {
	if outer != "" {
		settings, err := settingsFolder()
		if err != nil {
			return gitstatus.Summary{Remote: o.Remote, Unavailable: "status unavailable: no folder for the settings", AheadOfDefault: -1, BehindDefault: -1}
		}
		defer os.RemoveAll(settings)
		var once sync.Once
		var bad error
		o.Wrap = func(cmd *exec.Cmd) (*exec.Cmd, error) {
			if once.Do(func() { bad = statusSettings(ctx, home, settings, cmd.Env) }); bad != nil {
				return nil, bad
			}
			ro := []string{dir, settings}
			if d := lastEnv(cmd.Env, "GIT_COMMON_DIR"); d != "" {
				ro = append(ro, d)
			}
			j := NewJail(confine.Jail{Home: home, RO: ro, ProxyPort: 9})
			w, err := j.Wrap(outer, &confine.Command{Bin: cmd.Path, Args: cmd.Args[1:], Dir: cmd.Dir})
			if err != nil {
				return nil, err
			}
			in := exec.CommandContext(ctx, w.Bin, w.Args...)
			in.Dir, in.WaitDelay = cmd.Dir, cmd.WaitDelay
			in.Env = append(slices.DeleteFunc(slices.Clone(cmd.Env), func(kv string) bool { return strings.HasPrefix(kv, "XDG_CONFIG_HOME=") }),
				"HOME="+settings, "GIT_CONFIG_GLOBAL="+filepath.Join(settings, ".gitconfig"), "GIT_CONFIG_NOSYSTEM=1")
			return in, nil
		}
	}
	return gitstatus.Collect(ctx, dir, o)
}

// settingsFolder makes a folder where no agent can write, unlike the temporary
// one.
func settingsFolder() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	base = filepath.Join(base, "kolo")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	if base, err = filepath.EvalSymlinks(base); err != nil {
		return "", err
	}
	return os.MkdirTemp(base, "git-")
}

// statusSettings writes to dir/.gitconfig what a status needs of the owner's
// global and system git settings, with copies of the ignore and attributes
// files they name: without them it would list what the owner hides. environ
// names the repository, which the conditions of includes ask about.
func statusSettings(ctx context.Context, home, dir string, environ []string) error {
	files := map[string]string{} // unset is not the same as empty
	var set [][2]string
	for _, scope := range []string{"--system", "--global"} {
		cmd := exec.CommandContext(ctx, "git", "config", scope, "--includes", "-z", "--list")
		cmd.Dir = "/" // no repository's settings
		cmd.Env = append(os.Environ(), "HOME="+home, "GIT_DIR="+lastEnv(environ, "GIT_DIR"), "GIT_COMMON_DIR="+lastEnv(environ, "GIT_COMMON_DIR"), "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.Output()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue // none
		}
		for _, l := range strings.Split(string(out), "\x00") {
			switch k, v, _ := strings.Cut(l, "\n"); k {
			case "core.excludesfile", "core.attributesfile":
				files[k] = v
			case "core.autocrlf", "core.eol", "safe.directory":
				set = append(set, [2]string{k, v})
			}
		}
	}
	xdg := lastEnv(environ, "XDG_CONFIG_HOME")
	if xdg == "" {
		xdg = filepath.Join(home, ".config")
	}
	for k, name := range map[string]string{"core.excludesfile": "ignore", "core.attributesfile": "attributes"} {
		from, ok := files[k]
		if !ok {
			from = filepath.Join(xdg, "git", name)
		}
		if from = confine.ExpandHome(from, home); !filepath.IsAbs(from) {
			set = append(set, [2]string{k, from}) // empty, or in the checkout
			continue
		}
		b, err := readRegularFile(from, 4<<20)
		if errors.Is(err, os.ErrNotExist) {
			b, err = nil, nil
		}
		if err != nil {
			return fmt.Errorf("reading your git settings: %w", err)
		}
		to := filepath.Join(dir, name)
		if err := os.WriteFile(to, b, 0o600); err != nil {
			return err
		}
		set = append(set, [2]string{k, to})
	}
	for _, kv := range set {
		cmd := exec.CommandContext(ctx, "git", "config", "--file", filepath.Join(dir, ".gitconfig"), "--add", kv[0], kv[1])
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git config: %w: %.200s", err, out)
		}
	}
	return nil
}

// readRegularFile reads a file of the owner's, also through links, up to limit
// bytes.
func readRegularFile(p string, limit int64) ([]byte, error) {
	p, err := filepath.EvalSymlinks(p)
	if err != nil {
		return nil, err
	}
	dir, err := os.OpenRoot(filepath.Dir(p))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return readIn(dir, filepath.Base(p), limit)
}

// lastEnv is the value of name in environ that a program gets: the last.
func lastEnv(environ []string, name string) string {
	for _, kv := range slices.Backward(environ) {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v
		}
	}
	return ""
}

// CollectGitHere is CollectGit for a program that isn't a runner.
func CollectGitHere(ctx context.Context, dir string, o gitstatus.Options) gitstatus.Summary {
	outer, err := confine.OuterSandbox(ctx)
	if err != nil {
		return gitstatus.Summary{Remote: o.Remote, Unavailable: "no sandbox to read it in", AheadOfDefault: -1, BehindDefault: -1}
	}
	home, _ := os.UserHomeDir()
	return CollectGit(ctx, outer, home, dir, o)
}
