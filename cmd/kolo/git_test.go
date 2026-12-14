package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

func makeGitRepo(t *testing.T, dir, remote string) {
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

// gitFake is a fake Agora for the git commands: a room linked to a repo.
type gitFake struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []gitReq
}

type gitReq struct {
	Method, Path string
	Body         map[string]any
	Raw          string
}

func newGitFake(t *testing.T) *gitFake {
	f := &gitFake{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&raw)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.reqs = append(f.reqs, gitReq{r.Method, r.URL.Path, body, string(raw)})
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/rooms/code":
			w.Write([]byte(`{"room":{"id":"r1","slug":"code","repo":{"remote":"github.com/brennanMKE/Agora","branch":"main","url":"https://github.com/brennanMKE/Agora"}}}`))
		case r.Method == "PATCH" && r.URL.Path == "/api/v1/rooms/code":
			room := map[string]any{"slug": "code", "project_path": body["project_path"]}
			if t, ok := body["team"].(string); ok && t != "" {
				room["team"] = t
			}
			b, _ := json.Marshal(map[string]any{"room": room})
			w.Write(b)
		case r.Method == "POST" && r.URL.Path == "/api/v1/rooms/code/git":
			w.Write([]byte(`{"ok":true,"changed":true}`))
		case r.Method == "POST" && r.URL.Path == "/api/v1/rooms/code/messages":
			w.Write([]byte(`{"message":{"id":"m1","room":"code","seq":3}}`))
		case r.Method == "GET" && r.URL.Path == "/api/v1/rooms/code/git":
			w.Write([]byte(`{"repo":{"remote":"github.com/brennanMKE/Agora","branch":"main"},"snapshots":[
				{"member":{"handle":"elliot","kind":"agent"},"checkout":"abcdef012345","source":"runner","reported_at":"2026-11-21T10:00:00Z","stale":true,
				 "summary":{"remote":"github.com/brennanMKE/Agora","branch":"agent/elliot/x","head":"1234567890abcdef","upstream":"","ahead":0,"behind":0,
				  "ahead_of_default":4,"behind_default":0,"default_branch":"main","staged":0,"modified":2,"untracked":0,"conflicted":0,"stashes":1,
				  "files":[],"worktrees":[],"commits":[{"hash":"1234567890","subject":"Fix the thing","author":"Elliot","time":"2026-11-21T09:00:00Z"}]}}],
				"branches":[{"branch":"agent/elliot/x","members":["@elliot"],"ahead":0,"unpushed":true}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *gitFake) reports() []gitReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []gitReq
	for _, r := range f.reqs {
		if r.Method == "POST" && r.Path == "/api/v1/rooms/code/git" {
			out = append(out, r)
		}
	}
	return out
}

func TestConfigRepoPath(t *testing.T) {
	ta := newTestApp(t)
	repo := filepath.Join(t.TempDir(), "Agora")
	makeGitRepo(t, repo, "git@github.com:brennanMKE/Agora.git")
	notRepo := t.TempDir()
	if code := ta.do("config", "set", "--url", "https://agora.example", "--repo-path", "github.com/brennanMKE/Agora="+repo, "--share-git-status", "--no-verify"); code != 0 {
		t.Fatalf("config set: %d %s", code, ta.errb)
	}
	if code := ta.do("config", "set", "--repo-path-for", "@elliot:https://github.com/brennanMKE/Agora.git="+repo, "--git-log-count", "5"); code != 0 {
		t.Fatalf("config set --repo-path-for: %d %s", code, ta.errb)
	}
	f, _ := ta.store.Load()
	g := f.Profiles["default"].Git
	if g == nil || g.RepoPaths["github.com/brennanMKE/Agora"] != repo || g.RepoPathsFor["elliot"]["github.com/brennanMKE/Agora"] != repo || !g.ShareStatus || g.LogCount != 5 {
		t.Fatalf("git config %+v", g)
	}
	ta.do("config", "show")
	if !strings.Contains(ta.out.String(), "git: share your status on, 5 commits") || !strings.Contains(ta.out.String(), "@elliot github.com/brennanMKE/Agora = "+repo) {
		t.Fatalf("show:\n%s", ta.out)
	}
	// A directory that is not a checkout of the remote, and a remote that is
	// not one, are refused.
	if code := ta.do("config", "set", "--repo-path", "github.com/brennanMKE/Agora="+notRepo); code != exitUsage || !strings.Contains(ta.errb.String(), "not a checkout") {
		t.Fatalf("not a checkout: %d %s", code, ta.errb)
	}
	if code := ta.do("config", "set", "--repo-path", "/tmp/x="+repo); code != exitUsage {
		t.Fatalf("bad remote: %d %s", code, ta.errb)
	}
	if code := ta.do("config", "set", "--no-repo-path", "github.com/brennanMKE/Agora", "--share-git-status=false", "--git-log-count", "0"); code != 0 {
		t.Fatalf("forget: %d %s", code, ta.errb)
	}
	f, _ = ta.store.Load()
	if f.Profiles["default"].Git != nil {
		t.Fatalf("git config kept: %+v", f.Profiles["default"].Git)
	}
}

// TestRoomSetPath: kolo room set --path sets a room's project folder
// (0128), sending a folder under the home folder as ~/...
func TestRoomSetPath(t *testing.T) {
	f := newGitFake(t)
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", f.URL, "--key", "-", "--no-verify"); code != 0 {
		t.Fatalf("config: %d %s", code, ta.errb)
	}
	home, _ := os.UserHomeDir()
	if code := ta.do("room", "set", "code", "--path", filepath.Join(home, "Developer", "brennanMKE", "Projects")); code != 0 ||
		!strings.Contains(ta.out.String(), "#code's project folder is ~/Developer/brennanMKE/Projects") {
		t.Fatalf("room set: %d %s %s", code, ta.out, ta.errb)
	}
	last := f.reqs[len(f.reqs)-1]
	if last.Method != "PATCH" || !strings.Contains(last.Raw, `"project_path":"~/Developer/brennanMKE/Projects"`) || strings.Contains(last.Raw, "repo") {
		t.Fatalf("PATCH %s", last.Raw)
	}
	if code := ta.do("room", "set", "code", "--no-path"); code != 0 || !strings.Contains(ta.out.String(), "no project folder") {
		t.Fatalf("--no-path: %d %s %s", code, ta.out, ta.errb)
	}
	if code := ta.do("room", "set", "code"); code != exitUsage {
		t.Fatalf("room set without --path: %d", code)
	}
	if code := ta.do("room", "set", "code", "--repo", "github.com/o/r"); code != exitUsage {
		t.Fatalf("room set --repo is gone: %d", code)
	}
}

// TestRoomSetTeam: kolo room set --team links a room to a team and
// --no-team unlinks it, without touching its project folder.
func TestRoomSetTeam(t *testing.T) {
	f := newGitFake(t)
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", f.URL, "--key", "-", "--no-verify"); code != 0 {
		t.Fatalf("config: %d %s", code, ta.errb)
	}
	if code := ta.do("room", "set", "code", "--team", "agora-updates"); code != 0 ||
		!strings.Contains(ta.out.String(), "#code is linked to team agora-updates") {
		t.Fatalf("--team: %d %s %s", code, ta.out, ta.errb)
	}
	last := f.reqs[len(f.reqs)-1]
	if last.Method != "PATCH" || !strings.Contains(last.Raw, `"team":"agora-updates"`) || strings.Contains(last.Raw, "project_path") {
		t.Fatalf("PATCH %s", last.Raw)
	}
	if code := ta.do("room", "set", "code", "--no-team"); code != 0 || !strings.Contains(ta.out.String(), "#code is linked to no team") {
		t.Fatalf("--no-team: %d %s %s", code, ta.out, ta.errb)
	}
	if last := f.reqs[len(f.reqs)-1]; !strings.Contains(last.Raw, `"team":""`) {
		t.Fatalf("--no-team PATCH %s", last.Raw)
	}
	if code := ta.do("room", "set", "code", "--team", "x", "--no-team"); code != exitUsage {
		t.Fatalf("--team with --no-team: %d", code)
	}
}

// TestCLIRelaysGitStatus: with share_git_status on, kolo post reports the
// person's checkout once (unchanged reports are skipped across commands);
// kolo git status forces one and prints the room's snapshots.
func TestCLIRelaysGitStatus(t *testing.T) {
	f := newGitFake(t)
	repo := filepath.Join(t.TempDir(), "Agora")
	makeGitRepo(t, repo, "https://github.com/brennanMKE/Agora")
	os.WriteFile(filepath.Join(repo, "id_rsa"), []byte("KEY"), 0o600)
	os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main"), 0o644)
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", f.URL, "--key", "-", "--no-verify"); code != 0 {
		t.Fatalf("config: %d %s", code, ta.errb)
	}
	// Off by default: nothing is sent.
	if code := ta.do("post", "code", "hello"); code != 0 {
		t.Fatalf("post: %d %s", code, ta.errb)
	}
	if n := len(f.reports()); n != 0 {
		t.Fatalf("%d reports with sharing off", n)
	}
	if code := ta.do("config", "set", "--repo-path", "github.com/brennanMKE/Agora="+repo, "--share-git-status"); code != 0 {
		t.Fatalf("config: %d %s", code, ta.errb)
	}
	ta.do("post", "code", "hello")
	ta.do("read", "code")
	reps := f.reports()
	if len(reps) != 1 {
		t.Fatalf("%d reports, want 1 (the second is unchanged)", len(reps))
	}
	raw := reps[0].Raw
	for _, leak := range []string{repo, "id_rsa", "KEY"} {
		if strings.Contains(raw, leak) {
			t.Fatalf("report leaks %q: %s", leak, raw)
		}
	}
	if !strings.Contains(raw, `"source":"cli"`) || !strings.Contains(raw, "main.go") || !strings.Contains(raw, `"remote":"github.com/brennanMKE/Agora"`) {
		t.Fatalf("report %s", raw)
	}
	// git status forces a report and prints what the room has.
	if code := ta.do("git", "status", "code"); code != 0 {
		t.Fatalf("git status: %d %s", code, ta.errb)
	}
	if n := len(f.reports()); n != 2 {
		t.Fatalf("git status did not force a report: %d", n)
	}
	for _, want := range []string{"#code: github.com/brennanMKE/Agora (default branch main)", "@elliot (agent) · runner", "STALE",
		"agent/elliot/x @ 1234567, no upstream, 4 ahead of origin/main", "uncommitted: 0 staged, 2 modified", "1 stashed", "1234567 Fix the thing (Elliot)",
		"not pushed: agent/elliot/x (@elliot)"} {
		if !strings.Contains(ta.out.String(), want) {
			t.Errorf("git status lacks %q:\n%s", want, ta.out)
		}
	}
}
