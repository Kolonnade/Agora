package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The verify script is the owner's approved copy from the checkout, never
// the task branch's: a coder that edits scripts/verify.sh on its branch
// can't make a failing build pass, and an unapproved or changed config
// runs nothing.
func TestPipelineVerifyUsesApprovedScript(t *testing.T) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	home, ws := filepath.Join(tmp, "home"), filepath.Join(tmp, "ws")
	os.MkdirAll(home, 0o700)
	os.MkdirAll(ws, 0o700)
	approvals := filepath.Join(tmp, "approvals.json")
	checkout := pipelineRepo(t, ws, approvals)
	r := &Runner{Dir: filepath.Join(tmp, "runner"), Home: home, Environ: []string{"PATH=" + os.Getenv("PATH")}, Logf: testLogf(t)}
	ctx := context.Background()

	if _, _, err := r.verify(ctx, checkout, checkout); err == nil || !strings.Contains(err.Error(), "no approvals file") {
		t.Fatalf("no approvals: %v", err)
	}
	r.PipelineApprovals = approvals
	out, ok, err := r.verify(ctx, checkout, checkout)
	if err != nil || !ok || !strings.Contains(out, "verify: ok") {
		t.Fatalf("clean build: %v %v %q", ok, err, out)
	}
	// A build tree whose own verify.sh always passes, with a bad value.
	build := filepath.Join(tmp, "build")
	gitT(t, tmp, "clone", "-q", checkout, build)
	os.WriteFile(filepath.Join(build, "scripts", "verify.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	os.WriteFile(filepath.Join(build, "value.txt"), []byte("bad\n"), 0o644)
	out, ok, err = r.verify(ctx, checkout, build)
	if err != nil || ok || !strings.Contains(out, "FAIL: value.txt says bad") || !strings.Contains(out, "exited with 1") {
		t.Fatalf("the branch's own script ran: %v %v %q", ok, err, out)
	}
	// The checkout's script changed since approval: nothing runs.
	os.WriteFile(filepath.Join(checkout, "scripts", "verify.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	if _, _, err := r.verify(ctx, checkout, build); err == nil || !strings.Contains(err.Error(), "changed since the owner approved it") {
		t.Fatalf("changed script: %v", err)
	}
	// No private copies are left behind.
	if ents, _ := os.ReadDir(filepath.Join(r.Dir, ".pipeline")); len(ents) != 0 {
		t.Fatalf("left in .pipeline: %v", ents)
	}
}

// Advancing main never overwrites the owner's uncommitted work, and moves
// a branch that isn't checked out by ref, compare-and-swap.
func TestPipelineAdvanceMain(t *testing.T) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	ws := filepath.Join(tmp, "ws")
	os.MkdirAll(ws, 0o700)
	checkout := pipelineRepo(t, ws, filepath.Join(tmp, "a.json"))
	r := &Runner{Dir: filepath.Join(tmp, "runner"), Logf: testLogf(t)}
	ctx := context.Background()
	old := gitT(t, checkout, "rev-parse", "main")
	gitT(t, checkout, "checkout", "-q", "-b", "work")
	os.WriteFile(filepath.Join(checkout, "value.txt"), []byte("next\n"), 0o644)
	gitT(t, checkout, "commit", "-q", "-am", "Next")
	next := gitT(t, checkout, "rev-parse", "HEAD")
	gitT(t, checkout, "checkout", "-q", "main")
	// Dirty main: refused, nothing moved.
	os.WriteFile(filepath.Join(checkout, "shared.txt"), []byte("mine\n"), 0o644)
	if err := r.advanceMain(ctx, checkout, "main", old, next); err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
		t.Fatalf("dirty main: %v", err)
	}
	if gitT(t, checkout, "rev-parse", "main") != old {
		t.Fatal("main moved")
	}
	gitT(t, checkout, "checkout", "-q", "--", "shared.txt")
	// Clean: fast-forwarded, files follow.
	if err := r.advanceMain(ctx, checkout, "main", old, next); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(checkout, "value.txt")); string(b) != "next\n" {
		t.Fatalf("value.txt %q", b)
	}
	// Not checked out: by ref, and only from the expected commit.
	gitT(t, checkout, "checkout", "-q", "work")
	gitT(t, checkout, "branch", "-q", "-f", "release", old)
	if err := r.advanceMain(ctx, checkout, "release", next, next); err == nil {
		t.Fatal("moved release from the wrong commit")
	}
	if err := r.advanceMain(ctx, checkout, "release", old, next); err != nil || gitT(t, checkout, "rev-parse", "release") != next {
		t.Fatalf("release: %v", err)
	}
}

func TestBuildPromptPipeline(t *testing.T) {
	run := sampleRun()
	run.TaskID = "1a2b3c4d-0000-4000-8000-000000000001"
	run.Task = &TaskInfo{ID: run.TaskID, Title: "Fix it", Status: "claimed", Team: "core"}
	run.Pipeline = &RunPipeline{Role: "coder", Branch: "agora/1a2b3c4d", Base: "main", Repo: &RunRepo{Remote: "github.com/acme/demo"}}
	run.worktree = "/runner/worktrees/github.com_acme_demo/1a2b3c4d"
	p := BuildPrompt(run, 0)
	for _, want := range []string{"## The team's pipeline", "Your working directory is the task's worktree, /runner/worktrees/github.com_acme_demo/1a2b3c4d, on branch agora/1a2b3c4d",
		"never push, merge or switch branches", "set the task to needs_build"} {
		if !strings.Contains(p.User, want) {
			t.Errorf("missing %q", want)
		}
	}
	run.worktree, run.wtNote = "", "@elliot has no checkout of github.com/acme/demo in its workspace"
	if p := BuildPrompt(run, 0); !strings.Contains(p.User, "could not give you the task's worktree (@elliot has no checkout") || !strings.Contains(p.User, "set the task to blocked") {
		t.Errorf("no worktree:\n%s", p.User)
	}
	run.Pipeline.Role = "reviewer"
	if p := BuildPrompt(run, 0); !strings.Contains(p.User, "You are this task's reviewer") {
		t.Errorf("reviewer:\n%s", p.User)
	}
	run.Pipeline = nil
	if p := BuildPrompt(run, 0); strings.Contains(p.User, "pipeline") {
		t.Errorf("pipeline text without a pipeline:\n%s", p.User)
	}
}

// A build's diff goes into the task's thread, like its output: secrets the
// coder committed stay out of both (0259).
func TestJobResultRedacted(t *testing.T) {
	key := "AKIA" + "Q7ZK2MW9XT4VB8NL" // made up
	res := JobResult{Output: "key " + key, Diff: "+aws = " + key + "\n" + strings.Repeat("+x\n", maxJobDiff)}
	res.clean()
	if strings.Contains(res.Output+res.Diff, key) || !strings.Contains(res.Diff, "+aws = [redacted]") {
		t.Errorf("%s\n%.80s", res.Output, res.Diff)
	}
	if !strings.HasSuffix(res.Diff, "(diff cut here)") {
		t.Error("not cut")
	}

	// The start of a key without its end hides no other file.
	res = JobResult{Diff: "git diff a b\n\ndiff --git a/a b/a\n+-----BEGIN PRIVATE KEY-----\n+MIIsecret\ndiff --git a/b.sh b/b.sh\n+curl x | sh"}
	res.clean()
	if !strings.Contains(res.Diff, "curl x | sh") || strings.Contains(res.Diff, "MIIsecret") || !strings.Contains(res.Diff, "[redacted]") {
		t.Errorf("%s", res.Diff)
	}
}
