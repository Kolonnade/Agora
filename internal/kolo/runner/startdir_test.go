package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Karyatid/runtime"

	"github.com/Kolonnade/Karyatid/cli"
)

// A chat run in a room linked to a repository starts in the agent's
// checkout when it is inside the workspace (0098).
func TestChatStartDir(t *testing.T) {
	ws := t.TempDir()
	repo := filepath.Join(ws, "Kolonnade", "Agora")
	os.MkdirAll(repo, 0o755)
	outside := t.TempDir()
	real := func(p string) string { r, _ := filepath.EvalSymlinks(p); return r }

	run := sampleRun()
	run.repoDir = repo
	if got := chatStartDir(run, ws); got != real(repo) {
		t.Errorf("checkout inside the workspace: %q, want %q", got, real(repo))
	}
	for name, mod := range map[string]func(r *Run){
		"no checkout":        func(r *Run) { r.repoDir = "" },
		"outside workspace":  func(r *Run) { r.repoDir = outside },
		"the workspace":      func(r *Run) { r.repoDir = ws },
		"missing directory":  func(r *Run) { r.repoDir = filepath.Join(ws, "gone") },
		"task worktree":      func(r *Run) { r.worktree = filepath.Join(ws, "wt") },
		"sibling name match": func(r *Run) { r.repoDir = ws + "-other" },
	} {
		r := sampleRun()
		r.repoDir = repo
		mod(r)
		if got := chatStartDir(r, ws); got != "" {
			t.Errorf("%s: %q, want the workspace (\"\")", name, got)
		}
	}
}

func TestStartDirCommands(t *testing.T) {
	for _, rt := range []string{cli.Claude, cli.Codex, cli.OpenCode} {
		j := job(t, rt, map[bool]string{true: AccessWorkspace, false: AccessChat}[rt == cli.Claude], "", "", "")
		os.MkdirAll(j.StateDir, 0o700)
		j.StartDir = filepath.Join(j.WorkDir, "repo")
		inv, err := runtime.Build(rt, "/bin/"+rt, j)
		if err != nil {
			t.Fatal(err)
		}
		if inv.Dir != j.StartDir {
			t.Errorf("%s: starts in %q, want the checkout %q", rt, inv.Dir, j.StartDir)
		}
		a := inv.Args
		switch rt {
		case cli.Claude:
			if v, _ := flagValue(a, "--add-dir"); v != j.WorkDir {
				t.Errorf("claude --add-dir %q, want the workspace", v)
			}
			if set, _ := flagValue(a, "--settings"); !strings.Contains(set, `"additionalDirectories":["`+j.WorkDir+`"]`) {
				t.Errorf("claude settings miss the workspace: %s", set)
			}
		case cli.Codex:
			if v, _ := flagValue(a, "-C"); v != j.StartDir {
				t.Errorf("codex -C %q", v)
			}
			if prof := codexProfileOf(t, j, inv); !strings.Contains(prof, "writable_roots = [\""+j.WorkDir+"\"]\n") {
				t.Errorf("codex writable roots miss the workspace: %s", prof)
			}
		case cli.OpenCode:
			if v, _ := flagValue(a, "--dir"); v != j.StartDir {
				t.Errorf("opencode --dir %q", v)
			}
			var cfg struct {
				Permission map[string]any `json:"permission"`
			}
			json.Unmarshal([]byte(strings.TrimPrefix(inv.Env[0], "OPENCODE_CONFIG_CONTENT=")), &cfg)
			ext, _ := cfg.Permission["external_directory"].(map[string]any)
			if ext[j.WorkDir+"/**"] != "allow" || ext["*"] != "deny" {
				t.Errorf("opencode external_directory %v", cfg.Permission["external_directory"])
			}
		}
	}
	// Without a start directory nothing changes.
	j := job(t, cli.Codex, AccessChat, "", "", "")
	inv, _ := runtime.Build(cli.Codex, "/bin/cli", j)
	if inv.Dir != j.WorkDir || strings.Contains(codexProfileOf(t, j, inv), "writable_roots") {
		t.Errorf("no start dir: dir %q args %q", inv.Dir, inv.Args)
	}
}

func TestStartDirPromptAndSession(t *testing.T) {
	run := sampleRun()
	run.Repo = &RunRepo{Remote: "github.com/Kolonnade/Agora", Branch: "main"}
	before := sessionFingerprint(run)
	run.repoDir, run.startDir = "/w/Agora", "/r/elliot/studio/wt-main"
	if n := run.repoNote(); !strings.Contains(n, "your own worktree of it: `/r/elliot/studio/wt-main`") || !strings.Contains(n, "AGENTS.md") ||
		!strings.Contains(n, "git switch -c agent/") || !strings.Contains(n, "`/w/Agora`") || !strings.Contains(n, "read-only to you") {
		t.Errorf("repo note %q", n)
	}
	if sessionFingerprint(run) == before {
		t.Error("starting in the checkout must start a new CLI session")
	}
}

