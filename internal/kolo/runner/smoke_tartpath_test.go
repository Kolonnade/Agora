package runner_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

// TestSmokeLiveTartPath (0188) checks, in a real Claude Code (haiku) live
// coder granted Tart (TestSmokeLiveTart's setup), that the commands its
// Bash tool runs find kolo's gateway tart, tart-golden and tart-lease,
// whatever the owner's zsh startup files do to PATH, and that tart-golden
// require finds the golden image. Same switches as TestSmokeLiveTart, plus:
//
//   - AGORA_SMOKE_OWNER_ZDOTDIR: a folder used as the owner's zsh startup
//     folder (ZDOTDIR in the runner's environment, passed through to the
//     CLI too), for a .zshenv other than ~/.zshenv;
//   - AGORA_SMOKE_RUNNER_PATH: the runner's PATH (default this process's);
//   - AGORA_SMOKE_WORKSPACE: the runner's workspace (the owner's real one,
//     for its sandbox rules; the test works in a folder of its own there).
func TestSmokeLiveTartPath(t *testing.T) {
	zd := os.Getenv("AGORA_SMOKE_OWNER_ZDOTDIR")
	s := newTartSmoke(t, func(r *runner.Runner) {
		var env []string
		for _, kv := range r.Environ {
			if strings.HasPrefix(kv, "ZDOTDIR=") || strings.HasPrefix(kv, "KOLO_VM_GATE=") ||
				(strings.HasPrefix(kv, "PATH=") && os.Getenv("AGORA_SMOKE_RUNNER_PATH") != "") {
				continue
			}
			env = append(env, kv)
		}
		if p := os.Getenv("AGORA_SMOKE_RUNNER_PATH"); p != "" {
			env = append(env, "PATH="+p)
		}
		if zd != "" {
			env = append(env, "ZDOTDIR="+zd)
			r.ExtraEnv = append(r.ExtraEnv, "ZDOTDIR")
		}
		r.Environ = env
	})
	out := filepath.Join(s.proj, "path-check.txt")
	// The Bash tool's own shell, a zsh script's (zsh -c: .zshenv) and a
	// login zsh's (also /etc/zprofile's path_helper and .zprofile), as
	// make ui-test's scripts and E14's coders ran them.
	cmd := `{ echo "SHELL=$SHELL ZDOTDIR=$ZDOTDIR BASH_ENV=$BASH_ENV"; echo "PATH=$PATH"; for f in ~/.zshenv "$KOLO_OWNER_ZDOTDIR/.zshenv" ~/bin/tart-golden /opt/homebrew/bin/tart; do if [ -r "$f" ]; then echo "readable $f"; else echo "unreadable $f"; fi; done; command -v tart tart-golden tart-lease; echo "-- zsh -c:"; zsh -c 'command -v tart tart-golden tart-lease'; echo "-- zsh -lc:"; zsh -lc 'command -v tart tart-golden tart-lease; echo "owner zshenv ran: MACROOT_NAME=${MACROOT_NAME-unset} KOLO_OWNER_ZDOTDIR=$KOLO_OWNER_ZDOTDIR"'; echo "-- bash -c:"; bash -c 'command -v tart tart-golden tart-lease'; echo "-- tart-golden require:"; tart-golden require; echo "exit: $?"; echo "-- zsh -lc tart-golden require:"; zsh -lc 'tart-golden require'; echo "exit: $?"; } > path-check.txt 2>&1; cat path-check.txt`
	body := "**Task:** #0001 VM check\n\nRun exactly this, as one Bash command in the project folder, and reply with its complete output verbatim (nothing else; don't change other files or tasks):\n\n```sh\n" + cmd + "\n```"
	start := time.Now()
	res, err := s.r.Execute(s.ctx, s.mk("smoke-path-1", "assignment", "claimed", body))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	t.Logf("run (%s) answered:\n%s", time.Since(start).Round(time.Second), res.Text)
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("the check wrote nothing: %v", err)
	}
	got := string(b)
	t.Logf("path-check.txt, written by the CLI's Bash tool:\n%s", got)
	lines := strings.Split(strings.TrimSpace(got), "\n")
	var resolved []string
	for _, l := range lines {
		if strings.HasPrefix(l, "/") && !strings.Contains(l, " ") {
			resolved = append(resolved, l)
		}
	}
	if len(resolved) != 12 {
		t.Errorf("command -v resolved %d names, want 12 (3 in each of 4 shells): %q", len(resolved), resolved)
	}
	for i, p := range resolved {
		if !strings.Contains(p, "/.kolo-vm-live-") {
			t.Errorf("%s (shell %d) resolves to %s, not kolo's gateway", filepath.Base(p), i/3+1, p)
		}
	}
	if strings.Count(got, "requirements met") != 2 || strings.Count(got, "exit: 0") != 2 || strings.Contains(got, "no golden image") {
		t.Errorf("tart-golden require did not find the golden image, in the Bash tool's shell or a login zsh")
	}
	if strings.Contains(s.log(), "one-shot, not live") {
		t.Errorf("the run was not live")
	}
}
