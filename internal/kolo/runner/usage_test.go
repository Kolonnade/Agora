package runner

import (
	"encoding/json"
	"os"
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

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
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
