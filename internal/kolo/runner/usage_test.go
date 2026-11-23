package runner

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

// The fixtures in testdata are real output (0097):
//   - usage-claude-stream.jsonl: claude -p … --output-format stream-json
//     --verbose (Claude Code 2.1.330, a claude.ai login), with fields that
//     name the machine (paths, tool lists) removed;
//   - usage-codex-exec.jsonl: codex exec --json, as printed;
//   - usage-opencode-run.jsonl: a hosted OpenCode run on an OpenRouter
//     model, rebuilt in run --format json's event shape from the parts in
//     OpenCode's database (tool inputs and outputs left out).

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestClaudeUsageFromStreamJSON(t *testing.T) {
	res, err := Parse(Claude, fixture(t, "usage-claude-stream.jsonl"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "ok" {
		t.Fatalf("text %q", res.Text)
	}
	u := res.Usage
	if u == nil {
		t.Fatal("no usage")
	}
	if u.Model != "claude-haiku-5-5" || u.InputTokens != 2 || u.OutputTokens != 4 || u.CacheReadTokens != 11851 || u.CacheWriteTokens != 22197 {
		t.Fatalf("usage %+v", u)
	}
	if u.CostUSD == nil || !near(*u.CostUSD, 0.00456011) {
		t.Fatalf("cost %v", u.CostUSD)
	}
	// apiKeySource "none" is a claude.ai login: a subscription.
	if u.CostKind != CostAPIEquivalent || u.Turns != 1 {
		t.Fatalf("kind %q turns %d", u.CostKind, u.Turns)
	}
	if u.Tokens() != 2+4+11851+22197 {
		t.Fatalf("tokens %d", u.Tokens())
	}
}

func TestClaudeCostKindFromAPIKeySource(t *testing.T) {
	out := strings.Replace(string(fixture(t, "usage-claude-stream.jsonl")), `"apiKeySource":"none"`, `"apiKeySource":"ANTHROPIC_API_KEY"`, 1)
	res, _ := Parse(Claude, []byte(out), nil)
	if res.Usage == nil || res.Usage.CostKind != CostBilled {
		t.Fatalf("an API key is billed: %+v", res.Usage)
	}
	// No init event: who pays is unknown.
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if !strings.Contains(l, `"subtype":"init"`) {
			lines = append(lines, l)
		}
	}
	res, _ = Parse(Claude, []byte(strings.Join(lines, "\n")), nil)
	if res.Usage == nil || res.Usage.CostKind != CostUnknown {
		t.Fatalf("no init: %+v", res.Usage)
	}
}

func TestCodexUsageFromExecJSON(t *testing.T) {
	res, err := Parse(Codex, fixture(t, "usage-codex-exec.jsonl"), nil)
	if err != nil {
		t.Fatal(err)
	}
	u := res.Usage
	if u == nil || u.InputTokens != 20480 || u.OutputTokens != 5 || u.CacheReadTokens != 0 || u.Turns != 1 {
		t.Fatalf("usage %+v", u)
	}
	// Codex names no model: the agent's, priced at the table.
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"x"}}`), 0o600)
	codexPriced(u, "gpt-6.2-sol", home, nil, res.SessionID)
	if u.CostUSD == nil || !near(*u.CostUSD, (20480*2.0+5*10.0)/1e6) || u.CostKind != CostAPIEquivalent {
		t.Fatalf("priced %+v %v", u, u.CostUSD)
	}
	os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"auth_mode":"apikey"}`), 0o600)
	codexPriced(u, "gpt-6.2-sol", home, nil, res.SessionID)
	if u.CostKind != CostBilled {
		t.Fatalf("api key: %q", u.CostKind)
	}
	// An unknown model: tokens only, no guessed cost.
	codexPriced(u, "gpt-someday", home, nil, res.SessionID)
	if u.CostUSD != nil || u.CostKind != CostUnknown || u.Tokens() != 20485 {
		t.Fatalf("unknown model %+v", u)
	}
}

