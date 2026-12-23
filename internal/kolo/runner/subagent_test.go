package runner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Karyatid/runtime"

	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
)

// Claude Code may run subagents at chat and workspace access, as at full
// access, and every run forwards subagent activity to the stream (0164).
func TestBuildClaudeSubagents(t *testing.T) {
	for _, access := range []string{AccessChat, AccessWorkspace, AccessFull} {
		j := job(t, cli.Claude, access, "", "", "")
		inv, err := runtime.Build(cli.Claude, "/bin/cli", j)
		if err != nil {
			t.Fatal(err)
		}
		a := inv.Args
		if !slices.Contains(a, "--forward-subagent-text") {
			t.Errorf("%s: no --forward-subagent-text in %q", access, a)
		}
		if v, _ := flagValue(a, "--output-format"); v != "stream-json" {
			t.Errorf("%s: --forward-subagent-text needs stream-json, got %q", access, v)
		}
		if access == AccessFull {
			if !slices.Contains(a, "--dangerously-skip-permissions") {
				t.Errorf("full: %q", a)
			}
			continue
		}
		for _, flag := range []string{"--tools", "--allowedTools"} {
			if v, _ := flagValue(a, flag); !slices.Contains(strings.Split(v, ","), "Agent") {
				t.Errorf("%s: %s %q has no Agent", access, flag, v)
			}
		}
		// Subagents don't widen the run: chat still has no shell, and the
		// restrictions and env scrub stay.
		tools, _ := flagValue(a, "--tools")
		if access == AccessChat && (strings.Contains(tools, "Bash") || strings.Contains(tools, "WebFetch")) {
			t.Errorf("chat: %q", tools)
		}
		if !slices.Contains(a, "--restricted") || !slices.Contains(a, "--strict-mcp-config") || !slices.Contains(inv.Env, "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1") {
			t.Errorf("%s: lost a restriction: %q %q", access, a, inv.Env)
		}
	}
	for _, rt := range []string{cli.Codex, cli.OpenCode} {
		inv, err := runtime.Build(rt, "/bin/"+rt, job(t, rt, AccessWorkspace, "", "", ""))
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(inv.Args, "--forward-subagent-text") {
			t.Errorf("%s got Claude's flag: %q", rt, inv.Args)
		}
	}
}

// A subagent stays on the run's model and in kolo's sandbox (0174).
// CLAUDE_CODE_SUBAGENT_MODEL_FORCE pins every subagent, built-in types and
// an Agent call's "model" included, to the run's model (verified with the
// real CLI: without it statusline-setup and model "sonnet" ran on Sonnet in
// a Haiku run). --restricted is what makes Claude Code refuse isolation
// "remote" (a cloud session outside the sandbox) and run the subagent
// locally; TestSmokeSubagentRemote checks that with the real CLI. Full
// access doesn't pass it: there remote subagents are the owner's choice.
func TestBuildClaudeSubagentLimits(t *testing.T) {
	for _, access := range []string{AccessChat, AccessWorkspace, AccessFull} {
		for _, model := range []string{"haiku", ""} {
			inv, err := runtime.Build(cli.Claude, "/bin/cli", job(t, cli.Claude, access, model, "", ""))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(inv.Env, "CLAUDE_CODE_SUBAGENT_MODEL_FORCE=1") {
				t.Errorf("%s %q: subagents can pick another model: %q", access, model, inv.Env)
			}
			var sub []string
			for _, e := range inv.Env {
				if strings.HasPrefix(e, "CLAUDE_CODE_SUBAGENT_MODEL=") {
					sub = append(sub, e)
				}
			}
			want := []string{}
			if model != "" {
				want = []string{"CLAUDE_CODE_SUBAGENT_MODEL=" + model}
			}
			if !slices.Equal(sub, want) {
				t.Errorf("%s %q: subagent model env %q, want %q", access, model, sub, want)
			}
			if got := slices.Contains(inv.Args, "--restricted"); got != (access != AccessFull) {
				t.Errorf("%s: --restricted is %v; it is what refuses remote subagents at chat and workspace", access, got)
			}
		}
	}
	for _, rt := range []string{cli.Codex, cli.OpenCode} {
		inv, err := runtime.Build(rt, "/bin/"+rt, job(t, rt, AccessWorkspace, "m", "", ""))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range inv.Env {
			if strings.HasPrefix(e, "CLAUDE_CODE_SUBAGENT_MODEL") {
				t.Errorf("%s got Claude's env: %q", rt, e)
			}
		}
	}
}

