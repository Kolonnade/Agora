package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kolonnade/Karyatid/cli"
)

// TestRunnerSessionContext (0160): a session is resumed only while the
// context its last run ended with is under SessionContext; the size is
// measured from Claude's last model call and never sent to the server.
func TestRunnerSessionContext(t *testing.T) {
	s := newSetup(t, cli.Claude, `ctx=$(cat "$(dirname "$0")/ctx" 2>/dev/null || echo 1000)
echo '{"type":"assistant","message":{"id":"m1","model":"claude-opus-5-5","content":[{"type":"text","text":"x"}],"usage":{"input_tokens":5,"cache_read_input_tokens":1000,"cache_creation_input_tokens":0,"output_tokens":10}}}'
echo '{"type":"assistant","message":{"id":"m2","model":"claude-opus-5-5","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":10,"cache_read_input_tokens":'$ctx',"cache_creation_input_tokens":90,"output_tokens":100}}}'
echo '{"type":"result","is_error":false,"result":"ok","session_id":"sess-c"}'`)
	s.r.SessionTurns, s.r.SessionChars, s.r.SessionContext = 0, 0, 100000
	setCtx := func(n string) { os.WriteFile(filepath.Join(s.bin, "ctx"), []byte(n), 0o644) }
	get := func() Session {
		st, _ := LoadState(filepath.Join(s.dir, "state.json"))
		ss, _ := st.Get("ag1", "r1", cli.Claude)
		return ss
	}
	resumed := func() bool {
		args, _ := os.ReadFile(s.argsF)
		return strings.Contains(string(args), "--resume\nsess-c\n")
	}

	setCtx("50000")
	fin := s.runOne(t, sampleRun())
	if ss := get(); ss.Context != 50200 {
		t.Fatalf("context saved: %+v", ss)
	}
	if u, _ := fin["usage"].(map[string]any); u == nil || u["context"] != nil {
		t.Errorf("usage sent: %v", fin["usage"])
	}
	// Under the limit: resumed. This run ends past it.
	setCtx("120000")
	r2 := sampleRun()
	r2.ID = "run-2"
	s.runOne(t, r2)
	if !resumed() {
		t.Error("second run not resumed under the limit")
	}
	if ss := get(); ss.Context != 120200 {
		t.Fatalf("context after run 2: %+v", ss)
	}
	// Past the limit: fresh.
	setCtx("1000")
	r3 := sampleRun()
	r3.ID = "run-3"
	s.runOne(t, r3)
	if resumed() {
		t.Error("third run resumed past the limit")
	}
	if ss := get(); ss.Turns != 1 || ss.Context != 1200 {
		t.Errorf("fresh session: %+v", ss)
	}
}