func TestCodexCachedInputAndSessionModel(t *testing.T) {
	out := `{"type":"thread.started","thread_id":"01aa-bb"}
{"type":"turn.completed","usage":{"input_tokens":1000,"cached_input_tokens":800,"output_tokens":50,"reasoning_output_tokens":20}}
{"type":"item.completed","item":{"id":"i1","type":"mcp_tool_call"}}
{"type":"turn.completed","usage":{"input_tokens":1200,"cached_input_tokens":1000,"output_tokens":10,"reasoning_output_tokens":0}}
{"type":"item.completed","item":{"id":"i2","type":"agent_message","text":"done"}}`
	res, _ := Parse(Codex, []byte(out), nil)
	u := res.Usage
	if u.InputTokens != 400 || u.CacheReadTokens != 1800 || u.OutputTokens != 60 || u.ReasoningTokens != 20 || u.Turns != 2 || u.ToolCalls != 1 {
		t.Fatalf("usage %+v", u)
	}
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "11", "22")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "rollout-2026-11-22T23-17-08-01aa-bb.jsonl"),
		[]byte(`{"timestamp":"2026-11-22T23:17:08.1Z","type":"session_meta","payload":{}}`+"\n"+
			`{"timestamp":"2026-11-22T23:17:08.2Z","type":"turn_context","payload":{"cwd":"/x","model":"gpt-5.5"}}`+"\n"), 0o600)
	codexPriced(u, "", home, []string{"CODEX_API_KEY=sk-test"}, "01aa-bb")
	want := (400*5.0 + 1800*0.5 + 60*30.0) / 1e6
	if u.Model != "gpt-5.5" || u.CostUSD == nil || !near(*u.CostUSD, want) || u.CostKind != CostBilled {
		t.Fatalf("session model %+v %v", u, u.CostUSD)
	}
}

func TestCodexPriceTable(t *testing.T) {
	for m, p := range codexPrices {
		if p.In <= 0 || p.Out <= 0 || p.Cached < 0 || p.Cached > p.In || p.Out < p.In {
			t.Errorf("%s: odd prices %+v", m, p)
		}
	}
	if codexPricesDate == "" {
		t.Fatal("the table needs its date")
	}
	u := &Usage{Model: "openai/GPT-5.5", InputTokens: 1_000_000}
	if c := codexCost(u); c == nil || !near(*c, 5) {
		t.Fatalf("openai/ prefix and case: %v", c)
	}
}

