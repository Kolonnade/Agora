package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Kolonnade/Karyatid/confine"

	"github.com/Kolonnade/Agora/internal/gitstatus"
)

// Git runs programs that a repository's settings name, outside the sandbox when
// the owner, their editor or their shell prompt asks it for a status. The
// sandbox closes the ways to that it can. After each run in the owner's
// workspace the runner looks for repositories that are prepared all the same,
// and says so in the log and under the agent's answer.

const (
	repoLookFirst = 30 * time.Second
	repoLookAfter = 10 * time.Second
)

type repoLooks struct {
	mu    sync.Mutex
	known map[string]map[string]bool // workspace → what was found so far
}

// reposBefore looks at the workspace before the first run in it.
func (r *Runner) reposBefore(run *Run) {
	dir := r.agentWorkspace(run.Agent.Handle)
	if dir == "" || run.access() == AccessChat {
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
		r.logf("workspace %s: already there before the first run: %s", dir, s)
	}
	r.repos.known[dir] = known
	r.repoLookCut(dir, look)
}

func (r *Runner) repoLookCut(dir string, look *confine.Repositories) {
	if !look.Full() {
		r.noteOnce("repos "+dir, "workspace %s is too large to look through all of it for prepared git repositories after each run", dir)
	}
}

// reposAfter reports what is new since, and adds it to the answer.
func (r *Runner) reposAfter(run *Run, out *Output) {
	dir := r.agentWorkspace(run.Agent.Handle)
	if dir == "" || run.access() == AccessChat {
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
	var found []string
	for _, s := range look.All() {
		if !known[s] {
			known[s] = true
			found = append(found, s)
			r.logf("run %s: WARNING: new in workspace %s: %s", short(run.ID), dir, s)
		}
	}
	if len(found) == 0 || out == nil {
		return
	}
	more := ""
	if len(found) > 5 {
		more = fmt.Sprintf("\n- and %d more, in the runner's log", len(found)-5)
		found = found[:5]
	}
	out.Text = strings.TrimSpace(out.Text+"\n\n**From kolo, not the agent:** git could run a program from these new places in the workspace. Don't use git there, or open them in an editor or a shell that asks git for the status, before you have looked at them:\n- "+
		strings.Join(found, "\n- ")) + more
}

// CollectGit is gitstatus.Collect for a checkout an agent may have written to,
// for a summary that goes to a room: git runs in the outer sandbox and can read
// nothing but the checkout and its repository, wherever links in them lead.
func CollectGit(ctx context.Context, outer, home, dir string, o gitstatus.Options) gitstatus.Summary {
	if outer != "" {
		o.Wrap = func(cmd *exec.Cmd) (*exec.Cmd, error) {
			ro := append([]string{dir}, gitConfigFiles(ctx, home)...)
			for _, e := range cmd.Env {
				if d, ok := strings.CutPrefix(e, "GIT_COMMON_DIR="); ok {
					ro = append(ro, d)
				}
			}
			j := NewJail(confine.Jail{Home: home, RO: ro, ProxyPort: 9})
			w, err := j.Wrap(outer, &confine.Command{Bin: cmd.Path, Args: cmd.Args[1:], Dir: cmd.Dir})
			if err != nil {
				return nil, err
			}
			in := exec.CommandContext(ctx, w.Bin, w.Args...)
			in.Dir, in.Env, in.WaitDelay = cmd.Dir, cmd.Env, cmd.WaitDelay
			return in, nil
		}
	}
	return gitstatus.Collect(ctx, dir, o)
}

// gitConfigFiles are the owner's own git settings and the files they name:
// without the ignore file, a status would list what the owner hides.
func gitConfigFiles(ctx context.Context, home string) []string {
	files := []string{filepath.Join(home, ".gitconfig"), filepath.Join(home, ".config", "git")}
	for _, scope := range []string{"--global", "--system"} {
		cmd := exec.CommandContext(ctx, "git", "config", scope, "--includes", "--show-origin", "-z", "--list")
		cmd.Dir = "/" // no repository's settings
		cmd.Env = append(os.Environ(), "HOME="+home, "GIT_DIR=/dev/null", "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.Output()
		if err != nil {
			continue // none
		}
		f := strings.Split(string(out), "\x00") // origin, then key and value
		for i := 0; i+1 < len(f); i += 2 {
			from := strings.TrimPrefix(f[i], "file:")
			files = append(files, from)
			k, v, _ := strings.Cut(f[i+1], "\n")
			if k == "core.excludesfile" || k == "core.attributesfile" || k == "include.path" || strings.HasPrefix(k, "includeif.") && strings.HasSuffix(k, ".path") {
				if v = confine.ExpandHome(v, home); !filepath.IsAbs(v) {
					v = filepath.Join(filepath.Dir(from), v)
				}
				files = append(files, v)
			}
		}
	}
	files = slices.DeleteFunc(files, func(p string) bool { _, err := os.Stat(p); return !filepath.IsAbs(p) || err != nil })
	slices.Sort(files)
	return slices.Compact(files)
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
