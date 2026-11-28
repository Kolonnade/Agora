package main

import (
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

// A bare kolo says what to do next (0106).
func TestBareKoloNextStep(t *testing.T) {
	// Nothing configured: connect this computer.
	ta := newTestApp(t)
	if code := ta.do(); code != exitUsage || !strings.Contains(ta.errb.String(), "Next step: this computer doesn't run your agents yet") ||
		!strings.Contains(ta.errb.String(), "/install | sh") {
		t.Fatalf("bare kolo, nothing configured: %d %s", code, ta.errb)
	}

	srv := kolotest.New()
	defer srv.Close()
	ta = configured(t, srv)
	// An old server without onboarding, and no runner here: connect, with
	// the profile's URL.
	if code := ta.do(); code != exitUsage || !strings.Contains(ta.errb.String(), "curl -fsSL "+srv.URL+"/install | sh") {
		t.Fatalf("bare kolo, old server: %d %s", code, ta.errb)
	}
	// The server's next step once a runner is connected elsewhere.
	srv.Onboarding = map[string]any{"stage": "setup_agent", "runners": 1, "next": "Create your setup agent: https://x/agents/new/setup"}
	if code := ta.do(); code != exitUsage || !strings.Contains(ta.errb.String(), "Next step: Create your setup agent") {
		t.Fatalf("bare kolo, setup_agent: %d %s", code, ta.errb)
	}
	if code := ta.do("whoami"); code != 0 || !strings.Contains(ta.out.String(), "next:    Create your setup agent") {
		t.Fatalf("whoami: %d %s", code, ta.out)
	}
	// Done: nothing more.
	srv.Onboarding = map[string]any{"stage": "done", "runners": 1, "next": ""}
	if code := ta.do(); code != exitUsage || strings.Contains(ta.errb.String(), "Next step") {
		t.Fatalf("bare kolo, done: %d %s", code, ta.errb)
	}
	if code := ta.do("whoami"); code != 0 || strings.Contains(ta.out.String(), "next:") {
		t.Fatalf("whoami done: %d %s", code, ta.out)
	}
}
