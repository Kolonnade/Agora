package runner_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Agora/internal/kolo/runtimehost"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/detect"
	"github.com/Kolonnade/Karyatid/usage"
)

// TestSmokeLiveQueue (0173, 0181) runs a real coder with --live-runtimes:
// kolo starts `kolo runtime-host` (this test binary) as its own process,
// which starts the real CLI (haiku) under kolo's outer sandbox, with the
// env scrubbed, against the fake Agora's two-task queue. Run 1 finishes
// both tasks and sends them to review; run 2, the review asking for
// changes on task 1, is delivered into the same live process and session
// as its second turn (no new start, no resume), and run 2's usage is its
// own turn's, not the session's running total. It costs a few cents, so
// it runs only with AGORA_RUNNER_SMOKE=1.
func TestSmokeLiveQueue(t *testing.T) {
	if os.Getenv("AGORA_RUNNER_SMOKE") != "1" {
		t.Skip("set AGORA_RUNNER_SMOKE=1 to run the real CLI")
	}
	if goruntime.GOOS != "darwin" {
		t.Skip("Seatbelt smoke test")
	}
	for _, rt := range []string{cli.Claude, cli.Codex} {
		t.Run(rt, func(t *testing.T) {
			if rt == cli.Codex && os.Getenv("AGORA_RUNNER_SMOKE_CODEX") != "1" {
				t.Skip("set AGORA_RUNNER_SMOKE_CODEX=1 for Codex too")
			}
			smokeLiveQueue(t, rt)
		})
	}
}

