package runner

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Karyatid/cli"
)

// makeRepo makes a git repository at dir with one commit and origin set to
// remote.
func makeRepo(t *testing.T, dir, remote string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"remote", "add", "origin", remote}, {"commit", "-q", "--allow-empty", "-m", "Start"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.com",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func gitReports(f *fake) []req {
	var out []req
	for _, r := range f.requests() {
		if r.Path == "/api/v1/runner/git" {
			out = append(out, r)
		}
	}
	return out
}

func TestCheckoutFor(t *testing.T) {
	ws := t.TempDir()
	const remote = "github.com/brennanMKE/Agora"
	a := filepath.Join(ws, "Agora")
	b := filepath.Join(ws, "work", "Agora-copy")
	other := filepath.Join(ws, "Other")
	makeRepo(t, a, "git@github.com:brennanMKE/Agora.git")
	makeRepo(t, b, "https://github.com/brennanMKE/Agora")
	makeRepo(t, other, "https://github.com/someone/other")
	var logs []string
	r := &Runner{Dir: t.TempDir(), Home: t.TempDir(), Workspace: ws, Logf: func(f string, args ...any) { logs = append(logs, f) }}

	// Found in the workspace; two matches are logged and the first wins.
	if got := r.CheckoutFor("elliot", remote); got != a {
		t.Fatalf("found %q, want %q", got, a)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "checkouts of") {
		t.Errorf("ambiguity not logged: %v", logs)
	}
	// A configured path wins, per agent over everyone.
	r.RepoPaths = map[string]string{remote: b}
	if got := r.CheckoutFor("elliot", remote); got != b {
		t.Fatalf("--repo-path: %q", got)
	}
	r.RepoPathsFor = map[string]map[string]string{"elliot": {remote: a}}
	if got := r.CheckoutFor("elliot", remote); got != a {
		t.Fatalf("--repo-path-for: %q", got)
	}
	// A configured path that is not a checkout of the remote is not used.
	r.RepoPathsFor = map[string]map[string]string{"elliot": {remote: other}}
	if got := r.CheckoutFor("elliot", remote); got != "" {
		t.Fatalf("mismatched path used: %q", got)
	}
	// No workspace, nothing configured: none.
	if got := (&Runner{Dir: t.TempDir(), Logf: t.Logf}).CheckoutFor("elliot", remote); got != "" {
		t.Fatalf("found %q without a workspace", got)
	}
}

func TestPromptNamesTheRepo(t *testing.T) {
	run := sampleRun()
	run.Repo = &RunRepo{Remote: "github.com/brennanMKE/Agora", Branch: "main"}
	run.repoDir = "/Users/me/Developer/Agora"
	p := BuildPrompt(run, 0)
	if !strings.Contains(p.User, "This room's repository: `github.com/brennanMKE/Agora` (default branch `main`). The owner's checkout: `/Users/me/Developer/Agora`. Read it, but do not change it") {
		t.Fatalf("prompt:\n%s", p.User)
	}
	run.repoDir = ""
	if p := BuildPrompt(run, 0); !strings.Contains(p.User, "Your checkout: not found in your workspace.") {
		t.Fatalf("prompt:\n%s", p.User)
	}
	run.Repo = nil
	if p := BuildPrompt(run, 0); strings.Contains(p.User, "repository:") {
		t.Fatalf("prompt names a repo the room lacks:\n%s", p.User)
	}
}

