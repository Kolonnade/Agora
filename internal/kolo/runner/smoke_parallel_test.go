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
)

// TestSmokeQueueParallel (0192) runs a real Claude Code (haiku) as a live
// coder with three independent tasks in its queue, against the fake
// Agora, under the outer sandbox with the env scrubbed. In one run it must
// plan its queue first (list its tasks before it claims one), then finish
// all three, merged into main and sent to review. How many it claimed up
// front and whether subagents worked them are logged: that is the model's
// call. It costs a few cents: AGORA_RUNNER_SMOKE=1 only.
func TestSmokeQueueParallel(t *testing.T) {
	if os.Getenv("AGORA_RUNNER_SMOKE") != "1" {
		t.Skip("set AGORA_RUNNER_SMOKE=1 to run the real CLI")
	}
	if goruntime.GOOS != "darwin" {
		t.Skip("Seatbelt smoke test")
	}
	d := &detect.Detector{}
	if d.Bin(cli.Claude) == "" {
		t.Skip("claude not installed")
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
	os.WriteFile(filepath.Join(proj, "AGENTS.md"), []byte("# Test project\n\n"+
		"Each task names a file to create. Work each task in its own git worktree under ../wt-<number> (git worktree add ../wt-0001 -b task/0001), "+
		"create the file there, run ./verify.sh <file> in the worktree (it takes about 20 seconds) and commit the file with the task's title as the message. The integration branch is main: merge each task's branch into main "+
		"(git merge --no-ff from proj), then remove its worktree. No tests, no review steps of your own: the task's reviewer is @dennis.\n"), 0o600)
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
	os.WriteFile(filepath.Join(proj, "verify.sh"), []byte("#!/bin/sh\n# Checks a task's file: it exists and has one line.\nsleep 20\ntest \"$(wc -l < \"$1\")\" -eq 1 && echo \"verify: $1 ok\"\n"), 0o700)
	git("add", ".")
	git("commit", "-q", "-m", "Start")

	me, reviewers := "elliot", []string{"dennis"}
	ids := []string{"11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"}
	names := []string{"alpha", "beta", "gamma"}
	var tasks []map[string]any
	for i, n := range names {
		tasks = append(tasks, map[string]any{"id": ids[i], "title": fmt.Sprintf("#%04d Add %s.txt", i+1, n), "status": "open", "assignee": me, "reviewers": reviewers,
			"room": "studio", "team": "core", "message_id": fmt.Sprintf("m-task-%d", i+1), "waits_on": []string{},
			"body": fmt.Sprintf("Issues, in order:\n1. #%04d — Add %s.txt\n\nCreate %s.txt containing the single line: %s", i+1, n, n, n)})
	}
	a := runner.NewTestAgora(t, tasks)
	var mu sync.Mutex
	logf := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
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
	defer runner.StopLive(r)

	run := runner.SampleRunForTest()
	run.ID, run.Reason = "smoke-par-1", "assignment"
	run.Agent.Runtime, run.Agent.Model, run.Agent.Access = cli.Claude, "haiku", runner.AccessWorkspace
	run.Agent.Owner = runner.Person{ID: "u-owner", Handle: "brennan"}
	run.Agent.Instructions = "You are Elliot, a coder. Be brief."
	run.Room.ProjectPath = proj
	run.TaskID = ids[0]
	run.Task = &runner.TaskInfo{ID: ids[0], Title: tasks[0]["title"].(string), Status: "open", Team: "core", Room: "studio", MessageID: "m-task-1", Assignee: &me, Reviewers: reviewers}
	thread := "m-task-1"
	run.ThreadID = &thread
	run.Context = nil
	run.Trigger = client.Message{Seq: 1, Author: client.Author{ID: "u-owner", Handle: "brennan", Name: "Brennan"}, Body: "**Task:** " + tasks[0]["title"].(string), Via: &client.Via{Label: "task status"}}

	steps := runner.CollectSteps(r, run)
	start := time.Now()
	out, err := r.Execute(context.Background(), run)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	t.Logf("run (%s) answered:\n%s", time.Since(start).Round(time.Second), out.Text)
	events := a.TaskEvents()
	t.Logf("task events: %q", events)
	var subs []string
	all := steps()
	for _, s := range all {
		if strings.Contains(s, "subagent") || strings.HasPrefix(s, "Subagent") {
			subs = append(subs, s)
		}
	}
	t.Logf("subagent steps (%d): %q", len(subs), subs)
	t.Logf("all steps: %q", all)
	t.Logf("git log main:\n%s", git("log", "--oneline", "main"))
	if u := runner.RunUsage(run); u != nil {
		t.Logf("usage: %d tokens (input %d, cache read %d, cache write %d, output %d), %d turns, %d tool calls",
			u.Tokens(), u.InputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.OutputTokens, u.Turns, u.ToolCalls)
	}

	firstDone := slices.IndexFunc(events, func(e string) bool { return strings.HasPrefix(e, "needs_review ") || strings.HasPrefix(e, "done ") })
	claimed := 0
	for i, e := range events {
		if strings.HasPrefix(e, "claim ") && (firstDone < 0 || i < firstDone) {
			claimed++
		}
	}
	// It plans first: lists its tasks before it claims anything.
	if l, c := slices.Index(all, "Checking tasks"), slices.Index(all, "Claiming task"); l < 0 || (c >= 0 && c < l) {
		t.Errorf("the coder claimed before it listed its tasks (steps %q)", all)
	}
	t.Logf("%d of 3 tasks claimed before the first was finished", claimed)
	// Whether it runs them as subagents is the model's call: haiku, given
	// one-line tasks, has so far done them itself ("each was a one-line
	// file"), so this is logged, not required.
	if !slices.ContainsFunc(subs, func(s string) bool { return strings.HasPrefix(s, "Starting subagent") }) {
		t.Logf("no subagent was started: the coder worked the tasks itself")
	}
	for i, n := range names {
		if !slices.Contains(events, "needs_review "+tasks[i]["title"].(string)) {
			t.Errorf("task %s was not sent to review", tasks[i]["title"])
		}
		if b, err := os.ReadFile(filepath.Join(proj, n+".txt")); err != nil || strings.TrimSpace(string(b)) != n {
			t.Errorf("%s.txt on main: %q %v", n, b, err)
		}
	}
}
