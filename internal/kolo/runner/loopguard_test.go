package runner

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func openCodeTool(id, tool, input, status, errMsg string) string {
	return fmt.Sprintf(`{"type":"tool_use","part":{"type":"tool","tool":%q,"callID":%q,"state":{"status":%q,"input":%s,"error":%q}}}`, tool, id, status, input, errMsg)
}

func feedAll(t *testing.T, g *loopGuard, lines ...string) (int, error) {
	t.Helper()
	for i, l := range lines {
		if err := g.Feed([]byte(l)); err != nil {
			return i, err
		}
	}
	return len(lines), nil
}

// The DeepSeek loop: agora_call without arguments, refused each time.
func TestLoopGuardSameFailingCall(t *testing.T) {
	g := newLoopGuard(OpenCode)
	bad := `invalid arguments for get_agent: validating root: required: missing properties: ["agent"]`
	var lines []string
	for i := range 5 {
		lines = append(lines, openCodeTool(fmt.Sprint("c", i), "agora_agora_call", `{"tool":"get_agent"}`, "error", bad))
	}
	n, err := feedAll(t, g, lines...)
	if err == nil || n != 2 {
		t.Fatalf("stopped at %d: %v", n, err)
	}
	if !strings.Contains(err.Error(), "agora_agora_call get_agent failed 3 times in a row with the same arguments") || !strings.Contains(err.Error(), "missing properties") {
		t.Fatalf("%v", err)
	}
	// Once only.
	if err := g.Feed([]byte(lines[4])); err != nil {
		t.Fatalf("tripped twice: %v", err)
	}
}

// Invalid arguments, varied each time: still a misuse.
func TestLoopGuardInvalidArgumentsVaried(t *testing.T) {
	g := newLoopGuard(OpenCode)
	_, err := feedAll(t, g,
		openCodeTool("a", "agora_reply", `{"body":"x"}`, "error", "invalid arguments: missing properties: [\"inbox_id\"]"),
		openCodeTool("b", "agora_reply", `{"body":"y"}`, "error", "invalid arguments: missing properties: [\"inbox_id\"]"),
		openCodeTool("c", "agora_reply", `{"text":"z"}`, "error", "invalid arguments: missing properties: [\"inbox_id\"]"))
	if err == nil || !strings.Contains(err.Error(), "agora_reply was called with invalid arguments 3 times in a row") {
		t.Fatalf("%v", err)
	}
}

// Work, not a loop: a failing test, an edit, the test again; and the same
// failure only twice.
func TestLoopGuardNotALoop(t *testing.T) {
	g := newLoopGuard(OpenCode)
	var lines []string
	for i := range 6 {
		lines = append(lines,
			openCodeTool(fmt.Sprint("t", i), "bash", `{"command":"go test ./..."}`, "error", "exit status 1"),
			openCodeTool(fmt.Sprint("e", i), "edit", fmt.Sprintf(`{"path":"a.go","n":%d}`, i), "completed", ""))
	}
	lines = append(lines,
		openCodeTool("x1", "read", `{"path":"b"}`, "error", "no such file"),
		openCodeTool("x2", "read", `{"path":"b"}`, "error", "no such file"),
		openCodeTool("x3", "read", `{"path":"c"}`, "completed", ""),
		// A repeated event for a call already counted.
		openCodeTool("x3", "read", `{"path":"c"}`, "completed", ""))
	if n, err := feedAll(t, g, lines...); err != nil {
		t.Fatalf("stopped at %d: %v", n, err)
	}
}

// The same call succeeding, over and over.
func TestLoopGuardRepeats(t *testing.T) {
	g := newLoopGuard(OpenCode)
	var lines []string
	for i := range LoopRepeats + 2 {
		// Key order doesn't matter.
		in := `{"room":"agora","limit":5}`
		if i%2 == 1 {
			in = `{"limit":5,"room":"agora"}`
		}
		lines = append(lines, openCodeTool(fmt.Sprint("r", i), "agora_read_room", in, "completed", ""))
	}
	n, err := feedAll(t, g, lines...)
	if err == nil || n != LoopRepeats-1 || !strings.Contains(err.Error(), "called 10 times in a row") {
		t.Fatalf("stopped at %d: %v", n, err)
	}
}

func TestLoopGuardClaude(t *testing.T) {
	g := newLoopGuard(Claude)
	var lines []string
	for i := range 3 {
		lines = append(lines,
			fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tu%d","name":"mcp__agora__get_agent","input":{}}]}}`, i),
			fmt.Sprintf(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu%d","is_error":true,"content":[{"type":"text","text":"InputValidationError: agent is required"}]}]}}`, i))
	}
	_, err := feedAll(t, g, lines...)
	if err == nil || !strings.Contains(err.Error(), "mcp__agora__get_agent failed 3 times") || !strings.Contains(err.Error(), "agent is required") {
		t.Fatalf("%v", err)
	}
}

func TestLoopGuardCodex(t *testing.T) {
	g := newLoopGuard(Codex)
	var lines []string
	for i := range 3 {
		lines = append(lines,
			fmt.Sprintf(`{"type":"item.started","item":{"id":"m%d","type":"mcp_tool_call","server":"agora","tool":"get_agent","arguments":{}}}`, i),
			fmt.Sprintf(`{"type":"item.completed","item":{"id":"m%d","type":"mcp_tool_call","server":"agora","tool":"get_agent","arguments":{},"status":"failed","error":{"message":"invalid arguments for get_agent"}}}`, i))
	}
	_, err := feedAll(t, g, lines...)
	if err == nil || !strings.Contains(err.Error(), "agora:get_agent failed 3 times") {
		t.Fatalf("%v", err)
	}
}

// A looping OpenCode run is stopped long before its stall or timeout, its
// thread is told why, and its session is not kept.
func TestLoopingRunIsStopped(t *testing.T) {
	line := openCodeTool("ID", "agora_agora_call", `{"tool":"get_agent"}`, "error", `invalid arguments for get_agent: missing properties: ["agent"]`)
	var script strings.Builder
	script.WriteString(`if [ "$1" = models ]; then exit 0; fi` + "\n")
	script.WriteString(`echo '{"type":"step_start","sessionID":"ses-loop","part":{"type":"step-start"}}'` + "\n")
	for i := range 3 {
		script.WriteString("echo '" + strings.Replace(line, `"ID"`, fmt.Sprintf(`"c%d"`, i), 1) + "'\n")
	}
	script.WriteString("sleep 30\n")
	s := newSetup(t, OpenCode, script.String())
	s.r.Stall = 20 * time.Second
	s.r.Timeout = 25 * time.Second
	start := time.Now()
	run := sampleRun()
	run.Agent.Runtime, run.Agent.Model = OpenCode, "openrouter/deepseek/deepseek-v4-pro-0813"
	fin := s.runOne(t, run)
	if took := time.Since(start); took > 8*time.Second {
		t.Fatalf("stopped after %s", took)
	}
	if fin["status"] != "failed" || !strings.Contains(fin["error"].(string), "failed 3 times in a row") {
		t.Fatalf("finish %v", fin)
	}
	posts := s.f.posts()
	if len(posts) != 1 || !strings.Contains(posts[0].Body["body"].(string), "agora_agora_call get_agent failed 3 times in a row") {
		t.Fatalf("posts %v", posts)
	}
}