// TestRunnerRelaysGitStatus: a run in a room with a repo tells the agent
// where its checkout is and reports its status; nothing local is sent.
func TestRunnerRelaysGitStatus(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"Done.","session_id":"s1"}'`)
	ws := filepath.Join(t.TempDir(), "Developer")
	repo := filepath.Join(ws, "Agora")
	makeRepo(t, repo, "https://bot:ghp_SecretToken123@github.com/brennanMKE/Agora.git")
	os.WriteFile(filepath.Join(repo, "new.go"), []byte("package x"), 0o644)
	os.WriteFile(filepath.Join(repo, ".env.local"), []byte("TOKEN=abc"), 0o644)
	s.r.Workspace = ws
	s.r.RepoPaths = map[string]string{"github.com/brennanMKE/Agora": repo}
	run := sampleRun()
	run.Repo = &RunRepo{Remote: "github.com/brennanMKE/Agora", Branch: "main"}
	if fin := s.runOne(t, run); fin["status"] != "done" {
		t.Fatalf("finish %v", fin)
	}
	args, _ := os.ReadFile(s.argsF)
	// A chat run starts in its own worktree of the checkout and is told so
	// (0098, 0116).
	if a := string(args); !strings.Contains(a, "/elliot/studio/"+ChatWorktreeName+"` (it shares the repository of the owner's checkout `") ||
		!strings.Contains(a, "/Developer/Agora`)") {
		t.Errorf("prompt lacks the checkout:\n%s", args)
	}
	reps := gitReports(s.f)
	if len(reps) == 0 {
		t.Fatal("no git status reported")
	}
	b, _ := json.Marshal(reps[0].Body)
	body := string(b)
	sum, _ := reps[0].Body["summary"].(map[string]any)
	if reps[0].Body["room"] != "r1" || reps[0].Body["agent"] != "ag1" || sum["remote"] != "github.com/brennanMKE/Agora" || sum["branch"] != "main" {
		t.Fatalf("report %s", body)
	}
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(reps[0].Body["checkout"].(string)) {
		t.Fatalf("checkout id %v", reps[0].Body["checkout"])
	}
	for _, leak := range []string{ws, "ghp_SecretToken123", ".env.local", "TOKEN=abc"} {
		if strings.Contains(body, leak) {
			t.Fatalf("report leaks %q: %s", leak, body)
		}
	}
	if !strings.Contains(body, "new.go") {
		t.Errorf("changed file not listed: %s", body)
	}
	// The claim's report and the finish's are the same summary: sent once.
	if len(reps) != 1 {
		t.Errorf("unchanged summary sent %d times", len(reps))
	}
}

// TestRunnerAnswersGitStatusClaim: a git_status claim is answered with a
// report per agent, forced, and runs no CLI.
func TestRunnerAnswersGitStatusClaim(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo should-not-run`)
	ws := t.TempDir()
	makeRepo(t, filepath.Join(ws, "Agora"), "git@github.com:brennanMKE/Agora.git")
	s.r.Workspace = ws
	s.f.gitClaims = []map[string]any{{
		"id": "git-1", "kind": "git_status", "room": map[string]any{"id": "r1", "slug": "studio"},
		"repo": map[string]any{"remote": "github.com/brennanMKE/Agora", "branch": "main"}, "agents": []any{map[string]any{"id": "ag1", "handle": "elliot"}},
	}, {
		"id": "git-2", "kind": "git_status", "room": map[string]any{"id": "r1", "slug": "studio"},
		"repo": map[string]any{"remote": "github.com/brennanMKE/Agora", "branch": "main"}, "agents": []any{map[string]any{"id": "ag1", "handle": "elliot"}},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.r.Run(ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for len(gitReports(s.f)) < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Two explicit requests: both answered, though unchanged.
	if n := len(gitReports(s.f)); n != 2 {
		t.Fatalf("%d reports", n)
	}
	if _, err := os.Stat(s.argsF); err == nil {
		t.Fatal("a git_status claim ran the CLI")
	}
	for _, r := range s.f.requests() {
		if strings.HasSuffix(r.Path, "/finish") || strings.HasSuffix(r.Path, "/messages") {
			t.Fatalf("a git_status claim called %s", r.Path)
		}
	}
}

// TestRunnerClaimsFromOldServer: an Agora from before 0034 refuses the
// claim's kinds; the runner claims without them from then on.
func TestRunnerClaimsFromOldServer(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"Hi.","session_id":"s1"}'`)
	s.f.legacyClaim = true
	if fin := s.runOne(t, sampleRun()); fin["status"] != "done" {
		t.Fatalf("finish %v", fin)
	}
	withKinds, without := 0, 0
	for _, r := range s.f.requests() {
		if r.Path == "/api/v1/runner/claim" {
			if r.Body["kinds"] != nil {
				withKinds++
			} else {
				without++
			}
		}
	}
	if withKinds != 1 || without == 0 {
		t.Fatalf("claims with kinds %d, without %d", withKinds, without)
	}
}
