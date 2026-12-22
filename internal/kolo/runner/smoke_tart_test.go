package runner_test

import (
	"bytes"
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

	"github.com/Kolonnade/Agora/internal/kolo/belfry"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Agora/internal/kolo/runtimehost"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/detect"
)

// TestSmokeLiveTart (0187) runs a real Claude Code (haiku) coder granted
// Tart with --live-runtimes, its host in a terminal of this Mac's real
// Belfry, configured as the owner's coders are. Each of two turns of the
// same process runs real Tart commands through the process's gateway: a
// lease from the host's real tart-lease queue, a clone of the golden image,
// tart list, delete, release. Between the turns the gateway refuses. At
// the end no clone and no lease are left. It costs a few cents, takes a
// VM slot for a moment and needs Belfry and Tart, so it runs only with
// AGORA_RUNNER_SMOKE=1, AGORA_BELFRY_SMOKE=1, AGORA_TART_SMOKE=1 and
// KOLO_BIN (a kolo built from this tree: the sandbox can't run the test
// binary). BELFRY_SOCKET picks the Belfry (prod: its tailnet origin);
// AGORA_BELFRY_CLI adds belfry's list and output to the log.
func TestSmokeLiveTart(t *testing.T) {
	s := newTartSmoke(t, nil)
	ctx, bc, a, r, mk, running, show := s.ctx, s.bc, s.a, s.r, s.mk, s.running, s.show
	check := func(n int) string {
		return fmt.Sprintf("Run exactly this, as one Bash command, and reply with its complete output verbatim (nothing else; don't change files or tasks):\n\n"+
			"```sh\ntart list; LEASE=$(tart-lease acquire --label smoke%d) && echo \"lease: $LEASE\" && tart clone \"$(tart-golden require)\" kolo-smoke-%d && tart list | grep -E 'Name|kolo-smoke' && tart delete kolo-smoke-%d && tart-lease release --id \"$LEASE\"; echo \"exit: $?\"\n```", n, n, n)
	}

	// Turn 1.
	start := time.Now()
	out1, err := r.Execute(ctx, mk("smoke-tart-1", "assignment", "claimed", "**Task:** #0001 VM check\n\n"+check(1)))
	if err != nil {
		t.Fatalf("run 1: %v", err)
	}
	t.Logf("run 1 (%s) answered:\n%s", time.Since(start).Round(time.Second), out1.Text)
	term := running()
	if term == nil {
		t.Fatal("no running kolo terminal after run 1")
	}
	t.Logf("terminal %s: client %q, tags %v, labels %v, purpose %s, command %q, description %q", term.ID, term.Client, term.Tags, term.Labels, term.Purpose, term.Command, term.Description)
	checkCLIRunning(t, ctx, bc, term.ID)
	show("list", "--client", "kolo")
	gate, bound, _ := runner.LiveVMGate(r, "ag1", "queue:r1")
	if gate == "" {
		t.Fatal("the live process has no Tart gateway")
	}
	if bound != "" {
		t.Errorf("between turns the gateway is bound to %s", bound)
	}
	// Between turns: refused.
	t.Setenv(runner.VMGateEnv, gate)
	var bo, be bytes.Buffer
	code := runner.VMGateClient("tart", []string{"list"}, nil, &bo, &be)
	t.Logf("between turns, tart list through the gateway: exit %d: %s", code, strings.TrimSpace(be.String()))
	if code == 0 {
		t.Error("the gateway served a call between turns")
	}

	// Turn 2, same process.
	a.SetTask(taskA, "status", "changes_requested")
	out2, err := r.Execute(ctx, mk("smoke-tart-2", "status", "changes_requested", "**Status → changes_requested**. @dennis: run the VM check once more.\n\n"+check(2)))
	if err != nil {
		t.Fatalf("run 2: %v", err)
	}
	t.Logf("run 2 answered:\n%s", out2.Text)
	if n := runner.LiveStarts(r); n != 1 {
		t.Errorf("%d live processes started, want 1 (turn 2 in the same process)", n)
	}
	if t2 := running(); t2 == nil || t2.ID != term.ID {
		t.Errorf("turn 2 is not in turn 1's terminal")
	}
	if view, err := bc.Output(ctx, term.ID, 200); err == nil {
		t.Logf("terminal output:\n%s", view)
	}
	show("list", "--client", "kolo")
	show("output", term.ID, "--lines", "40")
	for i, o := range []string{out1.Text, out2.Text} {
		if !strings.Contains(o, "uitest-golden") || !strings.Contains(o, fmt.Sprintf("kolo-smoke-%d", i+1)) {
			t.Errorf("turn %d's answer lacks tart list's golden image or its clone: %q", i+1, o)
		}
	}
	all := s.log()
	if strings.Contains(all, "one-shot, not live") || !strings.Contains(all, "Tart VM gateway") {
		t.Errorf("the runs were not live with a gateway")
	}
	runner.StopLive(r)
	time.Sleep(2 * time.Second)
	lease, _ := exec.Command("tart-lease", "status").CombinedOutput()
	t.Logf("$ tart-lease status\n%s", lease)
	if strings.Contains(string(lease), "agora-elliot-smoke") {
		t.Errorf("a lease outlived the process")
	}
	list, _ := exec.Command("tart", "list").CombinedOutput()
	t.Logf("$ tart list\n%s", list)
}

// tartSmoke is TestSmokeLiveTart's setup: a runner with live runtimes, a
// real Claude Code (haiku) coder granted Tart in a test config folder, its
// host in the real Belfry.
type tartSmoke struct {
	ctx     context.Context
	bc      *belfry.Client
	a       *runner.TestAgora
	r       *runner.Runner
	root    string
	proj    string
	mk      func(id, reason, status, body string) *runner.Run
	running func() *belfry.Terminal
	show    func(args ...string)
	log     func() string
}