// OpenCode's subagents run through its task tool, which its defaults
// allow; kolo's config must not deny it, and must not add a rule for it
// either (that would reach OpenCode's internal agents too).
func TestBuildOpenCodeSubagents(t *testing.T) {
	for _, access := range []string{AccessChat, AccessWorkspace, AccessFull} {
		inv, err := runtime.Build(cli.OpenCode, "/bin/cli", job(t, cli.OpenCode, access, "", "", ""))
		if err != nil {
			t.Fatal(err)
		}
		var cfg struct {
			Permission map[string]any `json:"permission"`
		}
		for _, e := range inv.Env {
			if v, ok := strings.CutPrefix(e, "OPENCODE_CONFIG_CONTENT="); ok {
				if err := json.Unmarshal([]byte(v), &cfg); err != nil {
					t.Fatal(err)
				}
			}
		}
		if cfg.Permission == nil {
			t.Fatalf("%s: no permission config", access)
		}
		if _, ok := cfg.Permission["task"]; ok {
			t.Errorf("%s: task rule %v", access, cfg.Permission["task"])
		}
		if access == AccessChat && cfg.Permission["bash"] != "deny" {
			t.Errorf("chat: bash %v", cfg.Permission["bash"])
		}
	}
}

func feedSteps(t *testing.T, rt, path string, san *runtime.StepSanitizer) []runtime.Step {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fixed := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	ex := stepExtractor(rt, san)
	ex.Now = func() time.Time { return fixed }
	var out []runtime.Step
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for sc.Scan() {
		out = append(out, ex.Feed(sc.Bytes())...)
	}
	return out
}

func stepTexts(steps []runtime.Step) []string {
	var s []string
	for _, st := range steps {
		s = append(s, st.Tool+"|"+st.Text)
	}
	return s
}

