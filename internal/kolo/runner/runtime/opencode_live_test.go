package runtime_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Agora/internal/kolo/runner/runtime"
	"github.com/Kolonnade/Agora/internal/kolo/runner/runtime/runtimetest"
)

// TestOpenCodeLiveMCP starts the real opencode serve as kolo would (its
// sandbox, proxy, scrubbed env) and checks GET /mcp: agora is the only MCP
// server connected; the owner's own servers (Batty here) are listed only
// as disabled (0186 turns them off by name). Runs with AGORA_RUNTIME_CONFORMANCE=opencode (or all).
func TestOpenCodeLiveMCP(t *testing.T) {
	want := os.Getenv(ConformanceEnv)
	if want != "all" && !strings.Contains(want, runtime.OpenCode) {
		t.Skipf("set %s=opencode to run against the real opencode", ConformanceEnv)
	}
	bin := (&runner.Detector{}).Bin(runtime.OpenCode)
	if bin == "" {
		t.Skip("opencode is not installed")
	}
	stub, err := runtimetest.StartMCPStub(runtime.Secret(16), runtimetest.Whisper)
	if err != nil {
		t.Fatal(err)
	}
	defer stub.Close()
	spec := baseSpec(t, runtime.OpenCode, bin)
	spec.System, spec.MCPURL, spec.MCPSecret = runtimetest.System, stub.URL, stub.Token
	f, _ := runtime.Lookup(runtime.OpenCode)
	rt := f()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := rt.Start(ctx, spec); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer rt.Stop(context.Background())
	m, ok := rt.(interface {
		MCPStatus(context.Context) (map[string]string, error)
	})
	if !ok {
		t.Fatal("the opencode adapter has no MCPStatus")
	}
	// MCP servers connect in the background: wait for agora.
	var st map[string]string
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		if st, err = m.MCPStatus(ctx); err != nil {
			t.Fatalf("GET /mcp: %v", err)
		}
		if st["agora"] == "connected" {
			break
		}
	}
	t.Logf("GET /mcp: %v", st)
	if st["agora"] != "connected" {
		t.Errorf("agora is %q, want connected", st["agora"])
	}
	// The owner's servers are turned off by name in kolo's config (0186),
	// so OpenCode lists them as disabled: never started, no tools. Any
	// other status means one loaded.
	for name, s := range st {
		if name != "agora" && s != "disabled" {
			t.Errorf("MCP server %q is %s besides agora: the owner's OpenCode config leaked into kolo's server", name, s)
		}
	}
}
