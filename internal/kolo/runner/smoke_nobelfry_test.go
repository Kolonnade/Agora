package runner_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/belfry"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Agora/internal/kolo/runtimehost"
)

// TestSmokeLiveNoBelfry (0196) runs a real Claude Code (haiku) coder with
// --live-runtimes and Belfry chosen, but Belfry's socket gone (Belfry
// quit after the runner started): the run goes through with its host as
// the runner's child, and the runner says so in one line. It costs a few
// cents, so it runs only with AGORA_RUNNER_SMOKE=1.
func TestSmokeLiveNoBelfry(t *testing.T) {
	if os.Getenv("AGORA_RUNNER_SMOKE") != "1" {
		t.Skip("set AGORA_RUNNER_SMOKE=1 to run the real CLI")
	}
	ctx := context.Background()
	d := &runner.Detector{}
	if d.Bin(runner.Claude) == "" {
		t.Skip("claude not installed")
	}
	mech, err := runner.OuterSandbox(ctx)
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
	proj := filepath.Join(root, "ws", "proj")
	os.MkdirAll(proj, 0o700)
	os.WriteFile(filepath.Join(proj, "AGENTS.md"), []byte("# Test project\n\nEach task names a file to create. Create it, then commit it on the current branch with the task's title as the message. No tests, no review steps of your own.\n"), 0o600)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"config", "user.name", "Elliot"}, {"config", "user.email", "elliot@example.com"}, {"add", "."}, {"commit", "-q", "-m", "Start"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = proj
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	me := "elliot"
	a := runner.NewTestAgora(t, []map[string]any{
		{"id": taskA, "title": "#0001 Add alpha.txt", "status": "open", "assignee": me, "reviewers": []string{},
			"room": "studio", "team": "core", "message_id": "m-task-1", "waits_on": []string{},
			"body": "Create alpha.txt containing the line: alpha."},
	})
	var mu sync.Mutex
	var logs []string
	logf := func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
		t.Logf(format, args...)
	}
	gone := filepath.Join(root, "belfry", "run", "belfry.sock") // never created
	m := &runtimehost.Manager{Dir: filepath.Join(root, "h"), Exe: os.Args[0], Args: []string{}, Env: []string{liveHostEnv + "=1"}, Logf: logf,
		Belfry: belfry.New(gone)}
	r := &runner.Runner{
		Client: client.New(a.URL(), runner.RunnerKeyForTest), Name: "smoke", Dir: filepath.Join(root, "runner"), Version: "test",
		Detector: d, Timeout: 10 * time.Minute, HeartbeatEvery: time.Hour, Outer: mech, Home: home, Workspace: filepath.Join(root, "ws"),
		SessionTurns: runner.DefaultSessionTurns, SessionChars: runner.DefaultSessionChars, SessionContext: runner.DefaultSessionContext,
		LiveRuntimes: true, Live: m, Logf: logf,
	}
	r.Environ = os.Environ()
	r.Policy.Outer = true
	os.MkdirAll(r.Dir, 0o700)
	runner.UseState(r, filepath.Join(r.Dir, "state.json"))
	t.Cleanup(func() { runner.StopLive(r) })

	run := runner.SampleRunForTest()
	run.ID, run.Reason = "smoke-nobelfry-1", "assignment"
	run.Agent.Runtime, run.Agent.Model, run.Agent.Access = runner.Claude, "haiku", runner.AccessWorkspace
	run.Agent.Owner = runner.Person{ID: "u-owner", Handle: "brennan"}
	run.Agent.Instructions = "You are Elliot, a coder. Be brief."
	run.Room.ProjectPath = proj
	run.TaskID = taskA
	run.Task = &runner.TaskInfo{ID: taskA, Title: "#0001 Add alpha.txt", Status: "open", Team: "core", Room: "studio", MessageID: "m-task-1", Assignee: &me}
	thread := "m-task-1"
	run.ThreadID = &thread
	run.Context = nil
	run.Trigger = client.Message{Seq: 1, Author: client.Author{ID: "u-owner", Handle: "brennan", Name: "Brennan"}, Body: "**Task:** #0001 Add alpha.txt", Via: &client.Via{Label: "task status"}}
	start := time.Now()
	out, err := r.Execute(ctx, run)
	if err != nil {
		t.Fatalf("run without Belfry: %v", err)
	}
	t.Logf("run (%s) answered:\n%s\ntask events: %q", time.Since(start).Round(time.Second), out.Text, a.TaskEvents())
	mu.Lock()
	defer mu.Unlock()
	n := 0
	for _, l := range logs {
		if strings.Contains(l, "Belfry isn't running") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d \"Belfry isn't running\" lines, want 1", n)
	}
	if _, err := os.Stat(filepath.Join(proj, "alpha.txt")); err != nil {
		t.Logf("alpha.txt not in the project folder (the run may have worked in a worktree): %v", err)
	}
}
