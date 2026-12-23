package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	agentrt "github.com/Kolonnade/Karyatid/runtime"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/detect"
	"github.com/Kolonnade/Karyatid/usage"
)

// smokeRunner is a runner for the smoke tests below: the fake Agora, the
// outer sandbox, a folder in the home folder, and every stdout line kept.
func smokeRunner(t *testing.T, rt string) (*Runner, func() []string) {
	t.Helper()
	if os.Getenv("AGORA_RUNNER_SMOKE") != "1" {
		t.Skip("set AGORA_RUNNER_SMOKE=1 to run the real CLI")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt smoke test")
	}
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
	f := newFake(t)
	var mu sync.Mutex
	var stream []string
	r := &Runner{
		Client: client.New(f.URL, runnerKey), Name: "smoke", Dir: filepath.Join(root, "runner"), Version: "test",
		Detector: d, Timeout: 5 * time.Minute, HeartbeatEvery: time.Hour, Outer: mech, Home: home, Logf: t.Logf,
		Workspace: filepath.Join(root, "ws"),
	}
	os.MkdirAll(r.Workspace, 0o700)
	r.streamTap = func(l []byte) {
		mu.Lock()
		stream = append(stream, string(l))
		mu.Unlock()
	}
	r.Environ = os.Environ()
	r.Policy.Outer = true
	os.MkdirAll(r.Dir, 0o700)
	r.state, _ = LoadState(filepath.Join(r.Dir, "state.json"))
	take := func() []string {
		mu.Lock()
		defer mu.Unlock()
		s := stream
		stream = nil
		return s
	}
	return r, take
}

func smokeExecute(t *testing.T, r *Runner, rt, model, id string, seq int64, body string) (*Run, string) {
	t.Helper()
	run := sampleRun()
	run.ID = id
	run.Agent.Runtime, run.Agent.Model, run.Agent.Access = rt, model, AccessWorkspace
	run.Agent.Owner = Person{ID: "u-owner", Handle: "brennan"}
	run.Agent.Instructions = "You are a test agent. Follow the request literally."
	run.Context = nil
	run.Trigger = client.Message{ID: id, Seq: seq, Author: client.Author{ID: "u-owner", Handle: "brennan"}, Body: body}
	out, err := r.Execute(context.Background(), run)
	if err != nil {
		t.Fatalf("run %s: %v", id, err)
	}
	t.Logf("%s answered: %s", id, out.Text)
	return run, out.Text
}