func TestOpenCodeUsageFromRunJSON(t *testing.T) {
	res, err := Parse(OpenCode, fixture(t, "usage-opencode-run.jsonl"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "Posted my intro and passed the mic to @acidburn." {
		t.Fatalf("text %q", res.Text)
	}
	u := res.Usage
	if u == nil || u.InputTokens != 19930 || u.OutputTokens != 773 || u.ReasoningTokens != 321 || u.CacheReadTokens != 74240 || u.Turns != 5 || u.ToolCalls != 4 {
		t.Fatalf("usage %+v", u)
	}
	if u.CostUSD == nil || !near(*u.CostUSD, 0.00122043904) {
		t.Fatalf("cost %v", u.CostUSD)
	}
	u.Model = "openrouter/deepseek/deepseek-v4.1-flash"
	if openCodeCostKind(u) != CostBilled {
		t.Fatal("openrouter is billed")
	}
	u.Model = "anthropic/claude-sonnet-5"
	if openCodeCostKind(u) != CostAPIEquivalent {
		t.Fatal("a provider login is API-equivalent")
	}
	// A free model reports cost 0: no cost is claimed.
	free := &Usage{Model: "opencode/big-pickle", InputTokens: 10, CostUSD: f64(0)}
	if openCodeCostKind(free) != CostUnknown || free.CostUSD != nil {
		t.Fatalf("free %+v", free)
	}
}

func TestOpenCodeStepSentTwiceCountsOnce(t *testing.T) {
	line := `{"type":"step_finish","sessionID":"s","part":{"id":"p1","type":"step-finish","tokens":{"input":10,"output":2,"reasoning":0,"cache":{"read":0,"write":0}},"cost":0.5}}`
	res, _ := Parse(OpenCode, []byte(line+"\n"+line), nil)
	if res.Usage.InputTokens != 10 || !near(*res.Usage.CostUSD, 0.5) {
		t.Fatalf("%+v", res.Usage)
	}
}

// The runner sends a run's usage, with its session and prompt facts, in
// the run's finish (0097).
func TestRunnerFinishCarriesUsage(t *testing.T) {
	fx, _ := filepath.Abs(filepath.Join("testdata", "usage-claude-stream.jsonl"))
	s := newSetup(t, Claude, `cat '`+fx+`'`)
	fin := s.runOne(t, sampleRun())
	if fin["status"] != "done" {
		t.Fatalf("finish %v", fin)
	}
	u, _ := fin["usage"].(map[string]any)
	if u == nil {
		t.Fatalf("no usage in %v", fin)
	}
	if u["runtime"] != "claude" || u["model"] != "claude-haiku-5-5" || u["cache_write_tokens"] != float64(22197) || u["cost_kind"] != "api_equivalent" ||
		u["fresh"] != true || u["fresh_reason"] != "no_session" || u["prompt_chars"].(float64) <= 0 {
		t.Fatalf("usage %v", u)
	}
	if parts, _ := u["prompt_parts"].(map[string]any); parts["system"] == nil || parts["user"] == nil {
		t.Fatalf("parts %v", u["prompt_parts"])
	}
	// The second run resumes the session the first saved.
	fin = s.runOne(t, sampleRun())
	u, _ = fin["usage"].(map[string]any)
	if u["fresh"] != false || u["session_turns"] != float64(1) || u["session_chars"].(float64) <= 0 {
		t.Fatalf("resumed usage %v", u)
	}
}

func TestUsageAddsAttempts(t *testing.T) {
	a := &Usage{Runtime: Claude}
	a.add(&Usage{InputTokens: 5, OutputTokens: 1, CostUSD: f64(0.1), CostKind: CostBilled, Model: "m"})
	a.add(&Usage{InputTokens: 7, CostUSD: f64(0.2), CostKind: CostBilled})
	if a.InputTokens != 12 || !near(*a.CostUSD, 0.3) || a.CostKind != CostBilled || a.Model != "m" {
		t.Fatalf("%+v", a)
	}
}

func TestPromptPartsAndUsageJSON(t *testing.T) {
	run := &Run{ID: "r1", Reason: "mention", Agent: Agent{Handle: "a", Instructions: "Be brief."},
		Room:    Room{Slug: "x"},
		Trigger: client.Message{ID: "t", Seq: 3, Body: "@a hi"},
		Context: []client.Message{{ID: "c1", Seq: 1, Body: "earlier"}, {ID: "c2", Seq: 2, Body: "more"}, {ID: "t", Seq: 3, Body: "@a hi"}},
		Pins:    []Pin{{Body: "pinned note"}}}
	p := BuildPrompt(run, 0)
	parts := PromptParts(run, 0, p)
	if parts["context_messages"] != 2 || parts["instructions"] != len("Be brief.") || parts["pins"] == 0 || parts["trigger"] == 0 ||
		parts["system"] != len(p.System) || parts["user"] != len(p.User) {
		t.Fatalf("parts %v", parts)
	}
	u := Usage{Runtime: Claude, Model: "m", InputTokens: 1, CostKind: CostUnknown, Fresh: true, FreshReason: FreshNoSession, Prompt: parts}
	b, _ := json.Marshal(u)
	for _, want := range []string{`"cost_usd":null`, `"fresh":true`, `"fresh_reason":"no_session"`, `"prompt_parts":{`, `"cost_kind":"unknown"`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("%s lacks %s", b, want)
		}
	}
	if strings.Contains(string(b), "apiKeySource") || strings.Contains(string(b), "Be brief") {
		t.Fatalf("leaks %s", b)
	}
}
