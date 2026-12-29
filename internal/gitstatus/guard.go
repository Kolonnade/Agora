package gitstatus

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Guard returns environ for running git in dir, a checkout an agent may
// have written to, so that git runs no program the checkout names (0257):
//
//   - The commands of its content filters (filter.<name>.clean, smudge,
//     process) are emptied. Git runs them to compare a changed file.
//   - Git never fetches: a repository can name a transport that is a
//     command, and a partial clone fetches what it misses.
//   - The working tree is dir, whatever core.worktree says, so git lists no
//     other folder, and the repository is the checkout's own (see Pin).
//
// The caller turns off hooks and fsmonitor with -c, and submodules with
// --ignore-submodules=all: git runs a process of its own in each.
func Guard(ctx context.Context, bin, dir string, environ []string) ([]string, error) {
	pin, err := Pin(dir)
	if err != nil {
		return nil, err
	}
	env := append(append([]string{}, environ...), pin...)
	env = append(env, "GIT_ALLOW_PROTOCOL=none", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
	cmd := exec.CommandContext(ctx, bin, "config", "--includes", "--name-only", "-z", "--get-regexp", `^filter\.`)
	cmd.Dir, cmd.Env = dir, env
	cmd.WaitDelay = 500 * time.Millisecond
	out, err := cmd.Output()
	var ee *exec.ExitError
	if err != nil && !(errors.As(err, &ee) && ee.ExitCode() == 1) { // 1: none
		return nil, fmt.Errorf("reading the checkout's filters: %w", err)
	}
	seen := map[string]bool{}
	var kv [][2]string
	for _, k := range strings.Split(string(out), "\x00") {
		i := strings.LastIndex(k, ".")
		if i < 0 || seen[k[:i]] {
			continue
		}
		seen[k[:i]] = true
		for _, v := range []string{"clean", "smudge", "process"} {
			kv = append(kv, [2]string{k[:i] + "." + v, ""})
		}
		kv = append(kv, [2]string{k[:i] + ".required", "false"})
	}
	// In variables, not -c: a filter's name may hold a "=".
	n := 0
	for _, e := range environ {
		if v, ok := strings.CutPrefix(e, "GIT_CONFIG_COUNT="); ok {
			n, _ = strconv.Atoi(v)
		}
	}
	for _, p := range kv {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n, p[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, p[1]))
		n++
	}
	if len(kv) > 0 {
		env = append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(n))
	}
	return env, nil
}

// Dirty reports whether the checkout in dir has uncommitted changes, or
// path (relative to dir) has, when it is given. It runs none of the
// checkout's own commands.
func Dirty(ctx context.Context, dir, path string) (bool, error) {
	env, err := Guard(ctx, "git", dir, os.Environ())
	if err != nil {
		return false, err
	}
	args := []string{"status", "--porcelain", "--ignore-submodules=all"}
	if path != "" {
		args = append(args, "--", path)
	}
	out, err := git(ctx, nil, "git", dir, env, args...)
	return err == nil && len(strings.TrimSpace(string(out))) > 0, err
}

// PlainCheckout reports whether the git config of the checkout in dir is a
// repository's own .git/config: that is the file an agent's sandbox keeps
// it from writing. A .git file can name any folder as the repository,
// one the agent made too.
func PlainCheckout(dir string) bool {
	cfg := configFile(dir)
	if cfg == "" {
		return false
	}
	real, err := filepath.EvalSymlinks(cfg)
	return err == nil && filepath.Base(real) == "config" && filepath.Base(filepath.Dir(real)) == ".git"
}
