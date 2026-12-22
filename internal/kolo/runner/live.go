package runner

import (
	"encoding/json"
	"fmt"
)

// ToolStep is the redacted one-line step for one tool call, as one-shot
// runs show it: id deduplicates (a call seen again returns false), parent
// is the id of the subagent call it runs under ("" for the main agent).
// Long-lived adapters whose stream differs from the one-shot format (the
// Codex app server, OpenCode's event stream) map each tool call to its
// name and input and call this.
func (e *StepExtractor) ToolStep(id, name string, input map[string]json.RawMessage, parent string) (Step, bool) {
	if id != "" && e.markSeen("tool:"+id) {
		return Step{}, false
	}
	var st Step
	var ok bool
	if isSubagentTool(name) {
		st, ok = e.subagentStep("Starting", id, input)
	} else {
		st, ok = formatToolStep(name, input, e.San, e.now())
	}
	if ok && parent != "" {
		st, ok = finalizeStep(fmt.Sprintf("Subagent %d: %s", e.subagentNum(parent), st.Text), st.Tool, st.At)
	}
	return st, ok
}
