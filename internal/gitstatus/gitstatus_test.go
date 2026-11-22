package gitstatus

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNormalizeRemote(t *testing.T) {
	good := map[string]string{
		"github.com/brennanMKE/Agora":                        "github.com/brennanMKE/Agora",
		"https://github.com/brennanMKE/Agora.git":            "github.com/brennanMKE/Agora",
		"https://GitHub.com/brennanMKE/Agora/":               "github.com/brennanMKE/Agora",
		"https://user:ghp_s3cr3tT0ken@github.com/o/r.git":    "github.com/o/r",
		"https://x-access-token:abc@github.com:443/o/r":      "github.com/o/r",
		"http://oauth2:glpat-xyz@gitlab.example.com/g/sub/r": "gitlab.example.com/g/sub/r",
		"git@github.com:o/r.git":                             "github.com/o/r",
		"github.com:o/r":                                     "github.com/o/r",
		"ssh://git@github.com:22/o/r.git":                    "github.com/o/r",
		"git://example.org/o/r":                              "example.org/o/r",
		"token@github.com/o/r":                               "github.com/o/r",
	}
	for in, want := range good {
		got, err := NormalizeRemote(in)
		if err != nil || got != want {
			t.Errorf("NormalizeRemote(%q) = %q, %v; want %q", in, got, err, want)
		}
		if strings.ContainsAny(got, "@:") || strings.Contains(got, "s3cr3t") || strings.Contains(got, "glpat") || strings.Contains(got, "oauth2") {
			t.Errorf("credentials survived in %q", got)
		}
	}
	bad := []string{
		"", "/Users/me/Developer/Agora", "~/Developer/Agora", "./repo", "file:///tmp/repo", "github.com", "github.com/o",
		"https://github.com/o/../r", "github.com/o/r; rm -rf /", "github.com/o/$(id)", "github.com/-o/r", "github.com/o/r\nx",
		"ftp://github.com/o/r", "github.com/a/b/c/d/e/f/g", "nodots/o/r", "--upload-pack=x/o/r",
	}
	for _, in := range bad {
		if got, err := NormalizeRemote(in); err == nil {
			t.Errorf("NormalizeRemote(%q) = %q, want an error", in, got)
		}
	}
}

func TestValidBranch(t *testing.T) {
	for _, b := range []string{"main", "release/1.2", "agent/elliot/fix-0034", "v1.0_x"} {
		if !ValidBranch(b) {
			t.Errorf("ValidBranch(%q) = false", b)
		}
	}
	for _, b := range []string{"", "-x", "--output=/tmp/x", "a..b", "main...HEAD", "a b", "a;b", "$(id)", "x/", "x.lock", "a//b", "@{u}", "HEAD~1"} {
		if ValidBranch(b) {
			t.Errorf("ValidBranch(%q) = true", b)
		}
	}
}

func TestParseStatus(t *testing.T) {
	out := strings.Join([]string{
		"# branch.oid 1234567890abcdef1234567890abcdef12345678",
		"# branch.head feature/x",
		"# branch.upstream origin/feature/x",
		"# branch.ab +3 -1",
		"1 M. N... 100644 100644 100644 aaa bbb staged.go",
		"1 .M N... 100644 100644 100644 aaa bbb dir/modified file.go",
		"1 MM N... 100644 100644 100644 aaa bbb both.go",
		"2 R. N... 100644 100644 100644 aaa bbb R100 new.go", "old.go",
		"u UU N... 100644 100644 100644 100644 aaa bbb ccc conflict.go",
		"? .env.local",
		"? notes.txt",
		"",
	}, "\x00")
	var s Summary
	parseStatus(&s, []byte(out), func(rel string) bool { return strings.HasPrefix(filepath.Base(rel), ".env") })
	if s.Branch != "feature/x" || s.Upstream != "origin/feature/x" || s.Ahead != 3 || s.Behind != 1 || s.Head[:7] != "1234567" {
		t.Fatalf("branch %+v", s)
	}
	if s.Staged != 3 || s.Modified != 2 || s.Untracked != 2 || s.Conflicted != 1 || s.Denied != 1 {
		t.Fatalf("counts staged=%d modified=%d untracked=%d conflicted=%d denied=%d", s.Staged, s.Modified, s.Untracked, s.Conflicted, s.Denied)
	}
	var names []string
	for _, f := range s.Files {
		names = append(names, f.Path+":"+f.State)
	}
	want := "staged.go:staged dir/modified file.go:modified both.go:modified new.go:staged conflict.go:conflicted notes.txt:untracked"
	if strings.Join(names, " ") != want {
		t.Fatalf("files %q\nwant  %q", strings.Join(names, " "), want)
	}
}

