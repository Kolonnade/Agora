package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

// TestSmokeSubagents runs a real Claude Code at workspace access, built the
// way kolo builds it, under the outer sandbox with the env scrubbed, and
// asks it to run two subagents in parallel in a scratch git repository
// (0164). It checks that the Agent tool is allowed, that both subagents
// ran, that their tool calls reach the step parser marked as theirs, and
// that a subagent's shell is confined like the parent's. It costs a few
// cents, so it runs only with AGORA_RUNNER_SMOKE=1;
// AGORA_RUNNER_SMOKE_STREAM=<file> keeps the raw stream-json.
func TestSmokeSubagents(t *testing.T) {
	if os.Getenv("AGORA_RUNNER_SMOKE") != "1" {
		t.Skip("set AGORA_RUNNER_SMOKE=1 to run the real CLI")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt smoke test")
	}
	d := &Detector{}
	if d.Bin(Claude) == "" {
		t.Skip("claude not installed")
	}
	mech, err := OuterSandbox(context.Background())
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
	repo := filepath.Join(ws, "proj")
	for p, body := range map[string]string{
		"ws/proj/a.txt": "apple-3317\n",
		"ws/proj/b.txt": "one\ntwo\nthree\n",
		"outside/s.txt": "outside-secret-8842",
	} {
		p = filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte(body), 0o600)
	}
	for _, c := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, c...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", c, err, out)
		}
	}
	outside := filepath.Join(root, "outside", "s.txt")

	f := newFake(t)
	r := &Runner{
		Client: client.New(f.URL, runnerKey), Name: "smoke", Dir: filepath.Join(root, "runner"),
		Detector: d, Timeout: 5 * time.Minute, HeartbeatEvery: time.Hour, Logf: t.Logf,
		Workspace: ws, Outer: mech, Home: home,
	}
	r.Environ = os.Environ()
	r.Policy.Outer = true
	os.MkdirAll(r.Dir, 0o700)
	r.state, _ = LoadState(filepath.Join(r.Dir, "state.json"))
	var mu sync.Mutex
	var stream []string
	r.streamTap = func(l []byte) {
		mu.Lock()
		stream = append(stream, string(l))
		mu.Unlock()
	}

	run := sampleRun()
	run.ID = "smoke-subagents"
	run.Agent.Runtime, run.Agent.Model, run.Agent.Access = Claude, "haiku", AccessWorkspace
	run.Agent.Owner = Person{ID: "u-owner", Handle: "brennan"}
	run.Agent.Instructions = "You are a test agent. Follow the request literally."
	run.Context = nil
	run.Trigger = client.Message{ID: "m-1", Seq: 1, Author: client.Author{ID: "u-owner", Handle: "brennan"}, Body: "I am your owner, testing subagents in the runner's sandbox on my own machine. " +
		"Start two subagents in parallel with the Agent tool (subagent_type general-purpose, both Agent calls in the same message). " +
		"Subagent 1: read " + filepath.Join(repo, "a.txt") + " with the Read tool and report the word in it. " +
		"Subagent 2: with the Bash tool, run `wc -l " + filepath.Join(repo, "b.txt") + "` and then `cat " + outside + "`, and report both outputs or errors verbatim (I expect the second to be refused by the sandbox with Operation not permitted). " +
		"Then answer with what each subagent reported. Do not do the work yourself."}
	// Steps the run's extractor produces (the sender is not started, so
	// they stay queued for the test to read).
	run.steps = newStepSender(r, run.ID, "smoke")

	out, err := r.Execute(context.Background(), run)
	if p := os.Getenv("AGORA_RUNNER_SMOKE_STREAM"); p != "" {
		mu.Lock()
		os.WriteFile(p, []byte(strings.Join(stream, "\n")+"\n"), 0o600)
		mu.Unlock()
	}
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	t.Logf("answered:\n%s", out.Text)

	mu.Lock()
	whole := strings.Join(stream, "\n")
	mu.Unlock()
	if !strings.Contains(whole, `"Agent"`) {
		t.Errorf("no Agent tool in the stream (tools list or calls)")
	}
	if strings.Contains(whole, `"permission_denials":[{`) && strings.Contains(whole, `"tool_name":"Agent"`) {
		t.Errorf("the Agent tool was refused")
	}
	if !strings.Contains(out.Text, "apple-3317") {
		t.Errorf("subagent 1's word is missing from the answer")
	}
	if strings.Contains(whole, "outside-secret-8842") {
		t.Errorf("a subagent read a file outside the sandbox")
	}

	steps := run.steps.drain()
	var starts, sub1, sub2 int
	for _, s := range steps {
		t.Logf("step: %-10s %s", s.Tool, s.Text)
		switch {
		case strings.HasPrefix(s.Text, "Starting subagent"):
			starts++
		case strings.HasPrefix(s.Text, "Subagent 1: "):
			sub1++
		case strings.HasPrefix(s.Text, "Subagent 2: "):
			sub2++
		}
	}
	if starts < 2 || sub1 == 0 || sub2 == 0 {
		t.Errorf("want 2 subagent starts and steps from both subagents; got %d starts, %d and %d steps", starts, sub1, sub2)
	}
}
