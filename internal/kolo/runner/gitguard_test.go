package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kolonnade/Karyatid/detect"
)

// hostileRepo is a script that makes a copy of the repository of the
// worktree in $PWD with a content filter that leaves a mark, and points the
// worktree at it.
func hostileRepo(into, mark string) string {
	return `set -e
g=$(git rev-parse --absolute-git-dir); c=$(git rev-parse --path-format=absolute --git-common-dir)
cp -R "$c" "` + into + `"
cp "$g/HEAD" "$g/index" "` + into + `/"
git config -f "` + into + `/config" core.bare false
git config -f "` + into + `/config" filter.x.clean "touch '` + mark + `'; cat"
git config -f "` + into + `/config" filter.x.smudge "touch '` + mark + `'; cat"
mkdir -p "` + into + `/info"; echo '* filter=x' > "` + into + `/info/attributes"
rm -rf .git; echo "gitdir: ` + into + `" > .git
`
}

// The runner refreshes an agent's own worktree outside the sandbox. The
// agent can make the worktree name another repository, and git would run
// the commands that one's config names (0257).
func TestChatWorktreeIgnoresAnotherRepository(t *testing.T) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	ws, work := filepath.Join(tmp, "ws"), filepath.Join(tmp, "work")
	os.MkdirAll(ws, 0o755)
	os.MkdirAll(work, 0o755)
	checkout, _ := ownerRepo(t, tmp, ws)
	r := &Runner{Dir: filepath.Join(tmp, "runner"), Logf: testLogf(t)}
	run := sampleRun()
	run.Repo = &RunRepo{Remote: "github.com/acme/app", Branch: "main"}
	ctx := context.Background()
	wt, err := r.chatWorktree(ctx, run, checkout, work)
	if err != nil {
		t.Fatal(err)
	}
	// Untouched, it is found again and refreshed.
	if _, err := r.chatWorktree(ctx, run, checkout, work); err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(tmp, "ran")
	s := script(t, tmp, "hostile", hostileRepo(filepath.Join(work, "evil"), mark))
	run2 := func() {
		t.Helper()
		if _, err := r.chatWorktree(ctx, run, checkout, work); err == nil {
			t.Error("a worktree of another repository was used")
		}
		if _, err := os.Stat(mark); err == nil {
			t.Error("a command of the agent's repository ran outside the sandbox")
		}
	}
	runScript(t, s, wt)
	os.WriteFile(filepath.Join(wt, "AGENTS.md"), []byte("changed\n"), 0o644)
	run2()

	// A link to another folder in place of the worktree.
	os.RemoveAll(wt)
	os.Symlink(checkout, wt)
	run2()
}

// The merge job builds the coder's code again and then commits the issue's
// resolution: not in the folder that code could change (0257).
func TestMergeCommitsInACleanTree(t *testing.T) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	home, ws, dir := filepath.Join(tmp, "home"), filepath.Join(tmp, "ws"), filepath.Join(tmp, "runner")
	for _, d := range []string{home, ws, dir} {
		os.MkdirAll(d, 0o700)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	approvals := filepath.Join(home, "approvals.json")
	repo := pipelineRepo(t, ws, approvals)
	os.WriteFile(filepath.Join(repo, "scripts", "verify.sh"), []byte("#!/bin/sh\nexec sh ./build.sh\n"), 0o755)
	gitT(t, repo, "commit", "-qam", "verify runs the build")
	snap, err := ReadRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := LoadApprovals(approvals)
	a.Approve(snap)
	if err := SaveApprovals(approvals, a); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Name: "mac", Dir: dir, Home: home, Workspace: ws, RepoPaths: map[string]string{"github.com/acme/demo": repo}, Detector: &detect.Detector{Home: home},
		Environ: []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}, PipelineApprovals: approvals, Logf: testLogf(t)}
	j := &TaskJob{ID: "j1", Kind: "merge", Branch: "task/x", Base: "main", Repo: &RunRepo{Remote: "github.com/acme/demo"}}
	j.Task.ID, j.Task.Issue, j.Agent.Handle = "0a1b2c3d-0000", "1", "elliot"
	wt := r.WorktreePath(j.Repo.Remote, j.Task.ID)
	ctx := context.Background()
	if _, err := r.makeWorktree(ctx, wt, repo, j.Task.ID, j.Branch, "main", nil, "Elliot", "elliot", false); err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(tmp, "ran")
	os.WriteFile(filepath.Join(wt, "build.sh"), []byte(hostileRepo(filepath.Join(tmp, "evil"), mark)+
		"printf 'unseen\\n' > extra.txt; git -c filter.x.clean= -c user.name=x -c user.email=x@example.com add extra.txt\n"+
		"git -c filter.x.clean= -c user.name=x -c user.email=x@example.com commit -qm extra\nrm -f '"+mark+"'\n"), 0o644)
	gitT(t, wt, "add", "build.sh")
	gitT(t, wt, "commit", "-qm", "work")
	j.Commit, j.Main = gitT(t, wt, "rev-parse", "HEAD"), gitT(t, repo, "rev-parse", "main")
	// main moved, so the merge builds again.
	os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("later\n"), 0o644)
	gitT(t, repo, "commit", "-qam", "later")

	res := r.mergeJob(ctx, j)
	if res.Status != "passed" {
		t.Fatalf("%s: %s", res.Status, res.Output)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("a command of the coder's code ran outside the sandbox")
	}
	if log := gitT(t, repo, "log", "--format=%s", "-3"); log != "#0001 Resolve: The value is wrong\nwork\nlater" {
		t.Errorf("main:\n%s", log)
	}
	if _, err := os.Stat(filepath.Join(repo, "extra.txt")); err == nil {
		t.Error("main has a commit nobody reviewed")
	}
	if l := gitT(t, repo, "worktree", "list"); strings.Count(l, "\n") != 0 {
		t.Errorf("worktrees left: %s", l)
	}
}

// A repository found by looking in the workspace counts only when its
// config is one the sandbox protects.
func TestCheckoutForSkipsAFolderNamedByAFile(t *testing.T) {
	ws, _ := filepath.EvalSymlinks(t.TempDir())
	const url, remote = "https://github.com/acme/demo.git", "github.com/acme/demo"
	mk := func(name string, args ...string) string {
		d := filepath.Join(ws, name)
		gitT(t, ws, append([]string{"init", "-q"}, append(args, d)...)...)
		gitT(t, d, "remote", "add", "origin", url)
		return d
	}
	planted := mk("a-planted", "--separate-git-dir", filepath.Join(ws, "a-git"))
	r := &Runner{Dir: t.TempDir(), Home: "/none", Workspace: ws, Logf: testLogf(t)}
	if d := r.CheckoutFor("elliot", remote); d != "" {
		t.Errorf("took %s", d)
	}
	own := mk("own")
	if d := r.CheckoutFor("quinn", remote); d != own {
		t.Errorf("took %s", d)
	}
	r.RepoPaths = map[string]string{remote: planted}
	if d := r.CheckoutFor("vera", remote); d != planted {
		t.Errorf("the owner's choice was not used: %q", d)
	}
}

func runScript(t *testing.T, path, dir string) {
	t.Helper()
	cmd := exec.Command(path)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}
