package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
	for _, rt := range []string{Claude, Codex, OpenCode} {
		j := job(t, rt, AccessChat, "", "", "")
		os.MkdirAll(j.StateDir, 0o700)
		j.StartDir = filepath.Join(j.WorkDir, "repo")
		inv, err := Build(rt, "/bin/"+rt, j)
		if err != nil {
			t.Fatal(err)
		}
		if inv.Dir != j.StartDir {
			t.Errorf("%s: starts in %q, want the checkout %q", rt, inv.Dir, j.StartDir)
		}
		a := inv.Args
		switch rt {
		case Claude:
			if v, _ := flagValue(a, "--add-dir"); v != j.WorkDir {
				t.Errorf("claude --add-dir %q, want the workspace", v)
			}
			if !strings.Contains(claudeSettings(j, true), `"additionalDirectories":["`+j.WorkDir+`"]`) {
				t.Errorf("claude settings miss the workspace: %s", claudeSettings(j, true))
			}
		case Codex:
			if v, _ := flagValue(a, "-C"); v != j.StartDir {
				t.Errorf("codex -C %q", v)
			}
			if !slices.Contains(a, `sandbox_workspace_write.writable_roots=["`+j.WorkDir+`"]`) {
				t.Errorf("codex writable roots miss the workspace: %q", a)
			}
		case OpenCode:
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
	j := job(t, Codex, AccessChat, "", "", "")
	inv, _ := Build(Codex, "/bin/codex", j)
	if inv.Dir != j.WorkDir || slices.ContainsFunc(inv.Args, func(s string) bool { return strings.Contains(s, "writable_roots") }) {
		t.Errorf("no start dir: dir %q args %q", inv.Dir, inv.Args)
	}
}

func TestStartDirPromptAndSession(t *testing.T) {
	run := sampleRun()
	run.Repo = &RunRepo{Remote: "github.com/Kolonnade/Agora", Branch: "main"}
	before := sessionFingerprint(run)
	run.repoDir, run.startDir = "/w/Agora", "/w/Agora"
	if n := run.repoNote(); !strings.Contains(n, "working in your checkout of it: `/w/Agora`") || !strings.Contains(n, "AGENTS.md") {
		t.Errorf("repo note %q", n)
	}
	if sessionFingerprint(run) == before {
		t.Error("starting in the checkout must start a new CLI session")
	}
}