func TestParseWorktreesDropsPaths(t *testing.T) {
	out := "worktree /Users/me/Developer/Agora\x00HEAD aaaa\x00branch refs/heads/main\x00\x00worktree /Users/me/wt/x\x00HEAD bbbb\x00detached\x00\x00"
	ws := parseWorktrees([]byte(out))
	if len(ws) != 2 || !ws[0].Main || ws[0].Branch != "main" || ws[0].Head != "aaaa" || !ws[1].Detached || ws[1].Main {
		t.Fatalf("worktrees %+v", ws)
	}
}

func TestClampBoundsEverything(t *testing.T) {
	s := Summary{Branch: strings.Repeat("b", 1000) + "\nx", Head: "ZZZ", Ahead: -5, AheadOfDefault: -9}
	for range 80 {
		s.Files = append(s.Files, File{Path: "f", State: "weird"})
	}
	for range 40 {
		s.Commits = append(s.Commits, Commit{Hash: "abc", Subject: "line1\nline2"})
	}
	s.Clamp()
	if len(s.Branch) > maxText || strings.Contains(s.Branch, "\n") || s.Head != "" || s.Ahead != 0 || s.AheadOfDefault != -1 {
		t.Fatalf("clamped %+v", s)
	}
	if len(s.Files) != MaxFiles || s.FilesOmitted != 30 || s.Files[0].State != "modified" || len(s.Commits) != MaxCommits || s.Commits[0].Subject != "line1 line2" {
		t.Fatalf("lists %d %d %d %+v", len(s.Files), s.FilesOmitted, len(s.Commits), s.Commits[0])
	}
}

func TestThrottle(t *testing.T) {
	th := &Throttle{Every: 30 * time.Second, Keepalive: 10 * time.Minute}
	now := time.Now()
	if ok, _ := th.Decide("k", "h1", now, false); !ok {
		t.Fatal("first report not sent")
	}
	th.Mark("k", "h1", now)
	if ok, _ := th.Decide("k", "h1", now.Add(time.Minute), false); ok {
		t.Fatal("unchanged summary sent again")
	}
	if ok, wait := th.Decide("k", "h2", now.Add(10*time.Second), false); ok || wait != 20*time.Second {
		t.Fatalf("changed summary within the window: send=%v wait=%s", ok, wait)
	}
	if ok, _ := th.Decide("k", "h2", now.Add(31*time.Second), false); !ok {
		t.Fatal("changed summary after the window not sent")
	}
	if ok, _ := th.Decide("k", "h1", now.Add(11*time.Minute), false); !ok {
		t.Fatal("unchanged summary not sent after the keepalive")
	}
	if ok, _ := th.Decide("k", "h1", now.Add(time.Second), true); !ok {
		t.Fatal("forced report not sent")
	}
	// A throttle kept in a file survives a new process.
	p := filepath.Join(t.TempDir(), "git-throttle.json")
	f := LoadThrottle(p)
	f.Mark("k", "h1", now)
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
	if ok, _ := LoadThrottle(p).Decide("k", "h1", now.Add(time.Second), false); ok {
		t.Fatal("throttle state was not kept")
	}
}

func TestCheckoutIDHidesPath(t *testing.T) {
	salt, err := LoadSalt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, b := CheckoutID(salt, "/Users/me/Developer/Agora"), CheckoutID(salt, "/Users/me/Developer/Agora/")
	if a != b || len(a) != 16 || strings.Contains(a, "Agora") {
		t.Fatalf("ids %q %q", a, b)
	}
	if CheckoutID([]byte("other salt 123456"), "/Users/me/Developer/Agora") == a {
		t.Fatal("id does not depend on the salt")
	}
}

