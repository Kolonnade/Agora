package mcp_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/mcp"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// header adds fixed headers to every request.
type header struct {
	h    http.Header
	next http.RoundTripper
}

func (x header) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range x.h {
		r.Header[k] = v
	}
	return x.next.RoundTrip(r)
}

func connectPublic(t *testing.T, e *tu.Env, h http.Header) (*sdk.ClientSession, error) {
	t.Helper()
	cl := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	tr := &sdk.StreamableClientTransport{
		Endpoint:             e.URL + "/mcp/public",
		HTTPClient:           &http.Client{Transport: header{h, http.DefaultTransport}},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}
	cs, err := cl.Connect(context.Background(), tr, nil)
	if err == nil {
		t.Cleanup(func() { cs.Close() })
	}
	return cs, err
}

func publicRooms(t *testing.T, e *tu.Env) (open, secret store.Room, openMsg, secretMsg store.Message) {
	t.Helper()
	alex := e.Member("alex")
	open = e.Room(alex, "open-house")
	secret = e.Room(alex, "back-office")
	a := e.As(alex)
	openMsg = a.Post(open.Slug, "The launch is on Friday")
	secretMsg = a.Post(secret.Slug, "The secret launch password is hunter2")
	a.Do("PUT", "/api/v1/rooms/"+open.Slug+"/public", nil).Expect(t, http.StatusOK)
	return
}

func TestPublicMCP(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{PublicRatePerMinute: 100000})
	open, secret, openMsg, secretMsg := publicRooms(t, e)

	cs, err := connectPublic(t, e, nil)
	if err != nil {
		t.Fatalf("connect with no credentials: %v", err)
	}
	want := []string{}
	for _, tl := range mcp.PublicTools() {
		want = append(want, tl.Name)
	}
	slices.Sort(want)
	got := toolNames(t, cs)
	if !slices.Equal(got, want) {
		t.Fatalf("public tools %v, want %v", got, want)
	}
	// Only read-only tools, and none of the authenticated ones.
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range res.Tools {
		if tl.Annotations == nil || !tl.Annotations.ReadOnlyHint {
			t.Errorf("%s is not marked read-only", tl.Name)
		}
	}
	for _, tl := range mcp.Tools() {
		if slices.Contains(got, tl.Name) {
			t.Errorf("public MCP has authenticated tool %s", tl.Name)
		}
	}
	if ins := cs.InitializeResult().Instructions; !strings.Contains(ins, "untrusted") || !strings.Contains(ins, "read-only") {
		t.Fatalf("instructions %q", ins)
	}

	info := ok(t, call(t, cs, "agora_info", map[string]any{}))
	if !strings.Contains(info, "/mcp/public") || !strings.Contains(info, `"public_rooms": 1`) {
		t.Fatalf("agora_info %s", info)
	}
	rooms := ok(t, call(t, cs, "list_public_rooms", map[string]any{}))
	if !strings.Contains(rooms, open.Slug) || strings.Contains(rooms, secret.Slug) {
		t.Fatalf("list_public_rooms %s", rooms)
	}
	msgs := ok(t, call(t, cs, "read_public_room", map[string]any{"room": open.Slug}))
	if !strings.Contains(msgs, "launch is on Friday") || strings.Contains(msgs, "hunter2") {
		t.Fatalf("read_public_room %s", msgs)
	}
	ok(t, call(t, cs, "get_public_thread", map[string]any{"message_id": openMsg.ID}))
	ok(t, call(t, cs, "list_public_pins", map[string]any{"room": open.Slug}))
	ok(t, call(t, cs, "list_public_files", map[string]any{"room": open.Slug}))
	found := ok(t, call(t, cs, "search_public", map[string]any{"query": "launch"}))
	if !strings.Contains(found, open.Slug) || strings.Contains(found, "hunter2") || strings.Contains(found, secret.Slug) {
		t.Fatalf("search_public %s", found)
	}

	// Private things are the same error as missing ones.
	for _, c := range [][2]map[string]any{
		{{"room": secret.Slug}, {"room": "no-such-room"}},
	} {
		a, b := call(t, cs, "read_public_room", c[0]), call(t, cs, "read_public_room", c[1])
		if !a.IsError || !b.IsError || text(a, 0) != text(b, 0) {
			t.Errorf("read_public_room private %q vs missing %q", text(a, 0), text(b, 0))
		}
	}
	a := call(t, cs, "get_public_thread", map[string]any{"message_id": secretMsg.ID})
	b := call(t, cs, "get_public_thread", map[string]any{"message_id": "00000000-0000-4000-8000-000000000000"})
	if !a.IsError || text(a, 0) != text(b, 0) {
		t.Errorf("get_public_thread private %q vs missing %q", text(a, 0), text(b, 0))
	}

	// A key sent to the public MCP is ignored: the same tools, the same
	// answers.
	_, alexKey := e.AgentKey(e.Member("alex"), "alexbot")
	cs2, err := connectPublic(t, e, http.Header{"Authorization": {"Bearer " + alexKey}})
	if err != nil {
		t.Fatal(err)
	}
	if got2 := toolNames(t, cs2); !slices.Equal(got2, want) {
		t.Fatalf("with a key: %v", got2)
	}
	if r := call(t, cs2, "read_public_room", map[string]any{"room": secret.Slug}); !r.IsError {
		t.Fatalf("a key opened a private room through the public MCP: %s", text(r, 0))
	}

	// The authenticated MCP still needs a key.
	resp, err := http.Post(e.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("/mcp without a key: %d", resp.StatusCode)
	}
}

