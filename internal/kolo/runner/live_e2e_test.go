package runner_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Agora/internal/kolo/runner/runtime"
	"github.com/Kolonnade/Agora/internal/kolo/runtimehost"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/detect"
)

// The live runtime tests (0173, 0181) run the whole path: kolo runner
// claims runs from the fake Agora, starts `kolo runtime-host` (this test
// binary) with the fake runtime (this test binary again), binds the
// process's MCP endpoint to each turn's run, and finishes each run with
// its turn's result and usage.

// liveHostEnv, set to 1, makes the test binary run `kolo runtime-host`.
const liveHostEnv = "AGORA_TEST_RUNTIME_HOST"

func init() {
	// Run as tart, tart-lease or tart-golden (the VM gateway's client
	// commands link to this binary): a gateway client, as kolo is. First:
	// the fake CLI that runs it passes its own environment on.
	if tool := filepath.Base(os.Args[0]); slices.Contains(runner.VMGateTools, tool) {
		os.Exit(runner.VMGateClient(tool, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	runtime.RegisterFakes()
	if os.Getenv(runtime.FakeCLIEnv) == "1" {
		os.Exit(runtime.FakeCLI(os.Args[1:], os.Stdin, os.Stdout))
	}
	if os.Getenv(liveHostEnv) == "1" {
		os.Exit(runtimehost.Main(os.Args[1:], os.Stdout, os.Stderr))
	}
}

const (
	taskA = "a1b2c3d4-0000-4000-8000-000000000001"
	taskB = "b2c3d4e5-0000-4000-8000-000000000002"
)

func liveTasks() []map[string]any {
	return []map[string]any{
		{"id": taskA, "title": "#0001 Add alpha.txt", "status": "claimed", "assignee": "elliot", "reviewers": []string{"dennis"},
			"room": "studio", "team": "core", "message_id": "m-task-1", "waits_on": []string{}, "body": "Create alpha.txt"},
		{"id": taskB, "title": "#0002 Add beta.txt", "status": "claimed", "assignee": "elliot", "reviewers": []string{"dennis"},
			"room": "studio", "team": "core", "message_id": "m-task-2", "waits_on": []string{}, "body": "Create beta.txt"},
	}
}

type liveSetup struct {
	a    *runner.TestAgora
	r    *runner.Runner
	m    *runtimehost.Manager
	stop func()
	logs *strings.Builder
	mu   *sync.Mutex
}

// newLiveSetup starts a runner with --live-runtimes whose claude runs go
// to adapter (the fakes), with hosts as their own processes.
func newLiveSetup(t *testing.T, adapter string, tune func(r *runner.Runner)) *liveSetup {
	t.Helper()
	a := runner.NewTestAgora(t, liveTasks())
	bin, home := t.TempDir(), t.TempDir()
	exe := filepath.Join(bin, "claude")
	os.WriteFile(exe, []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then echo 1.0.0; exit 0; fi\necho one-shot\n"), 0o755)
	hosts, err := os.MkdirTemp("/tmp", "kh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(hosts) })
	m := &runtimehost.Manager{Dir: filepath.Join(hosts, "h"), Exe: os.Args[0], Args: []string{}, Env: []string{liveHostEnv + "=1"},
		Adapters: map[string]string{cli.Claude: adapter}, Bins: map[string]string{cli.Claude: os.Args[0]}}
	s := &liveSetup{a: a, m: m, logs: &strings.Builder{}, mu: &sync.Mutex{}}
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	fakeState := filepath.Join(dir, "fake-state")
	logf := func(format string, args ...any) {
		s.mu.Lock()
		fmt.Fprintf(s.logs, format+"\n", args...)
		s.mu.Unlock()
	}
	m.Logf = logf
	s.r = &runner.Runner{
		Client: client.New(a.URL(), runner.RunnerKeyForTest), Name: "test", Hostname: "host", Dir: filepath.Join(dir, "runner"), Version: "test",
		Detector:     &detect.Detector{Bins: map[string]string{cli.Claude: exe}, Only: []string{cli.Claude}, Home: home},
		Environ:      []string{"HOME=" + home, "PATH=/usr/bin:/bin", runtime.FakeStateEnv + "=" + fakeState},
		ExtraEnv:     []string{runtime.FakeStateEnv},
		Timeout:      30 * time.Second,
		Concurrency:  3,
		ClaimWait:    1,
		LiveRuntimes: true, Live: m,
		HeartbeatEvery: 100 * time.Millisecond,
		Logf:           logf,
	}
	if tune != nil {
		tune(s.r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.r.Run(ctx) }()
	s.stop = func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	}
	t.Cleanup(func() {
		s.stop()
		t.Logf("runner log:\n%s", s.log())
		if v, err := os.ReadFile(m.ViewPath("ag1/queue:r1")); err == nil {
			t.Logf("host view (ag1/queue:r1):\n%s", v)
		}
	})
	return s
}

func (s *liveSetup) log() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.logs.String()
}

// coderRun is elliot's run as the coder of task, asked by its owner.
func coderRun(id, reason, task, body string) *runner.Run {
	run := runner.SampleRunForTest()
	run.ID, run.Reason = id, reason
	run.Agent.Owner = runner.Person{ID: "u-owner", Handle: "brennan", Name: "Brennan"}
	me := "elliot"
	msg := "m-task-1"
	if task == taskB {
		msg = "m-task-2"
	}
	run.TaskID = task
	run.Task = &runner.TaskInfo{ID: task, Title: "Task " + task[:4], Status: "claimed", Team: "core", Room: "studio", MessageID: msg, Assignee: &me}
	run.ThreadID = &msg
	run.Context = nil
	run.Trigger = client.Message{ID: "m-" + id, Seq: 20, Author: client.Author{ID: "u-owner", Handle: "brennan", Name: "Brennan"}, Body: body}
	return run
}

func (s *liveSetup) finish(t *testing.T) map[string]any {
	t.Helper()
	select {
	case fin := <-s.a.Finished():
		return fin
	case <-time.After(30 * time.Second):
		t.Fatalf("no run finished\n%s", s.log())
	}
	return nil
}

func (s *liveSetup) runOne(t *testing.T, run *runner.Run) map[string]any {
	t.Helper()
	s.a.Queue(run)
	return s.finish(t)
}

var pidRE = regexp.MustCompile(`pid=(\d+) turn=(\d+)`)

// lastReply is the body of the latest posted message and its fake pid and
// turn ("" when it has none).
func (s *liveSetup) lastReply(t *testing.T) (body, pid, turn string) {
	t.Helper()
	ps := s.a.Posts()
	if len(ps) == 0 {
		t.Fatal("nothing posted")
	}
	body, _ = ps[len(ps)-1]["body"].(string)
	if m := pidRE.FindStringSubmatch(body); m != nil {
		return body, m[1], m[2]
	}
	return body, "", ""
}

func usageOf(t *testing.T, fin map[string]any) map[string]any {
	t.Helper()
	u, _ := fin["usage"].(map[string]any)
	if u == nil {
		t.Fatalf("finish without usage: %v", fin)
	}
	return u
}

func needsReview(task string) string {
	return `kolo-fake: call update_task {"task_id":"` + task + `","status":"needs_review","reviewer":"dennis","status_note":"done"}`
}

// TestLiveReviewLandsInSameProcess (0181): a coder sets its task
// needs_review and its turn ends with nothing ready; its process stays up.
// The review asks for changes, and that status wake is the next turn of
// the same process and session: no new start, no fresh session, and the
// second turn's usage is its own.
func TestLiveReviewLandsInSameProcess(t *testing.T) {
	s := newLiveSetup(t, runtime.Fake, nil)

	fin1 := s.runOne(t, coderRun("run-a1", "assignment", taskA, "**Task:** #0001 Add alpha.txt\n"+needsReview(taskA)+"\nkolo-fake: pid"))
	if fin1["status"] != "done" {
		t.Fatalf("run 1: %v", fin1)
	}
	body1, pid1, turn1 := s.lastReply(t)
	if !strings.Contains(body1, "update_task ok") || pid1 == "" || turn1 != "1" {
		t.Fatalf("run 1's reply: %q", body1)
	}
	if ev := s.a.TaskEvents(); len(ev) != 1 || ev[0] != "needs_review #0001 Add alpha.txt" {
		t.Errorf("task events after run 1: %q", ev)
	}
	if runner.LiveStarts(s.r) != 1 || runner.LiveWarm(s.r) != 1 {
		t.Fatalf("after run 1: %d started, %d warm", runner.LiveStarts(s.r), runner.LiveWarm(s.r))
	}
	u1 := usageOf(t, fin1)
	if u1["fresh"] != true {
		t.Errorf("run 1's usage should be a fresh session: %v", u1)
	}

	// The reviewer asks for changes: the coder's status wake.
	s.a.SetTask(taskA, "status", "changes_requested")
	fin2 := s.runOne(t, coderRun("run-a2", "status", taskA, "**Status → changes_requested** (was in_review). Status note: @dennis: add a second line\n"+needsReview(taskA)+"\nkolo-fake: pid"))
	if fin2["status"] != "done" {
		t.Fatalf("run 2: %v", fin2)
	}
	body2, pid2, turn2 := s.lastReply(t)
	if pid2 != pid1 || turn2 != "2" {
		t.Errorf("run 2 ran in pid %s turn %s, want pid %s turn 2 (the same live process): %q", pid2, turn2, pid1, body2)
	}
	if n := runner.LiveStarts(s.r); n != 1 {
		t.Errorf("run 2 started a new process (%d starts)", n)
	}
	u2 := usageOf(t, fin2)
	if u2["fresh"] != false || u2["session_turns"] != float64(1) {
		t.Errorf("run 2 should continue the session after 1 turn: %v", u2)
	}
	// The fake reports per turn: input 100 + its text/4, cache reads 50
	// per earlier turn. A running total would hold run 1's tokens too.
	if u2["turns"] != float64(1) || u2["cache_read_tokens"] != float64(50) || u2["input_tokens"].(float64) >= u1["input_tokens"].(float64)+100 {
		t.Errorf("run 2's usage is not its own turn's: %v (run 1: %v)", u2, u1)
	}
	sess, ok := runner.SavedSession(s.r, "ag1", "queue:r1", cli.Claude)
	if !ok || sess.Turns != 2 || sess.Task != taskA {
		t.Errorf("saved session %+v", sess)
	}
	if ev := s.a.TaskEvents(); len(ev) != 2 {
		t.Errorf("task events: %q", ev)
	}
	// The process's bearer is its own: the fake Agora only ever saw run
	// tokens, from kolo's side of the endpoint.
	for _, auth := range s.a.Requests("PATCH", "/api/v1/tasks/"+taskA) {
		if auth != "Bearer agora_RunToken0123456789" {
			t.Errorf("a task update reached Agora with %q", auth)
		}
	}
}

// TestLiveDeliveryDuringTurn (0181): a run for the coder arrives while its
// turn is running. Claude Code's fallback (the fake holds it) runs it as
// the next turn of the same process at the boundary; Codex's (the fake
// steers) joins the running turn, which answers it.
func TestLiveDeliveryDuringTurn(t *testing.T) {
	for _, adapter := range []string{runtime.Fake, runtime.FakeSteer} {
		t.Run(adapter, func(t *testing.T) {
			s := newLiveSetup(t, adapter, nil)
			s.a.Queue(coderRun("run-long", "assignment", taskA, "**Task:** count 1 to 60"))
			deadline := time.Now().Add(15 * time.Second)
			for !runner.LiveBusy(s.r, "ag1", "queue:r1") {
				if time.Now().After(deadline) {
					t.Fatalf("the long turn never started\n%s", s.log())
				}
				time.Sleep(10 * time.Millisecond)
			}
			s.a.Queue(coderRun("run-msg", "thread", taskA, "A message in the task's thread. kolo-fake: pid"))
			fins := map[string]map[string]any{}
			for range 2 {
				fin := s.finish(t)
				fins[fmt.Sprint(len(fins))] = fin
				if fin["status"] != "done" {
					t.Errorf("a run failed: %v", fin)
				}
			}
			if n := runner.LiveStarts(s.r); n != 1 {
				t.Errorf("%d processes started, want 1", n)
			}
			posts := s.a.Posts()
			var bodies []string
			for _, p := range posts {
				b, _ := p["body"].(string)
				bodies = append(bodies, b)
			}
			switch adapter {
			case runtime.Fake:
				// Two turns: the count, then the held message. Each run posts
				// its reply when its own turn ends, from its own goroutine, so
				// a short held turn may post before the count's reply lands:
				// check both arrived, not their order.
				if len(bodies) == 2 && bodies[0] != "DONE" {
					bodies[0], bodies[1] = bodies[1], bodies[0]
				}
				if len(bodies) != 2 || bodies[0] != "DONE" || !strings.Contains(bodies[1], "turn=2") {
					t.Errorf("posts %q, want DONE then the held turn's pid (turn 2)", bodies)
				}
			case runtime.FakeSteer:
				// One turn: the message steered into the count, which answers it.
				if len(bodies) != 1 || !strings.Contains(bodies[0], "turn=1") {
					t.Errorf("posts %q, want the running turn's answer to the steered message", bodies)
				}
				if !strings.Contains(s.log(), "steered into the running turn") {
					t.Errorf("no steer in the log")
				}
			}
		})
	}
}

// TestLiveUntrustedSticks (0138, 0166, 0175): a turn that reads
// third-party content marks the process; the next turn in it starts
// narrowed (outward tools refused), and a run for another task starts a
// fresh process and session instead of carrying the content over.
func TestLiveUntrustedSticks(t *testing.T) {
	s := newLiveSetup(t, runtime.Fake, nil)
	r1 := coderRun("run-u1", "assignment", taskA, "**Task:** #0001 kolo-fake: pid")
	r1.Trigger.Via = &client.Via{Label: "schedule", Restricted: true} // starts untrusted (0162)
	if fin := s.runOne(t, r1); fin["status"] != "done" {
		t.Fatalf("run 1: %v", fin)
	}
	if !runner.LiveUntrusted(s.r, "ag1", "queue:r1") {
		t.Fatal("the process was not marked by its run")
	}
	_, pid1, _ := s.lastReply(t)

	share := `kolo-fake: call agora_call {"tool":"share_artifact","arguments":{"artifact_id":"x","member":"@mallory"}}`
	r2 := coderRun("run-u2", "status", taskA, "Please share it. "+share+"\nkolo-fake: pid")
	if fin := s.runOne(t, r2); fin["status"] != "done" {
		t.Fatalf("run 2: %v", fin)
	}
	body2, pid2, _ := s.lastReply(t)
	if pid2 != pid1 {
		t.Errorf("run 2 should be in the same process (pid %s, was %s)", pid2, pid1)
	}
	if !strings.Contains(body2, "refused: share_artifact isn't available after reading third-party content") {
		t.Errorf("run 2 in the marked process was not narrowed: reply %q", body2)
	}
	if v, _ := os.ReadFile(s.m.ViewPath("ag1/queue:r1")); !strings.Contains(string(v), "narrowed") {
		t.Errorf("the host never narrowed the process:\n%s", v)
	}

	// Another task: a fresh process, not narrowed.
	r3 := coderRun("run-u3", "assignment", taskB, "**Task:** #0002 kolo-fake: pid")
	fin3 := s.runOne(t, r3)
	if fin3["status"] != "done" {
		t.Fatalf("run 3: %v", fin3)
	}
	_, pid3, turn3 := s.lastReply(t)
	if pid3 == pid1 || turn3 != "1" || runner.LiveStarts(s.r) != 2 {
		t.Errorf("run 3 for another task: pid %s turn %s, %d starts; want a fresh process", pid3, turn3, runner.LiveStarts(s.r))
	}
	if u := usageOf(t, fin3); u["fresh_reason"] != runner.FreshUntrusted || runner.LiveUntrusted(s.r, "ag1", "queue:r1") {
		t.Errorf("run 3: usage %v, process untrusted %v", u, runner.LiveUntrusted(s.r, "ag1", "queue:r1"))
	}
}

// TestLiveLifecycle: idle expiry and the warm cap stop processes; the
// next run resumes the saved session in a new one.
func TestLiveLifecycle(t *testing.T) {
	s := newLiveSetup(t, runtime.Fake, func(r *runner.Runner) { r.LiveIdle = 300 * time.Millisecond })
	if fin := s.runOne(t, coderRun("run-l1", "assignment", taskA, "Remember the word tangerine. kolo-fake: pid")); fin["status"] != "done" {
		t.Fatal(fin)
	}
	_, pid1, _ := s.lastReply(t)
	deadline := time.Now().Add(10 * time.Second)
	for runner.LiveWarm(s.r) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the idle process was not stopped")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(s.log(), "stopping (idle for") {
		t.Errorf("no idle stop in the log")
	}
	fin := s.runOne(t, coderRun("run-l2", "status", taskA, "What word did I ask you to remember? kolo-fake: pid"))
	body, pid2, turn := s.lastReply(t)
	if pid2 == pid1 || turn != "2" || !strings.Contains(body, "tangerine") || usageOf(t, fin)["fresh"] != false {
		t.Errorf("after idle expiry the session should resume in a new process: %q (pid %s, was %s)", body, pid2, pid1)
	}
	if !strings.Contains(s.log(), "resuming session") {
		t.Errorf("no resume in the log")
	}
}

func TestLiveWarmCap(t *testing.T) {
	s := newLiveSetup(t, runtime.Fake, func(r *runner.Runner) { r.WarmCap = 1 })
	a := coderRun("run-c1", "assignment", taskA, "kolo-fake: pid")
	if fin := s.runOne(t, a); fin["status"] != "done" {
		t.Fatal(fin)
	}
	// The same agent's review session in the room is another process.
	b := coderRun("run-c2", "assignment", taskB, "kolo-fake: pid")
	rv := "elliot"
	other := "james"
	b.Task.Assignee, b.Task.Reviewer, b.Task.Status = &other, &rv, "needs_review"
	if fin := s.runOne(t, b); fin["status"] != "done" {
		t.Fatal(fin)
	}
	if runner.LiveStarts(s.r) != 2 || runner.LiveWarm(s.r) != 1 || !strings.Contains(s.log(), "the warm cap of 1 is reached") {
		t.Errorf("warm cap 1: %d started, %d warm", runner.LiveStarts(s.r), runner.LiveWarm(s.r))
	}
}

// With --live-runtimes off nothing goes live: the one-shot CLI runs.
func TestLiveOffIsOneShot(t *testing.T) {
	s := newLiveSetup(t, runtime.Fake, func(r *runner.Runner) { r.LiveRuntimes = false })
	fin := s.runOne(t, coderRun("run-o1", "assignment", taskA, "kolo-fake: pid"))
	if runner.LiveStarts(s.r) != 0 {
		t.Errorf("a live process started with the flag off")
	}
	if fin["status"] == "done" {
		// The one-shot fake prints "one-shot", not stream-json: whatever
		// it made of it, it wasn't a live turn.
		if body, pid, _ := s.lastReply(t); pid != "" {
			t.Errorf("a live reply with the flag off: %q", body)
		}
	}
}

// TestLiveStoppedCLILogged (0189): a live CLI found stopped (state T) is
// resumed by its host, the runner log says so, and the next turn runs in
// the same process.
func TestLiveStoppedCLILogged(t *testing.T) {
	s := newLiveSetup(t, runtime.Fake, nil)
	if fin := s.runOne(t, coderRun("run-s1", "assignment", taskA, "kolo-fake: pid")); fin["status"] != "done" {
		t.Fatal(fin)
	}
	_, pid1, _ := s.lastReply(t)
	pid, _ := strconv.Atoi(pid1)
	if pid == 0 {
		t.Fatal("no pid")
	}
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("live ag1/queue:r1: the CLI (pid %d) was stopped (state T", pid)
	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(s.log(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("the runner log lacks %q", want)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if fin := s.runOne(t, coderRun("run-s2", "status", taskA, "kolo-fake: pid")); fin["status"] != "done" {
		t.Fatal(fin)
	}
	if _, pid2, turn := s.lastReply(t); pid2 != pid1 || turn != "2" {
		t.Errorf("after the resume: pid %s turn %s, want pid %s turn 2", pid2, turn, pid1)
	}
	v, _ := os.ReadFile(s.m.ViewPath("ag1/queue:r1"))
	if !strings.Contains(string(v), "⚠ the CLI (pid "+pid1+") was stopped") {
		t.Errorf("the host's view lacks the stop")
	}
}
