package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Kolonnade/Karyatid/confine"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// liveMCP is a live process's stable local MCP endpoint (0173). The
// process gets its URL and a per-process secret when it starts; the run
// token never enters it. Each turn kolo binds the endpoint to that turn's
// run: its tool server (Agora's tools with the run token, fetch_file, the
// broker, the connected servers that run may use) and its lease. A call
// is served by the run bound now, so it is checked against who woke that
// run. Between turns, and once a turn's lease has ended, tool calls are
// refused; only the MCP handshake and listings are answered (a CLI
// connects to its MCP servers when it starts, and may list tools again),
// from the last turn's server.
type liveMCP struct {
	URL    string
	secret string
	port   int
	srv    *http.Server

	mu   sync.Mutex
	cur  *mcpBinding // the turn's run; nil between turns
	last *mcpBinding // the latest run bound, for the handshake and listings
	// refused counts tool calls refused between turns (tests, logs).
	refused int
}

// mcpBinding is one turn's run on a live endpoint.
type mcpBinding struct {
	run      *Run
	lease    context.Context // the run's context: done, the binding is void
	h        http.Handler
	upstream []*sdk.ClientSession
}

// errNoTurn is the answer to a tool call between turns.
const errNoTurn = "kolo: no run of this agent is in progress, so tool calls are refused between turns"

// liveSecret is a random per-process bearer.
func liveSecret() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return "kolo_live_" + hex.EncodeToString(b)
}

// startLiveMCP listens on 127.0.0.1 for one live process.
func startLiveMCP() (*liveMCP, error) {
	ln, err := confine.ListenRun()
	if err != nil {
		return nil, err
	}
	m := &liveMCP{secret: liveSecret(), port: confine.Port(ln)}
	m.URL = "http://" + ln.Addr().String() + "/mcp"
	m.srv = &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(m.serve)}
	go func() { _ = m.srv.Serve(ln) }()
	return m, nil
}

// Close stops the endpoint and closes the bound runs' upstream sessions.
func (m *liveMCP) Close() {
	if m == nil {
		return
	}
	_ = m.srv.Close()
	m.mu.Lock()
	cur, last := m.cur, m.last
	m.cur, m.last = nil, nil
	m.mu.Unlock()
	cur.close()
	if last != cur {
		last.close()
	}
}

func (b *mcpBinding) close() {
	if b == nil {
		return
	}
	for _, cs := range b.upstream {
		_ = cs.Close()
	}
	b.upstream = nil
}

// newBinding makes a run's binding from its tool server.
func newBinding(run *Run, lease context.Context, srv *sdk.Server, upstream []*sdk.ClientSession) *mcpBinding {
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv },
		&sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return &mcpBinding{run: run, lease: lease, h: h, upstream: upstream}
}

// Bind makes b the turn's run.
func (m *liveMCP) Bind(b *mcpBinding) {
	m.mu.Lock()
	old := m.last
	m.cur, m.last = b, b
	m.mu.Unlock()
	if old != nil && old != b {
		old.close()
	}
}

// Unbind ends run's turn on the endpoint (if it is the one bound): tool
// calls are refused until the next Bind.
func (m *liveMCP) Unbind(run *Run) {
	m.mu.Lock()
	var b *mcpBinding
	if m.cur != nil && m.cur.run == run {
		b, m.cur = m.cur, nil
	}
	m.mu.Unlock()
	// The connected servers' sessions are the run's: close them now (the
	// binding stays for listings only).
	b.close()
}

// Bound is the run bound now (nil between turns).
func (m *liveMCP) Bound() *Run {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cur == nil {
		return nil
	}
	return m.cur.run
}

// Refused is how many tool calls were refused between turns.
func (m *liveMCP) Refused() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.refused
}

// liveSafe are the MCP methods answered between turns: the handshake and
// listings, never a call.
func liveSafe(method string) bool {
	switch method {
	case "initialize", "ping", "tools/list", "resources/list", "resources/templates/list", "prompts/list":
		return true
	}
	return strings.HasPrefix(method, "notifications/")
}

// rpcMessage is what the endpoint reads of a JSON-RPC message.
type rpcMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method"`
}

func (m *liveMCP) serve(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path != "/mcp" {
		http.NotFound(w, req)
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.Header.Get("Authorization")), []byte("Bearer "+m.secret)) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="agora-live"`)
		http.Error(w, "this process's secret is required", http.StatusUnauthorized)
		return
	}
	var body []byte
	if req.Body != nil {
		b, err := io.ReadAll(io.LimitReader(req.Body, 16<<20))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		body = b
		req.Body = io.NopCloser(bytes.NewReader(b))
	}
	msgs := rpcMessages(body)
	m.mu.Lock()
	b, last := m.cur, m.last
	if b != nil && b.lease != nil && b.lease.Err() != nil {
		b = nil // the run's lease ended: its turn is over for the endpoint
	}
	safe := true
	for _, x := range msgs {
		if !liveSafe(x.Method) {
			safe = false
		}
	}
	if b == nil && !safe && req.Method == http.MethodPost {
		m.refused++
	}
	m.mu.Unlock()
	switch {
	case b != nil:
		b.h.ServeHTTP(w, req)
	case req.Method != http.MethodPost || safe:
		if last == nil {
			http.Error(w, errNoTurn, http.StatusServiceUnavailable)
			return
		}
		last.h.ServeHTTP(w, req)
	default:
		refuseRPC(w, msgs)
	}
}

// rpcMessages parses a JSON-RPC message or batch (nil when it isn't one).
func rpcMessages(body []byte) []rpcMessage {
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return nil
	}
	if body[0] == '[' {
		var out []rpcMessage
		if json.Unmarshal(body, &out) != nil {
			return []rpcMessage{{Method: "?"}}
		}
		return out
	}
	var one rpcMessage
	if json.Unmarshal(body, &one) != nil {
		return []rpcMessage{{Method: "?"}}
	}
	return []rpcMessage{one}
}

// refuseRPC answers each request in msgs with a JSON-RPC error.
func refuseRPC(w http.ResponseWriter, msgs []rpcMessage) {
	var out []map[string]any
	for _, x := range msgs {
		if len(x.ID) == 0 {
			continue // a notification gets no answer
		}
		out = append(out, map[string]any{"jsonrpc": "2.0", "id": x.ID,
			"error": map[string]any{"code": -32001, "message": errNoTurn}})
	}
	w.Header().Set("Content-Type", "application/json")
	switch len(out) {
	case 0:
		w.WriteHeader(http.StatusAccepted)
	case 1:
		_ = json.NewEncoder(w).Encode(out[0])
	default:
		_ = json.NewEncoder(w).Encode(out)
	}
}

var errLiveExited = errors.New("the live runtime exited")