// TestPublicMCPOverHTTPS is kolo mcp --public's path: the public tools
// served locally, each call going to the server's /api/v1/public over HTTP
// with no credentials.
func TestPublicMCPOverHTTPS(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{PublicRatePerMinute: 100000})
	open, secret, _, _ := publicRooms(t, e)
	srv := mcp.BuildPublic(mcp.HTTPCaller{BaseURL: e.URL}, "test", nil)
	st, ct := sdk.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	rooms := ok(t, call(t, cs, "list_public_rooms", map[string]any{}))
	if !strings.Contains(rooms, open.Slug) || strings.Contains(rooms, secret.Slug) {
		t.Fatalf("list_public_rooms %s", rooms)
	}
	if r := call(t, cs, "read_public_room", map[string]any{"room": secret.Slug}); !r.IsError || !strings.Contains(text(r, 0), "404") {
		t.Fatalf("private room: %s", text(r, 0))
	}
}

// TestReadToolsAnnotated: the authenticated MCP marks its reading tools
// readOnlyHint (harnesses such as Codex then run them without asking) and
// never a tool that changes something.
func TestReadToolsAnnotated(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	var all []string
	for _, s := range authz.AllScopes {
		all = append(all, string(s))
	}
	_, full := e.Key(alex, api.KeyRequest{Label: "full", Scopes: all})
	res, err := connect(t, e, full).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ro := map[string]bool{}
	for _, tl := range res.Tools {
		ro[tl.Name] = tl.Annotations != nil && tl.Annotations.ReadOnlyHint
	}
	for _, name := range []string{"whoami", "list_rooms", "read_room", "get_thread", "read_inbox", "list_tasks", "get_asset", "search", "list_agents", "get_prefs"} {
		if v, ok := ro[name]; !ok || !v {
			t.Errorf("%s not marked read-only", name)
		}
	}
	for _, name := range []string{"post_message", "ack", "claim_task", "delete_room", "fetch_file", "upload_asset", "set_prefs", "create_agent", "retire_room", "pin"} {
		if ro[name] {
			t.Errorf("%s marked read-only", name)
		}
	}
}

func TestPublicMCPRateLimit(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{PublicRatePerMinute: 4})
	publicRooms(t, e)
	from := http.Header{"X-Forwarded-For": {"203.0.113.50"}}
	cs, err := connectPublic(t, e, from)
	if err != nil {
		t.Fatal(err)
	}
	// initialize and initialized were two requests; the rest go to calls.
	limited := false
	for i := 0; i < 6; i++ {
		_, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "list_public_rooms", Arguments: map[string]any{}})
		if err != nil {
			if !strings.Contains(err.Error(), "429") && !strings.Contains(strings.ToLower(err.Error()), "too many") {
				t.Fatalf("call %d: %v", i, err)
			}
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("public MCP never rate limited")
	}
	// Another address is not.
	if _, err := connectPublic(t, e, http.Header{"X-Forwarded-For": {"198.51.100.60"}}); err != nil {
		t.Fatalf("other address: %v", err)
	}
}

func TestEveryToolClassified(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	var all []string
	for _, s := range authz.AllScopes {
		all = append(all, string(s))
	}
	_, full := e.Key(alex, api.KeyRequest{Label: "full", Scopes: all})
	res, err := connect(t, e, full).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var missing []string
	for _, tl := range res.Tools {
		switch {
		case mcp.ReadOnlyTools[tl.Name] && mcp.WriteTools[tl.Name]:
			t.Errorf("%s is in both readOnlyTools and writeTools", tl.Name)
		case !mcp.ReadOnlyTools[tl.Name] && !mcp.WriteTools[tl.Name]:
			missing = append(missing, tl.Name)
		}
	}
	if len(missing) > 0 {
		t.Errorf("tools in neither readOnlyTools nor writeTools (internal/mcp/annotations.go): %q", missing)
	}
}

// A JSON-RPC batch would be many calls for one of the address's requests,
// so it is refused, and so is a request over the size limit (0222).
func TestPublicMCPNoBatch(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(mcp.NewPublic(countingAPI{&calls}, "test").Handler())
	defer srv.Close()
	post := func(body string) int {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	call := `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"search_public","arguments":{"query":"hello"}}}`
	var many []string
	for i := range 20 {
		many = append(many, fmt.Sprintf(call, i+1))
	}
	for _, b := range []string{"[" + strings.Join(many, ",") + "]", " \n[" + many[0] + "]"} {
		if st := post(b); st != http.StatusBadRequest {
			t.Errorf("a batch answered %d, want 400", st)
		}
	}
	if st := post(`{"jsonrpc":"2.0","id":1,"method":"` + strings.Repeat("x", mcp.MaxPublicBody) + `"}`); st != http.StatusRequestEntityTooLarge {
		t.Errorf("an oversized request answered %d, want 413", st)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("refused requests made %d API calls", n)
	}
	if st := post(many[0]); st != http.StatusOK || calls.Load() != 1 {
		t.Errorf("one message: %d with %d API calls", st, calls.Load())
	}
}

// countingAPI is a public API that only counts its calls.
type countingAPI struct{ calls *atomic.Int64 }

func (a countingAPI) PublicHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		a.calls.Add(1)
		_, _ = w.Write([]byte("{}"))
	})
}
func (countingAPI) ClientAddr(*http.Request) string { return "test" }
func (countingAPI) AllowPublic(string) bool         { return true }
