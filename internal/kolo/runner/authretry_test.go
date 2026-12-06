package runner

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Tests never reach Anthropic, and a sign-in failure retries at once.
func init() {
	ClaudeStatusURL, AnthropicProbeURL = "", ""
	AuthRetryWaits = []time.Duration{time.Millisecond}
}

// stubAnthropic points the probe and status page at a local server and
// shortens the sign-in waits.
func stubAnthropic(t *testing.T, waits ...time.Duration) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status.json" {
			w.Write([]byte(`{"status":{"indicator":"none","description":"All Systems Operational"}}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	oldWaits, oldStatus, oldProbe := AuthRetryWaits, ClaudeStatusURL, AnthropicProbeURL
	AuthRetryWaits, ClaudeStatusURL, AnthropicProbeURL = waits, srv.URL+"/status.json", srv.URL+"/v1/models"
	t.Cleanup(func() { AuthRetryWaits, ClaudeStatusURL, AnthropicProbeURL = oldWaits, oldStatus, oldProbe })
}

// TestAuthRetry (0159): "Not logged in" doesn't fail the run or drop its
// session: the runner pauses, checks Anthropic, and tries again with the
// same session; when sign-in keeps failing it fails, saying so.
func TestAuthRetry(t *testing.T) {
	stubAnthropic(t, 10*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond)
	s := newSetup(t, Claude, `n=$(cat "$0.count" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$0.count"
if [ -f "$0.fail" ] && [ $n -le $(cat "$0.fail") ]; then
  echo '{"type":"result","is_error":true,"result":"Not logged in · Please run /login"}'; exit 1
fi
echo '{"type":"result","is_error":false,"result":"ok","session_id":"sess-7"}'`)
	bin := filepath.Join(s.bin, Claude)
	// A first run makes the session.
	if fin := s.runOne(t, sampleRun()); fin["status"] != "done" {
		t.Fatalf("first run %v", fin)
	}
	// The next two tries fail to sign in; the third works, still resuming.
	os.WriteFile(bin+".count", []byte("0"), 0o644)
	os.WriteFile(bin+".fail", []byte("2"), 0o644)
	run2 := sampleRun()
	run2.ID = "run-2"
	if fin := s.runOne(t, run2); fin["status"] != "done" {
		t.Fatalf("run with sign-in failures %v", fin)
	}
	if n, _ := os.ReadFile(bin + ".count"); strings.TrimSpace(string(n)) != "3" {
		t.Errorf("tries: %s", n)
	}
	if args, _ := os.ReadFile(s.argsF); !strings.Contains(string(args), "--resume\nsess-7\n") {
		t.Errorf("session dropped:\n%s", args)
	}
	// Sign-in never works: the run fails after the waits, saying why.
	os.WriteFile(bin+".count", []byte("0"), 0o644)
	os.WriteFile(bin+".fail", []byte("99"), 0o644)
	run3 := sampleRun()
	run3.ID = "run-3"
	fin := s.runOne(t, run3)
	if e := fmt.Sprint(fin["error"]); fin["status"] != "failed" || !strings.Contains(e, "sign-in failed 4 times") || !strings.Contains(e, "All Systems Operational") || !strings.Contains(e, "API up") {
		t.Errorf("finish %v", fin)
	}
}

// TestAuthGate (0159): while one run's sign-in is failing, other Claude
// runs wait for it.
func TestAuthGate(t *testing.T) {
	var g authGate
	if g.closedFor() != 0 {
		t.Error("a new gate is closed")
	}
	g.hold(time.Now().Add(50 * time.Millisecond))
	if g.closedFor() <= 0 {
		t.Error("held gate reads open")
	}
	if d := g.wait(t.Context()); d < 40*time.Millisecond {
		t.Errorf("didn't wait: %s", d)
	}
	g.hold(time.Now().Add(time.Hour))
	g.clear()
	if d := g.wait(t.Context()); d > 10*time.Millisecond {
		t.Errorf("waited after clear: %s", d)
	}
	if !authFailure(Claude, "claude failed: Not logged in · Please run /login: exit status 1") || authFailure(Codex, "Not logged in") || authFailure(Claude, "exit status 143") {
		t.Error("authFailure")
	}
}
