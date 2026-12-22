package runner

import (
	"encoding/json"
	"testing"
)

func TestToolStep(t *testing.T) {
	e := &StepExtractor{San: NewStepSanitizer("/w", "/w", "/w", "/h", nil)}
	st, ok := e.ToolStep("c1", "agora:claim_task", nil, "")
	if !ok || st.Text != "Claiming task" {
		t.Fatalf("Codex-style MCP name: %+v %v", st, ok)
	}
	if _, ok := e.ToolStep("c1", "agora:claim_task", nil, ""); ok {
		t.Error("the same call id twice made two steps")
	}
	raw, _ := json.Marshal("go test ./...")
	st, _ = e.ToolStep("c2", "bash", map[string]json.RawMessage{"command": raw}, "")
	if st.Text != "Running go test ./..." {
		t.Errorf("bash: %q", st.Text)
	}
	if st, _ := e.ToolStep("c3", "Agent", nil, ""); st.Text != "Starting subagent 1" {
		t.Errorf("subagent: %q", st.Text)
	}
	if st, _ := e.ToolStep("c4", "Read", map[string]json.RawMessage{"file_path": json.RawMessage(`"/w/a.go"`)}, "c3"); st.Text != "Subagent 1: Reading a.go" {
		t.Errorf("subagent's step: %q", st.Text)
	}
}
