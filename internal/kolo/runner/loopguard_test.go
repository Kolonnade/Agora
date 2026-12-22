package runner

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Karyatid/cli"
)

func openCodeTool(id, tool, input, status, errMsg string) string {
	return fmt.Sprintf(`{"type":"tool_use","part":{"type":"tool","tool":%q,"callID":%q,"state":{"status":%q,"input":%s,"error":%q}}}`, tool, id, status, input, errMsg)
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
	s := newSetup(t, cli.OpenCode, script.String())
	s.r.Stall = 20 * time.Second
	s.r.Timeout = 25 * time.Second
	start := time.Now()
	run := sampleRun()
	run.Agent.Runtime, run.Agent.Model = cli.OpenCode, "openrouter/deepseek/deepseek-v4-pro-0813"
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
