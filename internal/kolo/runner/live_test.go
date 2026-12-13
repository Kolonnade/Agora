package runner

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// Sandbox confines a long-lived runtime's process with the same profile
// pieces and proxy as a one-shot run (0169).
func TestSandboxConfine(t *testing.T) {
	home, work, state := t.TempDir(), t.TempDir(), t.TempDir()
	inv := &Invocation{Bin: "/bin/claude", Args: []string{"-p"}, Env: []string{"A=1"}, Dir: work}

	s := &Sandbox{Mech: "seatbelt", Runtime: Claude, Home: home, Work: work, Scratch: work, State: state,
		Hosts: ProviderHosts(Claude), Keychain: true, Shared: true}
	out, cleanup, err := s.Confine(inv)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if out.Bin != SandboxExec || out.Args[0] != "-p" || out.Args[2] != "/bin/claude" || out.Args[3] != "-p" {
		t.Fatalf("not wrapped in sandbox-exec: %s %v", out.Bin, out.Args)
	}
	profile := out.Args[1]
	for _, want := range []string{work, state, home + "/.claude", "(deny network-outbound)", loginKeychain(home), globRegex(work + "/**/.git/hooks/**")} {
		if !strings.Contains(profile, want) {
			t.Errorf("profile lacks %q", want)
		}
	}
	if !slices.ContainsFunc(out.Env, func(kv string) bool { return strings.HasPrefix(kv, "HTTPS_PROXY=http://127.0.0.1:") }) ||
		!slices.Contains(out.Env, "A=1") || !slices.Contains(out.Env, "NO_PROXY=localhost,127.0.0.1,::1") {
		t.Errorf("env: %v", out.Env)
	}
	if len(inv.Env) != 1 {
		t.Errorf("Confine changed the caller's invocation: %v", inv.Env)
	}

	// Any host: no proxy, the network open; not shared: no write
	// protection.
	s.Hosts, s.Shared = []string{"*"}, false
	out, cleanup2, err := s.Confine(inv)
	if err != nil {
		t.Fatal(err)
	}
	cleanup2()
	if strings.Contains(out.Args[1], "(deny network-outbound)") || strings.Contains(out.Args[1], globRegex(work+"/**/.git/hooks/**")) || len(out.Env) != 1 {
		t.Errorf("open network or write protection where none was asked: env %v", out.Env)
	}

	var none *Sandbox
	if out, _, err := none.Confine(inv); err != nil || out != inv {
		t.Errorf("a nil Sandbox must leave the invocation alone")
	}
}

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