// TestSmokeResumedClaudeUsage runs a real Claude Code (haiku) twice under
// the outer sandbox, the second run resuming the first's session (0185):
// the second run reports its own turn's tokens and cost, not the
// session's running totals. A cent or so; AGORA_RUNNER_SMOKE=1 only.
func TestSmokeResumedClaudeUsage(t *testing.T) {
	r, take := smokeRunner(t, cli.Claude)
	run1, _ := smokeExecute(t, r, cli.Claude, "haiku", "smoke-usage-1", 1, "Remember the word tangerine. Reply with just: OK")
	take()
	run2, _ := smokeExecute(t, r, cli.Claude, "haiku", "smoke-usage-2", 2, "What word did I ask you to remember? Reply with just that word.")
	lines := take()
	u1, u2 := run1.usage, run2.usage
	if u1 == nil || u2 == nil || !u1.Fresh || u2.Fresh {
		t.Fatalf("run 2 did not resume run 1's session: %+v / %+v", u1, u2)
	}
	// What Claude Code printed for run 2: its own turn (usage) and the
	// session's running totals (modelUsage, total_cost_usd).
	var own, session int64
	var sessionCost float64
	for _, l := range lines {
		var m struct {
			Type     string `json:"type"`
			RawUsage struct {
				In    int64 `json:"input_tokens"`
				Out   int64 `json:"output_tokens"`
				Read  int64 `json:"cache_read_input_tokens"`
				Write int64 `json:"cache_creation_input_tokens"`
			} `json:"usage"`
			ModelUsage map[string]struct {
				In    int64 `json:"inputTokens"`
				Out   int64 `json:"outputTokens"`
				Read  int64 `json:"cacheReadInputTokens"`
				Write int64 `json:"cacheCreationInputTokens"`
			} `json:"modelUsage"`
			Cost float64 `json:"total_cost_usd"`
		}
		if json.Unmarshal([]byte(l), &m) != nil || m.Type != "result" {
			continue
		}
		own += m.RawUsage.In + m.RawUsage.Out + m.RawUsage.Read + m.RawUsage.Write
		session = 0
		for _, mu := range m.ModelUsage {
			session += mu.In + mu.Out + mu.Read + mu.Write
		}
		sessionCost = m.Cost
	}
	cost := func(u *usage.Usage) string {
		if u.CostUSD == nil {
			return "none"
		}
		return fmt.Sprintf("$%.6f", *u.CostUSD)
	}
	t.Logf("run 1: %d tokens, %s; run 2: %d tokens (in %d, read %d, write %d, out %d), %s; Claude Code's session totals after run 2: %d tokens, $%.6f",
		u1.Tokens(), cost(u1), u2.Tokens(), u2.InputTokens, u2.CacheReadTokens, u2.CacheWriteTokens, u2.OutputTokens, cost(u2), session, sessionCost)
	if own == 0 || session <= own {
		t.Fatalf("Claude Code's output changed: own %d, session %d", own, session)
	}
	if u2.Tokens() != own {
		t.Errorf("run 2 reported %d tokens, its own turn was %d (the session %d)", u2.Tokens(), own, session)
	}
	if u2.CostUSD == nil || *u2.CostUSD >= sessionCost || u1.CostUSD == nil || math.Abs(*u1.CostUSD+*u2.CostUSD-sessionCost) > 1e-9 {
		t.Errorf("costs: run 1 %s + run 2 %s should make the session's $%.6f", cost(u1), cost(u2), sessionCost)
	}
	if !strings.Contains(strings.ToLower(strings.Join(lines, "\n")), "tangerine") {
		t.Error("run 2 did not recall the word: not the same session?")
	}
}

// TestSmokeOpenCodeOwnConfigOff runs a real OpenCode (a free model) under
// the outer sandbox, with the owner's own OpenCode config in place, and
// asks it to list its tools (0186): Agora's are there; the owner's MCP
// servers' and plugins' are not. AGORA_RUNNER_SMOKE_OPENCODE_MODEL picks
// the model. Prints what the owner's config defines, for the record.
func TestSmokeOpenCodeOwnConfigOff(t *testing.T) {
	r, take := smokeRunner(t, cli.OpenCode)
	model := os.Getenv("AGORA_RUNNER_SMOKE_OPENCODE_MODEL")
	if model == "" {
		model = "opencode/deepseek-v4.1-flash-free"
	}
	owner := ownMCPServers(t, cli.OpenCode, agentrt.Job{OpenCodeVersion: "1.19.5", Home: r.Home, Env: r.Environ, WorkDir: r.Workspace})
	t.Logf("the owner's OpenCode MCP servers: %q", owner)
	_, text := smokeExecute(t, r, cli.OpenCode, model, "smoke-oc-tools", 1,
		"List the exact names of every tool you have, one per line, including every MCP tool, with nothing else. Then on a last line write MCP SERVERS: followed by the MCP server names your MCP tools come from.")
	take()
	answer := strings.ToLower(text)
	if !strings.Contains(answer, "agora_") {
		t.Errorf("no Agora tools listed:\n%s", answer)
	}
	for _, name := range append(owner, "quest_state", "quest_checkpoint") {
		if strings.Contains(answer, strings.ToLower(name)) {
			t.Errorf("the owner's %q is reachable:\n%s", name, answer)
		}
	}
}
