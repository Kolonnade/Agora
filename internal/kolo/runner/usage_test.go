package runner

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/usage"
)

// The fixtures in testdata are real output (0097):
//   - usage-claude-stream.jsonl: claude -p … --output-format stream-json
//     --verbose (Claude Code 2.1.330, a claude.ai login), with fields that
//     name the machine (paths, tool lists) removed;
//   - usage-codex-exec.jsonl: codex exec --json, as printed;
//   - usage-opencode-run.jsonl: a hosted OpenCode run on an OpenRouter
//     model, rebuilt in run --format json's event shape from the parts in
//     OpenCode's database (tool inputs and outputs left out).

// usageJSON is the usage JSON a run of rt reports whose CLI prints fixture,
// without the fields that depend on the prompt or the clock.
func usageJSON(t *testing.T, rt, model, fixture string) string {
	t.Helper()
	fx, _ := filepath.Abs(filepath.Join("testdata", fixture))
	s := newSetup(t, rt, `cat '`+fx+`'`)
	run := sampleRun()
	run.Agent.Runtime, run.Agent.Model = rt, model
	u, _ := s.runOne(t, run)["usage"].(map[string]any)
	for _, k := range []string{"duration_ms", "prompt_chars", "prompt_parts"} {
		if u[k] == nil {
			t.Errorf("%s: no %s", rt, k)
		}
		delete(u, k)
	}
	b, _ := json.Marshal(u)
	return string(b)
}

// The usage JSON the server gets has the same fields and values as before
// the parsing moved to Karyatid (0200, 0201), byte for byte.
func TestUsageJSONUnchanged(t *testing.T) {
	for _, c := range []struct{ rt, model, fixture, want string }{
		{"claude", "haiku", "usage-claude-stream.jsonl",
			`{"cache_read_tokens":11851,"cache_write_tokens":22197,"cost_kind":"api_equivalent","cost_usd":0.004560110000000001,"fresh":true,"fresh_reason":"no_session","input_tokens":2,"model":"claude-haiku-5-5","output_tokens":4,"reasoning_tokens":0,"runtime":"claude","session_chars":0,"session_turns":0,"turns":1}`},
		{"claude", "haiku", "claude-subagents.jsonl",
			`{"cache_read_tokens":98254,"cache_write_tokens":54390,"cost_kind":"api_equivalent","cost_usd":0.010544965,"fresh":true,"fresh_reason":"no_session","input_tokens":14,"model":"claude-haiku-5-5","output_tokens":1469,"reasoning_tokens":226,"runtime":"claude","session_chars":0,"session_turns":0,"turns":3}`},
		{"codex", "gpt-6-sol", "usage-codex-exec.jsonl",
			`{"cache_read_tokens":0,"cache_write_tokens":0,"cost_kind":"api_equivalent","cost_usd":0.04101,"fresh":true,"fresh_reason":"no_session","input_tokens":20480,"model":"gpt-6-sol","output_tokens":5,"reasoning_tokens":0,"runtime":"codex","session_chars":0,"session_turns":0,"turns":1}`},
		{"opencode", "openrouter/x/y", "usage-opencode-run.jsonl",
			`{"cache_read_tokens":74240,"cache_write_tokens":0,"cost_kind":"billed","cost_usd":0.0012204386400000002,"fresh":true,"fresh_reason":"no_session","input_tokens":19930,"model":"openrouter/x/y","output_tokens":773,"reasoning_tokens":321,"runtime":"opencode","session_chars":0,"session_turns":0,"tool_calls":4,"turns":5}`},
	} {
		if got := usageJSON(t, c.rt, c.model, c.fixture); got != c.want {
			t.Errorf("%s:\n%s\nwant\n%s", c.fixture, got, c.want)
		}
	}
}

// The runner sends a run's usage, with its session and prompt facts, in
// the run's finish (0097).
func TestRunnerFinishCarriesUsage(t *testing.T) {
	fx, _ := filepath.Abs(filepath.Join("testdata", "usage-claude-stream.jsonl"))
	s := newSetup(t, cli.Claude, `cat '`+fx+`'`)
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
	u := usage.Usage{Runtime: cli.Claude, Model: "m", InputTokens: 1, CostKind: usage.CostUnknown, Fresh: true, FreshReason: usage.FreshNoSession, Prompt: parts}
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