// gitRepo makes a repository with one commit and origin set to remote.
func gitRepo(t *testing.T, dir, remote string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Tester", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=Tester",
			"GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run("init", "-q", "-b", "main")
	run("remote", "add", "origin", remote)
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-q", "-m", "First commit")
	run("update-ref", "refs/remotes/origin/main", "HEAD")
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.go")
	run("commit", "-q", "-m", "Second commit")
	run("branch", "--set-upstream-to=origin/main")
}

func TestCollectAndFind(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "Agora")
	gitRepo(t, repo, "https://bot:ghp_token123@github.com/brennanMKE/Agora.git")
	other := filepath.Join(root, "Other")
	gitRepo(t, other, "git@github.com:someone/else.git")
	// Uncommitted work, including a secret-looking file.
	os.WriteFile(filepath.Join(repo, "README.md"), []byte("changed\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "notes.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(repo, ".env"), []byte("SECRET=1"), 0o644)
	exec.Command("git", "-C", repo, "stash", "list").Run()

	found := Find([]string{root}, "github.com/brennanMKE/Agora", 3, time.Second)
	if len(found) != 1 || found[0] != repo {
		t.Fatalf("Find = %v", found)
	}
	if !HasRemote(repo, "github.com/brennanMKE/Agora") || HasRemote(other, "github.com/brennanMKE/Agora") {
		t.Fatal("HasRemote")
	}

	s := Collect(context.Background(), repo, Options{Remote: "github.com/brennanMKE/Agora", DefaultBranch: "main", Commits: 5,
		Deny: func(rel string) bool { return strings.HasPrefix(filepath.Base(rel), ".env") }})
	if s.Unavailable != "" {
		t.Fatalf("unavailable: %s", s.Unavailable)
	}
	if s.Branch != "main" || s.Upstream != "origin/main" || s.Ahead != 1 || s.Behind != 0 || s.AheadOfDefault != 1 || s.BehindDefault != 0 {
		t.Fatalf("branch %+v", s)
	}
	if s.Modified != 1 || s.Untracked != 2 || s.Denied != 1 || len(s.Files) != 2 {
		t.Fatalf("files %+v denied %d", s.Files, s.Denied)
	}
	if len(s.Commits) != 2 || s.Commits[0].Subject != "Second commit" || s.Commits[0].Author != "Tester" || s.Commits[0].Time.IsZero() {
		t.Fatalf("commits %+v", s.Commits)
	}
	if len(s.Worktrees) != 1 || s.Worktrees[0].Branch != "main" {
		t.Fatalf("worktrees %+v", s.Worktrees)
	}
	// Nothing local leaks: no path, no credentials, no file contents.
	b, _ := jsonOf(s)
	for _, leak := range []string{root, "ghp_token123", "SECRET", "changed"} {
		if strings.Contains(b, leak) {
			t.Fatalf("summary leaks %q: %s", leak, b)
		}
	}

	// A broken checkout is reported as unavailable, not an error.
	u := Collect(context.Background(), t.TempDir(), Options{Remote: "github.com/o/r"})
	if u.Unavailable == "" {
		t.Fatalf("expected unavailable: %+v", u)
	}
	// So is one that takes too long.
	slow := filepath.Join(t.TempDir(), "slowgit")
	os.WriteFile(slow, []byte("#!/bin/sh\nsleep 5\n"), 0o755)
	start := time.Now()
	u = Collect(context.Background(), repo, Options{Remote: "github.com/o/r", Git: slow, Timeout: 200 * time.Millisecond})
	if u.Unavailable == "" || time.Since(start) > 2*time.Second {
		t.Fatalf("slow git: %+v after %s", u, time.Since(start))
	}
	// A hostile default branch never reaches git as an option.
	s2 := Collect(context.Background(), repo, Options{Remote: "github.com/o/r", DefaultBranch: "--output=" + filepath.Join(root, "pwned")})
	if _, err := os.Stat(filepath.Join(root, "pwned")); err == nil || s2.DefaultBranch != "" {
		t.Fatalf("default branch was passed to git: %+v", s2)
	}
}

func jsonOf(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}