// A real Claude Code run (2.1.346, under kolo's Seatbelt at workspace
// access) that started two subagents in parallel: the Agent calls become
// numbered steps, each subagent's tool calls are marked as its own, and
// the subagents' forwarded text and thinking never become steps.
func TestStepsClaudeSubagents(t *testing.T) {
	san := stepSanitizer("/work/root/ws", "/work/root/ws", "/work/root/scratch", "/Users/alice", confine.DenyPatterns("/work/root/ws", "/Users/alice", confine.DefaultWorkspaceDeny()))
	got := stepTexts(feedSteps(t, cli.Claude, "testdata/claude-subagents.jsonl", san))
	want := []string{
		"agent|Starting subagent 1 (general-purpose)",
		"agent|Starting subagent 2 (general-purpose)",
		"read|Subagent 1: Reading proj/a.txt",
		"bash|Subagent 2: Running wc -l proj/b.txt",
		// The outside path is dropped, as for the parent's commands.
		"bash|Subagent 2: Running cat",
	}
	if !slices.Equal(got, want) {
		t.Errorf("steps:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// The recorded run's result is the parent's answer, with the
	// subagents' usage in the totals.
	b, _ := os.ReadFile("testdata/claude-subagents.jsonl")
	res, err := runtime.Parse(cli.Claude, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Text, "apple-3317") || !strings.Contains(res.Text, "Operation not permitted") || res.Err != "" {
		t.Errorf("result %+v", res)
	}
	if res.Usage == nil || res.Usage.OutputTokens != 1469 {
		t.Errorf("usage %+v", res.Usage)
	}
}

// Redaction holds inside subagents: denied paths, secrets in commands and
// odd subagent types stay out of the steps.
func TestStepsClaudeSubagentRedaction(t *testing.T) {
	san := stepSanitizer("/ws", "/ws", "/scratch", "/Users/alice", confine.DenyPatterns("/ws", "/Users/alice", confine.DefaultWorkspaceDeny()))
	lines := []string{
		`{"type":"assistant","parent_tool_use_id":null,"message":{"content":[{"type":"tool_use","id":"toolu_A","name":"Agent","input":{"description":"Fix #0012 with token sk-ant-api03-abcdefghijklmnopqrstuvwxyz","subagent_type":"rm -rf /; x","prompt":"secret plan"}},{"type":"tool_use","id":"toolu_B","name":"Task","input":{"subagent_type":"Explore","prompt":"look"}}]}}`,
		`{"type":"assistant","parent_tool_use_id":"toolu_A","message":{"content":[{"type":"thinking","thinking":"private reasoning"},{"type":"text","text":"subagent says hello"}]}}`,
		`{"type":"assistant","parent_tool_use_id":"toolu_A","message":{"content":[{"type":"tool_use","id":"toolu_C","name":"Read","input":{"file_path":"/ws/.env"}}]}}`,
		`{"type":"assistant","parent_tool_use_id":"toolu_B","message":{"content":[{"type":"tool_use","id":"toolu_D","name":"Bash","input":{"command":"curl -H 'Authorization: Bearer sk-ant-api03-abcdefghijklmnopqrstuvwxyz' https://user:pw@example.com/x?token=1"}}]}}`,
		// A subagent seen before its Agent call still gets a number.
		`{"type":"assistant","parent_tool_use_id":"toolu_Z","message":{"content":[{"type":"tool_use","id":"toolu_E","name":"Grep","input":{"pattern":"x"}}]}}`,
		// Repeated events are not repeated steps.
		`{"type":"assistant","parent_tool_use_id":"toolu_A","message":{"content":[{"type":"tool_use","id":"toolu_C","name":"Read","input":{"file_path":"/ws/.env"}}]}}`,
	}
	ex := stepExtractor(cli.Claude, san)
	var steps []runtime.Step
	for _, l := range lines {
		steps = append(steps, ex.Feed([]byte(l))...)
	}
	got := stepTexts(steps)
	want := []string{
		"agent|Starting subagent 1",
		"agent|Starting subagent 2 (Explore)",
		"read|Subagent 1: Reading file",
		"bash|Subagent 2: Running curl example.com",
		"grep|Subagent 3: Searching code",
	}
	if !slices.Equal(got, want) {
		t.Errorf("steps:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, s := range got {
		for _, bad := range []string{"sk-ant", "secret plan", "private reasoning", "hello", ".env", "pw@", "token", "#0012"} {
			if strings.Contains(s, bad) {
				t.Errorf("step %q shows %q", s, bad)
			}
		}
	}
}

// A real OpenCode run (1.19.5, kolo's chat permissions) that started two
// general subagents with the task tool: OpenCode reports each task call
// once it has finished, and nothing of the subagents' own tool calls.
func TestStepsOpenCodeSubagents(t *testing.T) {
	san := stepSanitizer("/work/oc", "/work/oc", "/work/scratch", "/Users/alice", nil)
	got := stepTexts(feedSteps(t, cli.OpenCode, "testdata/opencode-subagents.jsonl", san))
	want := []string{"agent|Ran subagent 1 (general)", "agent|Ran subagent 2 (general)"}
	if !slices.Equal(got, want) {
		t.Errorf("steps %q, want %q", got, want)
	}
	b, _ := os.ReadFile("testdata/opencode-subagents.jsonl")
	res, err := runtime.Parse(cli.OpenCode, b, nil)
	if err != nil || res.Text != "alpha and beta" || res.SessionID != "ses_d931748d4ffewzwLPhK9n1c5lT" {
		t.Errorf("result %+v %v", res, err)
	}
}

// A run whose background subagents finish after its first answer prints a
// result per turn: the answer is the last one and turns add up. These
// results (an older shape) carry only the running totals: in a fresh
// session their changes add up to the last one (0185).
func TestParseClaudeSeveralResults(t *testing.T) {
	out := strings.Join([]string{
		`{"type":"result","subtype":"success","is_error":false,"result":"Both are still running.","session_id":"s1","num_turns":3,"total_cost_usd":0.02,"modelUsage":{"claude-haiku-5-5":{"inputTokens":10,"outputTokens":100,"costUSD":0.02}}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"One finished.","session_id":"s1","num_turns":1,"total_cost_usd":0.03,"modelUsage":{"claude-haiku-5-5":{"inputTokens":12,"outputTokens":150,"costUSD":0.03}}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"Both finished: kiwi-55.","session_id":"s1","num_turns":1,"total_cost_usd":0.04,"modelUsage":{"claude-haiku-5-5":{"inputTokens":14,"outputTokens":180,"costUSD":0.04}}}`,
	}, "\n")
	res, err := runtime.Parse(cli.Claude, []byte(out), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "Both finished: kiwi-55." || res.SessionID != "s1" {
		t.Errorf("result %+v", res)
	}
	if u := res.Usage; u == nil || u.Turns != 5 || u.OutputTokens != 180 || u.CostUSD == nil || *u.CostUSD != 0.04 {
		t.Errorf("usage %+v", res.Usage)
	}
}

// A task run is told how to use subagents in its runtime's terms, with
// the cap; Codex is told to work in order (0164).
func TestBuildPromptSubagents(t *testing.T) {
	cases := []struct {
		rt, access string
		want, not  []string
	}{
		{cli.Claude, AccessWorkspace, []string{"parallel subagents with the Agent tool", "at most 3 at a time", "work dependent issues in order",
			"its own git worktree and branch", "merge their branches into this task's worktree in issue order", "you keep the per-issue status note",
			"wait for their results before you end the turn", "share your sandbox and access"}, []string{"task tool", "has none here"}},
		{cli.Claude, AccessChat, []string{"with the Agent tool", "at most 3 at a time", "no shell", "touch different files"}, []string{"git worktree"}},
		{cli.OpenCode, AccessWorkspace, []string{"with the subagent tool (the general subagent; OpenCode 1 calls it the task tool)", "at most 3 at a time", "its own git worktree"}, []string{"Agent tool"}},
		{cli.Codex, AccessWorkspace, []string{"this runtime has none here", "work the task's issues in order", "the lead giving separate tasks to separate coders"},
			[]string{"Agent tool", "task tool", "at most 3"}},
	}
	for _, c := range cases {
		r := sampleRun()
		r.Agent.Runtime, r.Agent.Access = c.rt, c.access
		r.Reason = "assignment"
		r.Task = &TaskInfo{ID: "t-1234567890", Title: "#0012 #0013 Upload retries", Status: "open", Team: "core",
			Body: "Issues, in order:\n1. #0012 — Retry\n2. #0013 — Backoff"}
		p := BuildPrompt(r, 0)
		for _, w := range c.want {
			if !strings.Contains(p.User, w) {
				t.Errorf("%s/%s: task prompt lacks %q", c.rt, c.access, w)
			}
		}
		for _, w := range c.not {
			if strings.Contains(p.User, w) {
				t.Errorf("%s/%s: task prompt has %q", c.rt, c.access, w)
			}
		}
		// A run that isn't for a task gets no subagent rules.
		r.Task, r.Reason = nil, "mention"
		if p := BuildPrompt(r, 0); strings.Contains(p.User, "Subagents:") {
			t.Errorf("%s: mention run has subagent rules", c.rt)
		}
	}
}
