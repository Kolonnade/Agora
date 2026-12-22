package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Karyatid/cli"
)

// mcpPost sends one JSON-RPC request to a live endpoint with bearer.
func mcpPost(t *testing.T, url, bearer, method string, params any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "method": method, "params": params})
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func whoamiCall(t *testing.T, m *liveMCP, bearer string) (int, map[string]any) {
	return mcpPost(t, m.URL, bearer, "tools/call", map[string]any{"name": "whoami", "arguments": map[string]any{}})
}

// TestLiveMCPEndpoint (0173): a live process's endpoint takes only its own
// secret, refuses tool calls between turns (the handshake and listings
// still work), serves each call with the run bound now (its token), and
// stops serving a run whose lease has ended.
func TestLiveMCPEndpoint(t *testing.T) {
	s := newSetup(t, cli.Claude, "")
	const tokB = "agora_RunTokenBBBBBBBBBBBBBB"
	s.f.tokens = []string{tokB}
	s.f.extra = func(w http.ResponseWriter, r *http.Request, body map[string]any) bool {
		if r.Header.Get("Authorization") == "Bearer "+tokB && r.URL.Path == "/api/v1/me" {
			writeJSON(w, 200, map[string]any{"member": map[string]any{"handle": "elliot"},
				"key": map[string]any{"label": "run-b", "scopes": []string{"rooms:read", "messages:write"}}})
			return true
		}
		return false
	}
	m, err := startLiveMCP()
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ctx := context.Background()

	// Before any turn: nothing at all is served, not even a listing.
	if code, out := whoamiCall(t, m, m.secret); code != 200 || !strings.Contains(jsonString(out), errNoTurn) {
		t.Errorf("a call before any turn: %d %v", code, out)
	}

	runA := sampleRun()
	runA.ID = "run-a"
	srvA, upA, err := s.r.buildMCP(ctx, runA, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.Bind(newBinding(runA, ctx, srvA, upA))
	if code, _ := whoamiCall(t, m, runA.Token); code != http.StatusUnauthorized {
		t.Errorf("the run token itself must not open the process's endpoint: %d", code)
	}
	if code, out := whoamiCall(t, m, m.secret); code != 200 || out["error"] != nil {
		t.Fatalf("call during run A's turn: %d %v", code, out)
	}
	if got := s.f.lastAuth("/api/v1/me"); got != "Bearer "+runA.Token {
		t.Errorf("run A's call reached Agora with %q", got)
	}

	// Between turns: calls refused, the handshake and listings answered.
	m.Unbind(runA)
	if code, out := whoamiCall(t, m, m.secret); code != 200 || !strings.Contains(jsonString(out), errNoTurn) {
		t.Errorf("a call between turns: %d %v", code, out)
	}
	if m.Refused() != 2 {
		t.Errorf("refused %d calls, want 2", m.Refused())
	}
	if code, out := mcpPost(t, m.URL, m.secret, "tools/list", map[string]any{}); code != 200 || !strings.Contains(jsonString(out), "whoami") {
		t.Errorf("tools/list between turns: %d %v", code, out)
	}
	if code, out := mcpPost(t, m.URL, m.secret, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "t", "version": "0"}}); code != 200 || out["error"] != nil {
		t.Errorf("initialize between turns: %d %v", code, out)
	}

	// Run B's turn: its own token.
	runB := sampleRun()
	runB.ID, runB.Token = "run-b", tokB
	lease, endLease := context.WithCancel(ctx)
	srvB, upB, err := s.r.buildMCP(ctx, runB, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.Bind(newBinding(runB, lease, srvB, upB))
	if m.Bound() != runB {
		t.Error("run B is not bound")
	}
	if code, out := whoamiCall(t, m, m.secret); code != 200 || out["error"] != nil {
		t.Fatalf("call during run B's turn: %d %v", code, out)
	}
	if got := s.f.lastAuth("/api/v1/me"); got != "Bearer "+tokB {
		t.Errorf("run B's call reached Agora with %q", got)
	}
	// Its lease ends (cancelled, lost): calls are refused at once.
	endLease()
	if code, out := whoamiCall(t, m, m.secret); code != 200 || !strings.Contains(jsonString(out), errNoTurn) {
		t.Errorf("a call after run B's lease ended: %d %v", code, out)
	}
}

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (f *fake) lastAuth(path string) string {
	rs := f.requests()
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i].Path == path {
			return rs[i].Auth
		}
	}
	return ""
}
