package runner_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/belfry"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Agora/internal/kolo/runtimehost"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/detect"
)

// TestSmokeLiveBelfry (0179, E5) runs a real Claude Code (haiku) coder
// with --live-runtimes whose host runs in a terminal of this Mac's real
// Belfry: the terminal carries kolo's client, tags, labels and
// description; its output is the session's view; the description follows
// the claim of the next task; closing the terminal during a turn stops
// the host with the session saved, and the next run resumes it in a new
// terminal. It costs a few cents and needs Belfry, so it runs only with
// AGORA_RUNNER_SMOKE=1 and AGORA_BELFRY_SMOKE=1 (AGORA_BELFRY_CLI, a
// belfry CLI, adds its list and output to the log).
func TestSmokeLiveBelfry(t *testing.T) {
	if os.Getenv("AGORA_RUNNER_SMOKE") != "1" || os.Getenv("AGORA_BELFRY_SMOKE") != "1" {
		t.Skip("set AGORA_RUNNER_SMOKE=1 and AGORA_BELFRY_SMOKE=1 to run the real CLI in a real Belfry")
	}
	if goruntime.GOOS != "darwin" {
		t.Skip("Belfry on macOS")
	}
	ctx := context.Background()
	bc, info, err := belfry.Find(ctx, belfry.Candidates())
	if err != nil {
		t.Skip(err.Error())
	}
	st, _ := bc.Status(ctx)
	t.Logf("Belfry %s instance at %s (web origin %q)", info.Instance, bc.Socket, st.Origin)
	d := &detect.Detector{}
	if d.Bin(cli.Claude) == "" {
		t.Skip("claude not installed")
	}
	mech, err := confine.OuterSandbox(ctx)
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
	os.WriteFile(filepath.Join(proj, "AGENTS.md"), []byte("# Test project\n\nEach task names a file to create. Create it, then commit it on the current branch with the task's title as the message. No tests, no review steps of your own: the task's reviewer is @dennis.\n"), 0o600)
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = proj
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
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
			"body": "Create alpha.txt containing the line: alpha."},
		{"id": taskB, "title": "#0002 Add beta.txt", "status": "open", "assignee": me, "reviewers": reviewers,
			"room": "studio", "team": "core", "message_id": "m-task-2", "waits_on": []string{taskA},
			"body": "Create beta.txt containing the single line: beta"},
	})
	var mu sync.Mutex
	var logs []string
	logf := func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
		t.Logf(format, args...)
	}
	m := &runtimehost.Manager{Dir: filepath.Join(root, "h"), Exe: os.Args[0], Args: []string{}, Env: []string{liveHostEnv + "=1"}, Logf: logf,
		Belfry: bc, WatchOrigin: st.Origin}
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
	var ids []string
	t.Cleanup(func() {
		runner.StopLive(r)
		for _, id := range ids {
			_ = bc.Close(ctx, id)
		}
		time.Sleep(time.Second)
		for _, id := range ids {
			if err := bc.Forget(ctx, id); err != nil {
				t.Logf("forget %s: %v", id, err)
			}
		}
	})
	belfryCLI := os.Getenv("AGORA_BELFRY_CLI")
	show := func(args ...string) {
		if belfryCLI == "" {
			return
		}
		out, err := exec.Command(belfryCLI, args...).CombinedOutput()
		t.Logf("$ belfry %s (%v)\n%s", strings.Join(args, " "), err, out)
	}
	ours := func() []belfry.Terminal {
		ts, err := bc.Terminals(ctx, "kolo", map[string]string{runtimehost.LabelAgent: "elliot", runtimehost.LabelRoom: "studio"}, []string{"agora"})
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range ts {
			if !slices.Contains(ids, x.ID) {
				ids = append(ids, x.ID)
			}
		}
		return ts
	}
	running := func() *belfry.Terminal {
		for _, x := range ours() {
			if x.State.Running {
				return &x
			}
		}
		return nil
	}

	mk := func(id, reason string, k int, status, body string) *runner.Run {
		run := runner.SampleRunForTest()
		run.ID, run.Reason = id, reason
		run.Agent.Runtime, run.Agent.Model, run.Agent.Access = cli.Claude, "haiku", runner.AccessWorkspace
		run.Agent.Owner = runner.Person{ID: "u-owner", Handle: "brennan"}
		run.Agent.Instructions = "You are Elliot, a coder. Be brief."
		run.Room.ProjectPath = proj
		tids := []string{taskA, taskB}
		titles := []string{"#0001 Add alpha.txt", "#0002 Add beta.txt"}
		msgs := []string{"m-task-1", "m-task-2"}
		run.TaskID = tids[k]
		run.Task = &runner.TaskInfo{ID: tids[k], Title: titles[k], Status: status, Team: "core", Room: "studio", MessageID: msgs[k], Assignee: &me, Reviewers: reviewers}
		thread := msgs[k]
		run.ThreadID = &thread
		run.Context = nil
		run.Trigger = client.Message{Seq: 1, Author: client.Author{ID: "u-owner", Handle: "brennan", Name: "Brennan"}, Body: body, Via: &client.Via{Label: "task status"}}
		return run
	}

	// Run 1: works task 1, claims task 2 (the description follows).
	start := time.Now()
	run1 := mk("smoke-belfry-1", "assignment", 0, "open", "**Task:** #0001 Add alpha.txt")
	out, err := r.Execute(ctx, run1)
	if err != nil {
		t.Fatalf("run 1: %v", err)
	}
	t.Logf("run 1 (%s) answered:\n%s\ntask events: %q", time.Since(start).Round(time.Second), out.Text, a.TaskEvents())
	term := running()
	if term == nil {
		t.Fatal("no running kolo terminal after run 1")
	}
	t.Logf("terminal %s: client %q, tags %v, labels %v, purpose %s, command %q, description %q", term.ID, term.Client, term.Tags, term.Labels, term.Purpose, term.Command, term.Description)
	if term.Client != "kolo" || !slices.Equal(term.Tags, []string{"agent.claude", "agora"}) || term.Purpose != "agent" ||
		term.Labels[runtimehost.LabelProc] != "queue" || term.Labels[runtimehost.LabelRuntime] != "claude" || term.Command != "claude @elliot" {
		t.Errorf("terminal fields: %+v", term)
	}
	checkCLIRunning(t, ctx, bc, term.ID)
	if !strings.HasPrefix(term.Description, "Agora · @elliot in #studio · coder") {
		t.Errorf("description %q", term.Description)
	}
	if slices.Contains(a.TaskEvents(), "claim #0002 Add beta.txt") {
		waitDesc := time.Now().Add(10 * time.Second)
		for !strings.Contains(running().Description, "#0002 Add beta.txt") && time.Now().Before(waitDesc) {
			time.Sleep(200 * time.Millisecond)
		}
		if d := running().Description; !strings.Contains(d, taskB[:8]+" #0002 Add beta.txt") {
			t.Errorf("after the claim of task 2 the description is %q", d)
		}
	} else {
		t.Logf("run 1 did not claim task 2; the description check after a claim is skipped")
	}
	view, err := bc.Output(ctx, term.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("terminal output:\n%s", view)
	if !strings.Contains(view, "▶ turn smoke-be") || !strings.Contains(view, "  · ") || !strings.Contains(view, "■ turn smoke-be") {
		t.Errorf("the terminal's output lacks turns and steps")
	}
	show("list", "--client", "kolo")
	show("info", term.ID)
	show("output", term.ID, "--lines", "30")
	sess1, ok := runner.SavedSession(r, "ag1", "queue:r1", cli.Claude)
	if !ok || sess1.SessionID == "" {
		t.Fatalf("no saved session after run 1: %+v", sess1)
	}

	// Run 2: closed by a person during its turn.
	a.SetTask(taskA, "status", "changes_requested")
	run2 := mk("smoke-belfry-2", "status", 0, "changes_requested", "**Status → changes_requested**. @dennis: write the numbers 1 to 300 into count.txt, one per line, using a shell loop, then sleep 20 seconds with the shell before you set needs_review again.")
	done := make(chan error, 1)
	go func() {
		_, err := r.Execute(ctx, run2)
		done <- err
	}()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		o, _ := bc.Output(ctx, term.ID, 40)
		if strings.Contains(o, "▶ turn smoke-be") && strings.Count(o, "▶ turn") >= 2 && strings.Contains(o[strings.LastIndex(o, "▶ turn"):], "· ") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run 2's turn never showed a step:\n%s", o)
		}
		time.Sleep(300 * time.Millisecond)
	}
	closedAt := time.Now()
	if err := bc.Close(ctx, term.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
	case <-time.After(time.Minute):
		t.Fatal("run 2 did not end after its terminal was closed")
	}
	t.Logf("run 2 ended %s after the close: %v", time.Since(closedAt).Round(100*time.Millisecond), err)
	if !errors.Is(err, runner.ErrLiveClosed) {
		t.Errorf("run 2: %v, want ErrLiveClosed (a stop, not a failure)", err)
	}
	// The host exits on its own, before Belfry's SIGKILL (4 s): exit 0,
	// not 137.
	var tt *belfry.Terminal
	for {
		x, isRunning, _ := bc.Terminal(ctx, term.ID)
		if !isRunning {
			tt = x
			break
		}
		if time.Since(closedAt) > 6*time.Second {
			t.Fatalf("the terminal still runs %s after the close", time.Since(closedAt))
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("the host exited about %s after the close", time.Since(closedAt).Round(100*time.Millisecond))
	if tt != nil {
		t.Logf("closed terminal: state %+v", tt.State)
		if tt.State.Code != 0 {
			t.Errorf("the host exited %d: killed, not stopped", tt.State.Code)
		}
	}
	view, _ = bc.Output(ctx, term.ID, 20)
	t.Logf("closed terminal's last output:\n%s", view)
	if !strings.Contains(view, "its terminal was closed") {
		t.Errorf("the view lacks the close")
	}
	sess2, ok := runner.SavedSession(r, "ag1", "queue:r1", cli.Claude)
	if !ok || sess2.SessionID != sess1.SessionID {
		t.Errorf("the session after the close: %+v (was %s)", sess2, sess1.SessionID)
	}

	// Run 3: resumes the session in a new terminal.
	run3 := mk("smoke-belfry-3", "status", 0, "changes_requested", "Which file did you create for task #0001? Answer with its name only; change nothing.")
	out, err = r.Execute(ctx, run3)
	if err != nil {
		t.Fatalf("run 3: %v", err)
	}
	t.Logf("run 3 answered: %s", out.Text)
	t3 := running()
	if t3 == nil || t3.ID == term.ID {
		t.Fatalf("run 3 has no new terminal")
	}
	mu.Lock()
	all := strings.Join(logs, "\n")
	mu.Unlock()
	if !strings.Contains(all, "resuming session "+sess1.SessionID) {
		t.Errorf("run 3 did not resume the session %s", sess1.SessionID)
	}
	if !strings.Contains(strings.ToLower(out.Text), "alpha") {
		t.Errorf("run 3's answer doesn't remember alpha.txt: %q", out.Text)
	}
	show("list", "--client", "kolo")
}

var hostPidRE = regexp.MustCompile(`\(host pid (\d+)\)`)

// checkCLIRunning (0189) waits a few seconds after a live process's first
// turn, then checks that its CLI (the host's child) is running, not
// stopped (state T) by the Belfry terminal the host runs in, and has no
// controlling terminal; and that the host never had to resume it.
func checkCLIRunning(t *testing.T, ctx context.Context, bc *belfry.Client, termID string) {
	t.Helper()
	time.Sleep(5 * time.Second)
	view, err := bc.Output(ctx, termID, 400)
	if err != nil {
		t.Fatal(err)
	}
	m := hostPidRE.FindStringSubmatch(view)
	if m == nil {
		t.Fatalf("the view names no host pid:\n%s", view)
	}
	out, err := exec.Command("ps", "-A", "-o", "pid=,ppid=,pgid=,tty=,stat=,comm=").Output()
	if err != nil {
		t.Fatal(err)
	}
	var children []string
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 6 && f[1] == m[1] {
			children = append(children, line)
			if strings.Contains(f[4], "T") {
				t.Errorf("the live CLI is stopped: %s", line)
			}
			if f[3] != "??" {
				t.Errorf("the live CLI has the terminal %s as its controlling terminal: %s", f[3], line)
			}
		}
	}
	host, _ := exec.Command("ps", "-o", "pid=,ppid=,pgid=,tty=,stat=,comm=", "-p", m[1]).Output()
	t.Logf("5 s after the first turn: host %s; its children:\n%s", strings.TrimSpace(string(host)), strings.Join(children, "\n"))
	if len(children) == 0 {
		t.Errorf("the host (pid %s) has no CLI child", m[1])
	}
	if strings.Contains(view, "⚠ the CLI") {
		t.Errorf("the host had to resume a stopped CLI:\n%s", view)
	}
}