func smokeLiveQueue(t *testing.T, rt string) {
	d := &detect.Detector{}
	if d.Bin(rt) == "" {
		t.Skip(rt + " not installed")
	}
	mech, err := confine.OuterSandbox(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	home, _ = filepath.EvalSymlinks(home)
	root, err := os.MkdirTemp(home, ".agora-smoke-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	ws := filepath.Join(root, "ws")
	proj := filepath.Join(ws, "proj")
	os.MkdirAll(proj, 0o700)
	os.WriteFile(filepath.Join(proj, "AGENTS.md"), []byte("# Test project\n\nEach task names a file to create. Create it, then commit it on the current branch with the task's title as the message. No tests, no review steps of your own: the task's reviewer is @dennis.\n"), 0o600)
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = proj
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	git("init", "-q", "-b", "main")
	git("config", "user.name", "Elliot")
	git("config", "user.email", "elliot@example.com")
	git("add", ".")
	git("commit", "-q", "-m", "Start")

	me, reviewers := "elliot", []string{"dennis"}
	a := runner.NewTestAgora(t, []map[string]any{
		{"id": taskA, "title": "#0001 Add alpha.txt", "status": "open", "assignee": me, "reviewers": reviewers,
			"room": "studio", "team": "core", "message_id": "m-task-1", "waits_on": []string{},
			"body": "Issues, in order:\n1. #0001 — Add alpha.txt\n\nCreate alpha.txt containing the line: alpha. Its reviewer may ask for a small follow-up in the same file."},
		{"id": taskB, "title": "#0002 Add beta.txt", "status": "open", "assignee": me, "reviewers": reviewers,
			"room": "studio", "team": "core", "message_id": "m-task-2", "waits_on": []string{taskA},
			"body": "Issues, in order:\n1. #0002 — Add beta.txt\n\nCreate beta.txt containing the single line: beta"},
	})
	var mu sync.Mutex
	var logs []string
	logf := func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
		t.Logf(format, args...)
	}
	m := &runtimehost.Manager{Dir: filepath.Join(root, "h"), Exe: os.Args[0], Args: []string{}, Env: []string{liveHostEnv + "=1"}, Logf: logf}
	r := &runner.Runner{
		Client: client.New(a.URL(), runner.RunnerKeyForTest), Name: "smoke", Dir: filepath.Join(root, "runner"), Version: "test",
		Detector: d, Timeout: 10 * time.Minute, HeartbeatEvery: time.Hour, Outer: mech, Home: home, Workspace: ws,
		SessionTurns: runner.DefaultSessionTurns, SessionChars: runner.DefaultSessionChars, SessionContext: runner.DefaultSessionContext,
		LiveRuntimes: true, Live: m,
		Logf: logf,
	}
	r.Environ = os.Environ()
	r.Policy.Outer = true
	os.MkdirAll(r.Dir, 0o700)
	runner.UseState(r, filepath.Join(r.Dir, "state.json"))
	key := "ag1/queue:r1"
	t.Cleanup(func() {
		if v, err := os.ReadFile(m.ViewPath(key)); err == nil {
			t.Logf("host view:\n%s", v)
		}
	})

	model, effort := "haiku", ""
	if rt == cli.Codex {
		model, effort = "", "low" // the account's default model
	}
	mk := func(id, reason string, k int, status, body string) *runner.Run {
		run := runner.SampleRunForTest()
		run.ID, run.Reason = id, reason
		run.Agent.Runtime, run.Agent.Model, run.Agent.Effort, run.Agent.Access = rt, model, effort, runner.AccessWorkspace
		run.Agent.Owner = runner.Person{ID: "u-owner", Handle: "brennan"}
		run.Agent.Instructions = "You are Elliot, a coder. Be brief."
		run.Room.ProjectPath = proj
		ids := []string{taskA, taskB}
		titles := []string{"#0001 Add alpha.txt", "#0002 Add beta.txt"}
		msgs := []string{"m-task-1", "m-task-2"}
		run.TaskID = ids[k]
		run.Task = &runner.TaskInfo{ID: ids[k], Title: titles[k], Status: status, Team: "core", Room: "studio", MessageID: msgs[k], Assignee: &me, Reviewers: reviewers}
		thread := msgs[k]
		run.ThreadID = &thread
		run.Context = nil
		run.Trigger = client.Message{Seq: 1, Author: client.Author{ID: "u-owner", Handle: "brennan", Name: "Brennan"}, Body: body, Via: &client.Via{Label: "task status"}}
		return run
	}

	start := time.Now()
	run1 := mk("smoke-live-1", "assignment", 0, "open", "**Task:** #0001 Add alpha.txt")
	out, err := r.Execute(context.Background(), run1)
	if err != nil {
		t.Fatalf("run 1: %v", err)
	}
	t.Logf("run 1 (%s) answered:\n%s", time.Since(start).Round(time.Second), out.Text)
	events := a.TaskEvents()
	t.Logf("task events in run 1: %q", events)
	if !slices.Contains(events, "needs_review #0001 Add alpha.txt") {
		t.Errorf("run 1 did not send task 1 to review: %q", events)
	}
	t.Logf("git log:\n%s", git("log", "--oneline", "--all"))
	if runner.LiveStarts(r) != 1 || runner.LiveWarm(r) != 1 {
		t.Fatalf("after run 1: %d started, %d warm", runner.LiveStarts(r), runner.LiveWarm(r))
	}
	sess1, ok := runner.SavedSession(r, "ag1", "queue:r1", rt)
	if !ok || sess1.SessionID == "" {
		t.Fatalf("queue session after run 1: %+v", sess1)
	}
	u1 := runner.RunUsage(run1)
	if u1 == nil {
		t.Fatal("run 1 has no usage")
	}
	t.Logf("run 1 usage: %d tokens (input %d, cache read %d, cache write %d, output %d), cost %v, %d turns, %d tool calls, context %d",
		u1.Tokens(), u1.InputTokens, u1.CacheReadTokens, u1.CacheWriteTokens, u1.OutputTokens, costOf(u1), u1.Turns, u1.ToolCalls, u1.Context)

	// The review asks for changes on task 1: delivered into the live
	// session as its next turn.
	a.SetTask(taskA, "status", "changes_requested")
	run2 := mk("smoke-live-2", "status", 0, "changes_requested", "**Status → changes_requested** (was in_review). Status note: @dennis: alpha.txt needs a second line, checked\n\n"+
		"Make the change and set needs_review again (the same reviewer is kept). Don't start other work.")
	start = time.Now()
	out, err = r.Execute(context.Background(), run2)
	if err != nil {
		t.Fatalf("run 2: %v", err)
	}
	t.Logf("run 2 (%s) answered:\n%s", time.Since(start).Round(time.Second), out.Text)
	events2 := a.TaskEvents()[len(events):]
	t.Logf("task events in run 2: %q", events2)
	if !slices.Contains(events2, "needs_review #0001 Add alpha.txt") {
		t.Errorf("run 2 did not send task 1 back to review: %q", events2)
	}
	if b, _ := os.ReadFile(filepath.Join(proj, "alpha.txt")); !strings.Contains(string(b), "checked") {
		t.Errorf("alpha.txt after the fix: %q", b)
	}
	if n := runner.LiveStarts(r); n != 1 {
		t.Errorf("run 2 started a new process (%d starts)", n)
	}
	sess2, _ := runner.SavedSession(r, "ag1", "queue:r1", rt)
	u2 := runner.RunUsage(run2)
	if u2 == nil || u2.Fresh || sess2.SessionID != sess1.SessionID || sess2.Turns != 2 {
		t.Errorf("run 2 was not the live session's second turn: session %+v, usage %+v", sess2, u2)
	}
	if u2 != nil {
		t.Logf("run 2 usage: %d tokens (input %d, cache read %d, cache write %d, output %d), cost %v, %d turns, %d tool calls, context %d",
			u2.Tokens(), u2.InputTokens, u2.CacheReadTokens, u2.CacheWriteTokens, u2.OutputTokens, costOf(u2), u2.Turns, u2.ToolCalls, u2.Context)
		// A running total would hold all of run 1's output and cache
		// writes too; one small fix writes far less than two tasks.
		if u2.OutputTokens >= u1.OutputTokens || u2.InputTokens+u2.CacheWriteTokens >= u1.InputTokens+u1.CacheWriteTokens {
			t.Errorf("run 2's usage looks like the session's running total, not its own turn's")
		}
	}
	mu.Lock()
	all := strings.Join(logs, "\n")
	mu.Unlock()
	if c := strings.Count(all, "started a live "+rt+" process"); c != 1 || strings.Contains(all, "resuming the session") {
		t.Errorf("want one live start and no resume (%d starts)", c)
	}
	runner.StopLive(r)
}

func costOf(u *usage.Usage) any {
	if u.CostUSD == nil {
		return "none"
	}
	return *u.CostUSD
}