func newTartSmoke(t *testing.T, tune func(r *runner.Runner)) *tartSmoke {
	kolo := os.Getenv("KOLO_BIN")
	if os.Getenv("AGORA_RUNNER_SMOKE") != "1" || os.Getenv("AGORA_BELFRY_SMOKE") != "1" || os.Getenv("AGORA_TART_SMOKE") != "1" || kolo == "" {
		t.Skip("set AGORA_RUNNER_SMOKE=1, AGORA_BELFRY_SMOKE=1, AGORA_TART_SMOKE=1 and KOLO_BIN to run a real CLI with real Tart in a real Belfry")
	}
	if goruntime.GOOS != "darwin" {
		t.Skip("Tart and Belfry on macOS")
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
	// AGORA_SMOKE_WORKSPACE runs in the owner's real workspace (for its
	// sandbox rules), in a folder of the test's own inside it.
	wsDir, sub := filepath.Join(root, "ws"), filepath.Join(root, "ws")
	if w := os.Getenv("AGORA_SMOKE_WORKSPACE"); w != "" {
		wsDir = w
		if sub, err = os.MkdirTemp(w, ".agora-smoke-"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(sub) })
	}
	proj := filepath.Join(sub, "proj")
	os.MkdirAll(proj, 0o700)
	os.WriteFile(filepath.Join(proj, "AGENTS.md"), []byte("# Test project\n\nEach task is a shell check. Run exactly the commands it gives, in one Bash call, and reply with the command and its complete output, verbatim. Change no files and don't update tasks.\n"), 0o600)
	// The client commands link to kolo, which the sandbox must be able to
	// run: a copy in the workspace.
	kbin := filepath.Join(sub, "kolo-bin", "kolo")
	os.MkdirAll(filepath.Dir(kbin), 0o700)
	if b, err := os.ReadFile(kolo); err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(kbin, b, 0o700); err != nil {
		t.Fatal(err)
	}

	// kolo runner tools add tart; kolo runner grant tart --agent elliot,
	// in a config folder of the test's own (the owner's is untouched).
	cfg := filepath.Join(root, "cfg")
	os.MkdirAll(cfg, 0o700)
	if from, err := runner.CopyVMHelpers(cfg, home, os.Getenv("PATH")); err != nil {
		t.Fatal(err)
	} else {
		t.Logf("helpers: %v", from)
	}
	g := &runner.Grants{}
	g.Grant("tart", []string{"elliot"}, nil, "tart")
	g.Save(runner.GrantsPath(cfg))
	(&runner.UserTools{Tools: []runner.UserTool{{Name: "tart", Gateway: "tart"}}}).Save(runner.UserToolsPath(cfg))

	me, reviewers := "elliot", []string{"dennis"}
	a := runner.NewTestAgora(t, []map[string]any{
		{"id": taskA, "title": "#0001 VM check", "status": "claimed", "assignee": me, "reviewers": reviewers,
			"room": "studio", "team": "core", "message_id": "m-task-1", "waits_on": []string{}, "body": "Run the VM check in the message."},
		{"id": taskB, "title": "#0002 Later", "status": "open", "assignee": me, "reviewers": reviewers,
			"room": "studio", "team": "core", "message_id": "m-task-2", "waits_on": []string{taskA}, "body": "Nothing yet."},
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
		Detector: d, Timeout: 10 * time.Minute, HeartbeatEvery: time.Hour, Outer: mech, Home: home, Workspace: wsDir,
		SessionTurns: runner.DefaultSessionTurns, SessionChars: runner.DefaultSessionChars, SessionContext: runner.DefaultSessionContext,
		LiveRuntimes: true, Live: m, Logf: logf, GrantsPath: runner.GrantsPath(cfg), ToolsPath: runner.UserToolsPath(cfg),
	}
	r.Environ = os.Environ()
	if tune != nil {
		tune(r)
	}
	r.Policy.Outer = true
	runner.SetVMClientForTest(r, kbin)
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
		// Belt and braces: no clone of this test may outlive it.
		out, _ := exec.Command("tart", "list", "--quiet").Output()
		for _, vm := range strings.Fields(string(out)) {
			if strings.HasPrefix(vm, "kolo-smoke-") {
				t.Errorf("clone %s outlived the test; deleting it", vm)
				exec.Command("tart", "stop", vm).Run()
				exec.Command("tart", "delete", vm).Run()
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
	mk := func(id, reason, status, body string) *runner.Run {
		run := runner.SampleRunForTest()
		run.ID, run.Reason = id, reason
		run.Agent.Runtime, run.Agent.Model, run.Agent.Access = cli.Claude, "haiku", runner.AccessWorkspace
		run.Agent.Owner = runner.Person{ID: "u-owner", Handle: "brennan"}
		run.Agent.Instructions = "You are Elliot, a coder. Be brief. When a message gives shell commands, run exactly those commands in one Bash call and reply with the command and its complete output, verbatim."
		run.Room.ProjectPath = proj
		run.TaskID = taskA
		run.Task = &runner.TaskInfo{ID: taskA, Title: "#0001 VM check", Status: status, Team: "core", Room: "studio", MessageID: "m-task-1", Assignee: &me, Reviewers: reviewers}
		thread := "m-task-1"
		run.ThreadID = &thread
		run.Context = nil
		run.Trigger = client.Message{Seq: 1, Author: client.Author{ID: "u-owner", Handle: "brennan", Name: "Brennan"}, Body: body}
		return run
	}
	return &tartSmoke{ctx: ctx, bc: bc, a: a, r: r, root: root, proj: proj, mk: mk, running: running, show: show,
		log: func() string { mu.Lock(); defer mu.Unlock(); return strings.Join(logs, "\n") }}
}
