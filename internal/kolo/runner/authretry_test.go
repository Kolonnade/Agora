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

	"github.com/Kolonnade/Karyatid/authretry"
	"github.com/Kolonnade/Karyatid/cli"
)

// Tests never reach Anthropic, and a sign-in failure retries at once.
func init() {
	anthropic = &authretry.Prober{}
	authRetryWaits = []time.Duration{time.Millisecond}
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
	oldWaits, oldProber := authRetryWaits, anthropic
	authRetryWaits, anthropic = waits, &authretry.Prober{StatusURL: srv.URL + "/status.json", ProbeURL: srv.URL + "/v1/models"}
	t.Cleanup(func() { authRetryWaits, anthropic = oldWaits, oldProber })
}

// TestAuthRetry (0159): "Not logged in" doesn't fail the run or drop its
// session: the runner pauses, checks Anthropic, and tries again with the
// same session; when sign-in keeps failing it fails, saying so.
func TestAuthRetry(t *testing.T) {
	stubAnthropic(t, 10*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond)
	s := newSetup(t, cli.Claude, `n=$(cat "$0.count" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$0.count"
if [ -f "$0.fail" ] && [ $n -le $(cat "$0.fail") ]; then
  echo '{"type":"result","is_error":true,"result":"Not logged in · Please run /login"}'; exit 1
fi
echo '{"type":"result","is_error":false,"result":"ok","session_id":"sess-7"}'`)
	bin := filepath.Join(s.bin, cli.Claude)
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