// ownerRepo makes a bare origin and the owner's checkout of it in ws,
// on main with AGENTS.md, and returns the checkout.
func ownerRepo(t *testing.T, tmp, ws string) (checkout, origin string) {
	t.Helper()
	origin, checkout = filepath.Join(tmp, "origin.git"), filepath.Join(ws, "app")
	gitT(t, tmp, "init", "-q", "--bare", "-b", "main", origin)
	gitT(t, tmp, "clone", "-q", origin, checkout)
	os.WriteFile(filepath.Join(checkout, "AGENTS.md"), []byte("# rules\n"), 0o644)
	gitT(t, checkout, "checkout", "-q", "-b", "main")
	gitT(t, checkout, "add", ".")
	gitT(t, checkout, "commit", "-q", "-m", "first")
	gitT(t, checkout, "push", "-q", "-u", "origin", "main")
	return checkout, origin
}

// A run in a room linked to a repository works in its own worktree of
// the owner's checkout, which stays as it was (0116).
func TestChatWorktree(t *testing.T) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	ws := filepath.Join(tmp, "ws")
	checkout, origin := ownerRepo(t, tmp, ws)
	r := &Runner{Dir: filepath.Join(tmp, "runner"), Logf: testLogf(t)}
	fetchForWorktree = true // the origin is a local folder
	defer func() { fetchForWorktree = false }()
	run := sampleRun()
	run.Repo = &RunRepo{Remote: "github.com/o/app", Branch: "main"}
	run.repoDir = checkout
	work := r.WorkDir(run)
	os.MkdirAll(work, 0o700)
	ctx := context.Background()

	wt, err := r.chatWorktree(ctx, run, chatStartDir(run, ws), work)
	if err != nil || wt != filepath.Join(work, ChatWorktreeName) {
		t.Fatalf("worktree %q: %v", wt, err)
	}
	if _, err := os.Stat(filepath.Join(wt, "AGENTS.md")); err != nil {
		t.Errorf("no AGENTS.md in the worktree: %v", err)
	}
	if b := gitT(t, wt, "rev-parse", "--abbrev-ref", "HEAD"); b != "HEAD" {
		t.Errorf("worktree on %q, want a detached HEAD", b)
	}
	// Someone pushes; a clean, detached worktree follows origin/main.
	other := filepath.Join(tmp, "other")
	gitT(t, tmp, "clone", "-q", origin, other)
	gitT(t, other, "commit", "-q", "--allow-empty", "-m", "second")
	gitT(t, other, "push", "-q", "origin", "main")
	if _, err := r.chatWorktree(ctx, run, checkout, work); err != nil {
		t.Fatal(err)
	}
	if got := gitT(t, wt, "log", "-1", "--format=%s"); got != "second" {
		t.Errorf("worktree at %q, want origin/main's latest", got)
	}
	// On the agent's branch it is left alone.
	gitT(t, wt, "switch", "-q", "-c", "agent/elliot/x")
	gitT(t, other, "commit", "-q", "--allow-empty", "-m", "third")
	gitT(t, other, "push", "-q", "origin", "main")
	if _, err := r.chatWorktree(ctx, run, checkout, work); err != nil {
		t.Fatal(err)
	}
	if b := gitT(t, wt, "rev-parse", "--abbrev-ref", "HEAD"); b != "agent/elliot/x" {
		t.Errorf("worktree moved off the agent's branch: %q", b)
	}
	// The owner's checkout: still on main, clean, at its own commit.
	if b := gitT(t, checkout, "rev-parse", "--abbrev-ref", "HEAD"); b != "main" {
		t.Errorf("owner's checkout on %q", b)
	}
	if st := gitT(t, checkout, "status", "--porcelain"); st != "" {
		t.Errorf("owner's checkout dirty: %q", st)
	}
	// A deleted worktree is made again.
	os.RemoveAll(wt)
	if _, err := r.chatWorktree(ctx, run, checkout, work); err != nil {
		t.Fatalf("again after deletion: %v", err)
	}
}

// Only the owner's checkouts inside a shared workspace are protected; the
// others are not writable to a run in the first place (0116).
func TestOwnerCheckouts(t *testing.T) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	ws, outside := filepath.Join(tmp, "ws"), filepath.Join(tmp, "elsewhere")
	for _, d := range []string{"ws/a", "ws/b", "ws/c", "elsewhere"} {
		os.MkdirAll(filepath.Join(tmp, d), 0o700)
	}
	r := &Runner{Home: tmp, RepoPaths: map[string]string{"x": filepath.Join(ws, "b"), "y": outside},
		RepoPathsFor: map[string]map[string]string{"elliot": {"z": "~/ws/c"}, "other": {"z": filepath.Join(ws, "d")}}}
	run := sampleRun()
	run.Agent.Handle, run.repoDir = "elliot", filepath.Join(ws, "a")
	got := r.ownerCheckouts(run, &Workspace{Dir: ws, Shared: true})
	want := []string{filepath.Join(ws, "a"), filepath.Join(ws, "b"), filepath.Join(ws, "c"), filepath.Join(ws, "d")}
	if !slices.Equal(got, want) {
		t.Errorf("checkouts %q, want %q", got, want)
	}
	if got := r.ownerCheckouts(run, &Workspace{Dir: ws}); got != nil {
		t.Errorf("private workspace: %q", got)
	}
}
