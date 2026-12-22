package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kolonnade/Karyatid/cli"
)

// TestRunnerSessionPerProfile: the runner runs the CLI with the active
// profile's model, and a switch of profile starts a fresh CLI session, even
// to a profile with the same settings (0037). A session saved before
// profiles is resumed, so upgrading does not reset every agent.
func TestRunnerSessionPerProfile(t *testing.T) {
	s := newSetup(t, cli.Claude, `n=$(cat "$(dirname "$0")/n" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$(dirname "$0")/n"
echo '{"type":"result","is_error":false,"result":"ok","session_id":"sess-'$n'"}'`)
	run := func(id, profileID, profile, model string) *Run {
		r := sampleRun()
		r.ID = id
		r.Agent.ActiveProfileID, r.Agent.ActiveProfile, r.Agent.Model = profileID, profile, model
		return r
	}
	args := func() string {
		b, _ := os.ReadFile(s.argsF)
		return string(b)
	}
	resumed := func() string {
		t.Helper()
		if _, after, ok := strings.Cut(args(), "--resume\n"); ok {
			id, _, _ := strings.Cut(after, "\n")
			return id
		}
		return ""
	}

	// A session saved by a runner from before profiles, for these settings.
	st, _ := LoadState(filepath.Join(s.dir, "state.json"))
	if err := st.Put("ag1", "r1", Session{Runtime: cli.Claude, SessionID: "old", LastSeq: 5, Fingerprint: sessionFingerprint(run("x", "pa", "A", "claude-opus-5-5"))}); err != nil {
		t.Fatal(err)
	}
	s.runOne(t, run("run-1", "pa", "A", "claude-opus-5-5"))
	if got := resumed(); got != "old" || !strings.Contains(args(), "--model\nclaude-opus-5-5\n") {
		t.Fatalf("profile A after upgrade resumed %q:\n%s", got, args())
	}
	s.runOne(t, run("run-2", "pa", "A", "claude-opus-5-5"))
	if got := resumed(); got != "sess-1" {
		t.Fatalf("profile A again resumed %q, want sess-1", got)
	}
	// Switched to B: its model, in a new session.
	s.runOne(t, run("run-3", "pb", "B", "claude-sonnet-5-5"))
	if got := resumed(); got != "" || !strings.Contains(args(), "--model\nclaude-sonnet-5-5\n") {
		t.Fatalf("after switching to B resumed %q:\n%s", got, args())
	}
	s.runOne(t, run("run-4", "pb", "B", "claude-sonnet-5-5"))
	if got := resumed(); got != "sess-3" {
		t.Fatalf("B again resumed %q, want sess-3", got)
	}
	// C has B's settings, but is another profile.
	s.runOne(t, run("run-5", "pc", "C", "claude-sonnet-5-5"))
	if got := resumed(); got != "" {
		t.Fatalf("switching to C, same settings as B, resumed %q", got)
	}
	st, _ = LoadState(filepath.Join(s.dir, "state.json"))
	if ss, _ := st.Get("ag1", "r1", cli.Claude); ss.Profile != "pc" || ss.SessionID != "sess-5" {
		t.Fatalf("saved session %+v", ss)
	}
}
