package mcp_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	_ "image/jpeg"
	"net/http"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/mcp"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type bearer struct {
	secret string
	next   http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.secret)
	return b.next.RoundTrip(r)
}

func connect(t *testing.T, e *tu.Env, secret string) *sdk.ClientSession {
	t.Helper()
	cl := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	tr := &sdk.StreamableClientTransport{
		Endpoint:             e.URL + "/mcp",
		HTTPClient:           &http.Client{Transport: bearer{secret, http.DefaultTransport}},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}
	cs, err := cl.Connect(context.Background(), tr, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func toolNames(t *testing.T, cs *sdk.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, tl := range res.Tools {
		out = append(out, tl.Name)
	}
	slices.Sort(out)
	return out
}

func call(t *testing.T, cs *sdk.ClientSession, name string, args any) *sdk.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

func text(res *sdk.CallToolResult, i int) string {
	if i >= len(res.Content) {
		return ""
	}
	if tc, ok := res.Content[i].(*sdk.TextContent); ok {
		return tc.Text
	}
	return ""
}

func ok(t *testing.T, res *sdk.CallToolResult) string {
	t.Helper()
	if res.IsError {
		t.Fatalf("tool error: %s", text(res, 0))
	}
	return text(res, 0)
}

func TestMCPToolsFilteredByScope(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	_, ro := e.Key(alex, api.KeyRequest{Label: "ro", Preset: "read-only"})
	_, agent := e.AgentKey(alex, "agent")
	var all []string
	for _, s := range authz.AllScopes {
		all = append(all, string(s))
	}
	_, full := e.Key(alex, api.KeyRequest{Label: "full", Scopes: all})

	allowed := func(scopes []string) []string {
		var out []string
		for _, tl := range mcp.Tools() {
			if tl.Scope == "" || slices.Contains(scopes, tl.Scope) {
				out = append(out, tl.Name)
			}
		}
		slices.Sort(out)
		return out
	}
	got := toolNames(t, connect(t, e, ro))
	if want := allowed([]string{"rooms:read", "assets:read"}); !slices.Equal(got, want) {
		t.Fatalf("read-only tools %v, want %v", got, want)
	}
	for _, w := range []string{"post_message", "upload_asset", "create_task", "claim_task", "delete_asset", "ack", "create_room", "delete_room"} {
		if slices.Contains(got, w) {
			t.Errorf("read-only key sees %s", w)
		}
	}
	for _, r := range []string{"whoami", "list_rooms", "read_room", "get_asset", "search", "read_inbox"} {
		if !slices.Contains(got, r) {
			t.Errorf("read-only key misses %s", r)
		}
	}
	got = toolNames(t, connect(t, e, agent))
	if slices.Contains(got, "create_room") || slices.Contains(got, "delete_room") || slices.Contains(got, "update_room") || !slices.Contains(got, "post_message") {
		t.Fatalf("agent tools %v", got)
	}
	// Every tool but report_progress, which only a run token gets (0064).
	if got = toolNames(t, connect(t, e, full)); len(got) != len(mcp.Tools())-1 || slices.Contains(got, "report_progress") {
		t.Fatalf("full key sees %d of %d tools", len(got), len(mcp.Tools()))
	}
	// Instructions carry the safety guidance.
	cs := connect(t, e, ro)
	ins := cs.InitializeResult().Instructions
	if !strings.Contains(ins, "untrusted") || !strings.Contains(ins, "content_type") || !strings.Contains(ins, "whoami") {
		t.Fatalf("instructions %q", ins)
	}
}

func TestMCPAuth(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	init := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"x","version":"1"}}}`)
	h := http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json, text/event-stream"}}
	for _, auth := range []string{"", "Bearer agora_invalid", "Bearer agora_" + strings.Repeat("Z", 43)} {
		hh := h.Clone()
		if auth != "" {
			hh.Set("Authorization", auth)
		}
		r := e.Anon().DoHeader("POST", "/mcp", init, hh)
		if r.Status != http.StatusUnauthorized || r.Header.Get("WWW-Authenticate") == "" {
			t.Errorf("auth %q: %d %v", auth, r.Status, r.Header)
		}
	}
	// A browser session is not enough for MCP.
	r := e.As(alex).DoHeader("POST", "/mcp", init, h)
	if r.Status != http.StatusUnauthorized {
		t.Errorf("session on /mcp: %d", r.Status)
	}
	// A revoked key is refused at connect.
	id, secret := e.AgentKey(alex, "bot")
	connect(t, e, secret)
	e.As(alex).Do("DELETE", "/api/v1/keys/"+id, nil).Expect(t, http.StatusNoContent)
	cl := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	_, err := cl.Connect(context.Background(), &sdk.StreamableClientTransport{
		Endpoint: e.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer{secret, http.DefaultTransport}}, DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	if err == nil {
		t.Fatal("revoked key connected")
	}
}

func TestMCPTools(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.TeamRoom(alex, "General", blake)
	_, secret := e.AgentKey(alex, "fizz")
	cs := connect(t, e, secret)

	var me struct {
		Member store.Member `json:"member"`
		Key    struct {
			Label   string   `json:"label"`
			Mention string   `json:"mention"`
			Scopes  []string `json:"scopes"`
		} `json:"key"`
	}
	if err := json.Unmarshal([]byte(ok(t, call(t, cs, "whoami", map[string]any{}))), &me); err != nil {
		t.Fatal(err)
	}
	if me.Member.ID != alex.ID || me.Key.Mention != "@alex/fizz" || len(me.Key.Scopes) != 5 {
		t.Fatalf("whoami %+v", me)
	}

	// post_message, then read it back over REST: attributed to alex via fizz.
	var posted struct {
		Message store.Message `json:"message"`
	}
	json.Unmarshal([]byte(ok(t, call(t, cs, "post_message", map[string]any{"room": rm.Slug, "body": "hello from MCP @blake"}))), &posted)
	if posted.Message.Author.ID != alex.ID || posted.Message.Via == nil || posted.Message.Via.Label != "fizz" {
		t.Fatalf("posted %+v", posted.Message)
	}
	if got := e.As(blake).Inbox(); len(got) != 1 {
		t.Fatalf("mention from MCP not delivered: %+v", got)
	}
	// Reply in a thread.
	var reply struct {
		Message store.Message `json:"message"`
	}
	json.Unmarshal([]byte(ok(t, call(t, cs, "post_message", map[string]any{"room": rm.Slug, "body": "reply", "thread_id": posted.Message.ID}))), &reply)
	if reply.Message.ThreadID == nil || *reply.Message.ThreadID != posted.Message.ID {
		t.Fatalf("reply %+v", reply.Message)
	}
	// read_room sees the message.
	if body := ok(t, call(t, cs, "read_room", map[string]any{"room": rm.Slug})); !strings.Contains(body, "hello from MCP") {
		t.Fatalf("read_room %s", body)
	}
	// REST errors surface as tool errors with the status and code.
	res := call(t, cs, "post_message", map[string]any{"room": "nope", "body": "x"})
	if !res.IsError || !strings.Contains(text(res, 0), "404") {
		t.Fatalf("missing room: %+v", res)
	}
	res = call(t, cs, "post_message", map[string]any{"body": "x"})
	if !res.IsError || !strings.Contains(text(res, 0), "room") {
		t.Fatalf("missing arg: %s", text(res, 0))
	}

	// upload_asset as text, then get_asset returns it inline.
	var up struct {
		Asset store.Asset `json:"asset"`
	}
	json.Unmarshal([]byte(ok(t, call(t, cs, "upload_asset", map[string]any{"room": rm.Slug, "filename": "notes.md", "content_type": "text/markdown", "content": "# Notes\n\nfrom an agent"}))), &up)
	if up.Asset.Status != "ready" || up.Asset.Size != int64(len("# Notes\n\nfrom an agent")) || up.Asset.ContentType != "text/markdown" {
		t.Fatalf("text upload %+v", up.Asset)
	}
	res = call(t, cs, "get_asset", map[string]any{"asset_id": up.Asset.ID})
	ok(t, res)
	if len(res.Content) != 2 || text(res, 1) != "# Notes\n\nfrom an agent" {
		t.Fatalf("get_asset text: %d parts, %q", len(res.Content), text(res, 1))
	}
	// upload_asset as base64 image; get_asset returns ImageContent.
	png := tu.PNG(t, 300, 200)
	var img struct {
		Asset store.Asset `json:"asset"`
	}
	json.Unmarshal([]byte(ok(t, call(t, cs, "upload_asset", map[string]any{"room": rm.Slug, "filename": "chart.png", "content_type": "image/png", "content_base64": base64.StdEncoding.EncodeToString(png)}))), &img)
	if img.Asset.Kind != "image" || img.Asset.Size != int64(len(png)) {
		t.Fatalf("image upload %+v", img.Asset)
	}
	res = call(t, cs, "get_asset", map[string]any{"asset_id": img.Asset.ID})
	ok(t, res)
	var ic *sdk.ImageContent
	for _, c := range res.Content {
		if x, isImg := c.(*sdk.ImageContent); isImg {
			ic = x
		}
	}
	if ic == nil || ic.MIMEType != "image/jpeg" {
		t.Fatalf("get_asset image content: %+v", res.Content)
	}
	if _, format, err := image.DecodeConfig(bytes.NewReader(ic.Data)); err != nil || format != "jpeg" {
		t.Fatalf("image data: %v %s", err, format)
	}
	// Bad uploads are tool errors: lying about an image, bad base64, no type.
	res = call(t, cs, "upload_asset", map[string]any{"room": rm.Slug, "filename": "x.png", "content_type": "image/png", "content": "not an image"})
	if !res.IsError || !strings.Contains(text(res, 0), "422") {
		t.Fatalf("fake image: %s", text(res, 0))
	}
	res = call(t, cs, "upload_asset", map[string]any{"room": rm.Slug, "filename": "x.bin", "content_type": "application/octet-stream", "content_base64": "!!!"})
	if !res.IsError {
		t.Fatal("bad base64 accepted")
	}
	res = call(t, cs, "upload_asset", map[string]any{"room": rm.Slug, "filename": "x.txt", "content": "x"})
	if !res.IsError || !strings.Contains(text(res, 0), "content_type") {
		t.Fatalf("missing content_type: %s", text(res, 0))
	}
	// Non-text files come back as metadata only.
	var zip struct {
		Asset store.Asset `json:"asset"`
	}
	json.Unmarshal([]byte(ok(t, call(t, cs, "upload_asset", map[string]any{"room": rm.Slug, "filename": "a.zip", "content_type": "application/zip", "content_base64": base64.StdEncoding.EncodeToString([]byte("PK\x03\x04zz"))}))), &zip)
	if res := call(t, cs, "get_asset", map[string]any{"asset_id": zip.Asset.ID}); len(res.Content) != 1 {
		t.Fatalf("zip get_asset returned %d parts", len(res.Content))
	}
	// fetch_file over the remote endpoint cannot write to the caller's disk:
	// it checks access and says where to download the file (0041).
	if s := ok(t, call(t, cs, "fetch_file", map[string]any{"asset_id": zip.Asset.ID})); !strings.Contains(s, `"download_path": "/api/v1/assets/`+zip.Asset.ID+`/content"`) ||
		!strings.Contains(s, `"saved": false`) || !strings.Contains(s, "kolo download "+zip.Asset.ID) {
		t.Fatalf("fetch_file %s", s)
	}
	elsewhere := e.Room(blake, "Elsewhere")
	hidden := e.As(blake).Upload(elsewhere.Slug, "plans.txt", "text/plain", []byte("private"))
	if res := call(t, cs, "fetch_file", map[string]any{"asset_id": hidden.ID}); !res.IsError {
		t.Fatalf("fetch_file outside the key's rooms: %s", text(res, 0))
	}
	// Attach the uploaded file to a message.
	ok(t, call(t, cs, "post_message", map[string]any{"room": rm.Slug, "body": "see file", "attachments": []string{up.Asset.ID}}))

	// Tasks: create, claim, conflict surfaces as a tool error.
	var task struct {
		Task store.Task `json:"task"`
	}
	json.Unmarshal([]byte(ok(t, call(t, cs, "create_task", map[string]any{"room": rm.Slug, "title": "Investigate"}))), &task)
	if task.Task.ID == "" {
		t.Fatal("create_task returned no task")
	}
	_, bs := e.AgentKey(blake, "other")
	bcs := connect(t, e, bs)
	ok(t, call(t, bcs, "claim_task", map[string]any{"task_id": task.Task.ID}))
	res = call(t, cs, "claim_task", map[string]any{"task_id": task.Task.ID})
	if !res.IsError || !strings.Contains(text(res, 0), "409") || !strings.Contains(text(res, 0), "already_claimed") {
		t.Fatalf("claim conflict: %+v %s", res.IsError, text(res, 0))
	}
	ok(t, call(t, bcs, "update_task", map[string]any{"task_id": task.Task.ID, "status": "done", "note": "fixed"}))

	// Inbox and ack.
	e.As(alex).Post(rm.Slug, "@alex/fizz ping")
	var inbox struct {
		Items []store.InboxItem `json:"items"`
	}
	json.Unmarshal([]byte(ok(t, call(t, cs, "read_inbox", map[string]any{}))), &inbox)
	if len(inbox.Items) != 1 {
		t.Fatalf("inbox %+v", inbox.Items)
	}
	ok(t, call(t, cs, "ack", map[string]any{"id": inbox.Items[0].ID}))
	json.Unmarshal([]byte(ok(t, call(t, cs, "read_inbox", map[string]any{}))), &inbox)
	if len(inbox.Items) != 0 {
		t.Fatalf("after ack %+v", inbox.Items)
	}
	// Search and lists.
	if s := ok(t, call(t, cs, "search", map[string]any{"query": "hello"})); !strings.Contains(s, posted.Message.ID) {
		t.Fatalf("search %s", s)
	}
	if s := ok(t, call(t, cs, "list_assets", map[string]any{"room": rm.Slug})); !strings.Contains(s, up.Asset.ID) {
		t.Fatalf("list_assets %s", s)
	}
	if s := ok(t, call(t, cs, "list_tasks", map[string]any{"status": "done"})); !strings.Contains(s, task.Task.ID) {
		t.Fatalf("list_tasks %s", s)
	}
	// What agents are doing (0038).
	if s := ok(t, call(t, cs, "list_agent_activity", map[string]any{})); !strings.Contains(s, `"counts"`) || !strings.Contains(s, `"runners"`) {
		t.Fatalf("list_agent_activity %s", s)
	}
	// What runs cost (0097).
	if s := ok(t, call(t, cs, "get_usage", map[string]any{"period": "30d", "group_by": "agent", "fresh": true})); !strings.Contains(s, `"usage"`) ||
		!strings.Contains(s, `"group_by": "agent"`) || !strings.Contains(s, `"cost_api_equivalent_usd"`) {
		t.Fatalf("get_usage %s", s)
	}
	if s := call(t, cs, "get_usage", map[string]any{"group_by": "colour"}); !s.IsError {
		t.Fatal("get_usage with a bad group_by did not fail")
	}
	// Tasks belong to teams.
	if s := ok(t, call(t, cs, "list_teams", map[string]any{})); !strings.Contains(s, *rm.Team) {
		t.Fatalf("list_teams %s", s)
	}
	if s := ok(t, call(t, cs, "list_tasks", map[string]any{"team": *rm.Team})); !strings.Contains(s, task.Task.ID) {
		t.Fatalf("list_tasks by team %s", s)
	}
	// The quick filter on title and number (0044).
	if s := ok(t, call(t, cs, "list_tasks", map[string]any{"query": task.Task.ID[:8]})); !strings.Contains(s, task.Task.ID) {
		t.Fatalf("list_tasks by query %s", s)
	}
	if s := ok(t, call(t, cs, "list_tasks", map[string]any{"query": "no-such-title-words"})); strings.Contains(s, task.Task.ID) {
		t.Fatalf("list_tasks query matched %s", s)
	}
	if s := ok(t, call(t, cs, "create_task", map[string]any{"team": *rm.Team, "title": "By team"})); !strings.Contains(s, `"team": "`+*rm.Team+`"`) {
		t.Fatalf("create_task by team %s", s)
	}
	if res := call(t, cs, "create_task", map[string]any{"title": "Nowhere"}); !res.IsError {
		t.Fatal("create_task without team or room accepted")
	}
	// Moving tasks to another team (0021): one, then the rest.
	ops := e.TeamRoom(alex, "Ops")
	if s := ok(t, call(t, cs, "move_task", map[string]any{"task_id": task.Task.ID, "team": *ops.Team})); !strings.Contains(s, `"team": "`+*ops.Team+`"`) || !strings.Contains(s, `"room": "`+ops.Slug+`"`) {
		t.Fatalf("move_task %s", s)
	}
	if res := call(t, cs, "move_task", map[string]any{"task_id": task.Task.ID}); !res.IsError {
		t.Fatal("move_task without team or room accepted")
	}
	if s := ok(t, call(t, cs, "move_tasks", map[string]any{"from": *rm.Team, "team": *ops.Team, "status": "open"})); !strings.Contains(s, "By team") || !strings.Contains(s, `"skipped": []`) {
		t.Fatalf("move_tasks %s", s)
	}
	// Work rooms and status notes (0023): open one for the task (a key
	// with rooms:create), note where it stands, move it back by room.
	_, wsec := e.Key(alex, api.KeyRequest{Label: "lead", Scopes: []string{"rooms:read", "rooms:create", "messages:write", "tasks:write"}})
	wcs := connect(t, e, wsec)
	if s := ok(t, call(t, wcs, "open_work_room", map[string]any{"team": *ops.Team, "name": "Ops batch", "tasks": []string{task.Task.ID}})); !strings.Contains(s, `"opened_by": "alex"`) ||
		!strings.Contains(s, `"room": "ops-batch"`) {
		t.Fatalf("open_work_room %s", s)
	}
	if res := call(t, wcs, "open_work_room", map[string]any{"team": *ops.Team}); !res.IsError {
		t.Fatal("open_work_room without a name accepted")
	}
	if s := ok(t, call(t, cs, "update_task", map[string]any{"task_id": task.Task.ID, "status_note": "Half done; tests next."})); !strings.Contains(s, `"status_note": "Half done; tests next."`) {
		t.Fatalf("update_task status_note %s", s)
	}
	if s := ok(t, call(t, wcs, "move_task", map[string]any{"task_id": task.Task.ID, "room": ops.Slug})); !strings.Contains(s, `"room": "`+ops.Slug+`"`) {
		t.Fatalf("move_task by room %s", s)
	}
	// Edit, delete.
	ok(t, call(t, cs, "edit_message", map[string]any{"message_id": posted.Message.ID, "body": "edited"}))
	ok(t, call(t, cs, "delete_asset", map[string]any{"asset_id": zip.Asset.ID}))
	ok(t, call(t, cs, "delete_message", map[string]any{"message_id": reply.Message.ID}))
	// A tool the key's scopes exclude is not callable.
	res2, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "delete_room", Arguments: map[string]any{"room": rm.Slug, "confirm": rm.Slug}})
	if err == nil && !res2.IsError {
		t.Fatal("delete_room callable without rooms:delete")
	}
	// Retiring a room (0024): the room's owner needs rooms:manage.
	if res := call(t, cs, "retire_room", map[string]any{"room": "ops-batch"}); !res.IsError || !strings.Contains(res.Content[0].(*sdk.TextContent).Text, "rooms:manage") {
		t.Fatalf("retire_room without rooms:manage: %+v", res)
	}
	_, osec := e.Key(alex, api.KeyRequest{Label: "owner", Scopes: []string{"rooms:read", "rooms:manage"}})
	ocs := connect(t, e, osec)
	if s := ok(t, call(t, ocs, "retire_room", map[string]any{"room": "ops-batch"})); !strings.Contains(s, `"retired_at"`) || !strings.Contains(s, `"retired_by": "alex"`) {
		t.Fatalf("retire_room %s", s)
	}
	if res := call(t, cs, "post_message", map[string]any{"room": "ops-batch", "body": "hi"}); !res.IsError || !strings.Contains(res.Content[0].(*sdk.TextContent).Text, "room_retired") {
		t.Fatal("posted in a retired room")
	}
	if s := ok(t, call(t, ocs, "unretire_room", map[string]any{"room": "ops-batch"})); strings.Contains(s, `"retired_at"`) {
		t.Fatalf("unretire_room %s", s)
	}
	// Deleting a room (0032): scheduled, listed, cancelled; now deletes at once.
	_, dsec := e.Key(alex, api.KeyRequest{Label: "deleter", Scopes: []string{"rooms:read", "rooms:delete"}})
	dcs := connect(t, e, dsec)
	if s := ok(t, call(t, dcs, "delete_room", map[string]any{"room": "ops-batch", "confirm": "ops-batch"})); !strings.Contains(s, `"delete_at"`) || !strings.Contains(s, `"pending_delete"`) {
		t.Fatalf("delete_room %s", s)
	}
	if s := ok(t, call(t, dcs, "list_pending_deletions", map[string]any{})); !strings.Contains(s, `"slug": "ops-batch"`) {
		t.Fatalf("list_pending_deletions %s", s)
	}
	if s := ok(t, call(t, dcs, "restore_room", map[string]any{"room": "ops-batch"})); !strings.Contains(s, `"slug": "ops-batch"`) {
		t.Fatalf("restore_room %s", s)
	}
	if s := ok(t, call(t, dcs, "delete_room", map[string]any{"room": "ops-batch", "confirm": "ops-batch", "now": true})); !strings.Contains(s, `"deleting"`) || strings.Contains(s, `"delete_at"`) {
		t.Fatalf("delete_room now %s", s)
	}
}

// Behind a reverse proxy Agora listens on loopback but every request carries
// the public Host. MCP must still answer.
func TestMCPBehindProxyHost(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	_, secret := e.AgentKey(alex, "bot")
	init := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"x","version":"1"}}}`)
	req, _ := http.NewRequest("POST", e.URL+"/mcp", bytes.NewReader(init))
	req.Host = "agora.example.com"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+secret)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("initialize with a public Host: %d", res.StatusCode)
	}
}

// runToken wakes agent with a message from poster and claims the run,
// returning its run token and id.
func runToken(t *testing.T, runner, poster *tu.Client, room, agent string) (token, runID string) {
	t.Helper()
	poster.Post(room, "@"+agent+" please change my send key")
	var c struct {
		Run struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		} `json:"run"`
	}
	runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c)
	return c.Run.Token, c.Run.ID
}

func TestMCPPrefsTools(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Studio", blake)
	b := e.As(brennan)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "elliot", "runtime": "claude", "mention_policy": "room",
		"scopes": []string{"rooms:read", "messages:write", "prefs:write"}}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)

	tok, runID := runToken(t, runner, b, rm.Slug, "elliot")
	cs := connect(t, e, tok)
	names := toolNames(t, cs)
	if !slices.Contains(names, "get_prefs") || !slices.Contains(names, "set_prefs") {
		t.Fatalf("tools %v", names)
	}
	if got := ok(t, call(t, cs, "get_prefs", map[string]any{})); !strings.Contains(got, `"handle": "brennan"`) || !strings.Contains(got, "send_key_touch") {
		t.Fatalf("get_prefs %s", got)
	}
	res := call(t, cs, "set_prefs", map[string]any{"settings": map[string]string{"send_key": "space"}})
	if !res.IsError || !strings.Contains(text(res, 0), "mod|enter|shift|alt") {
		t.Fatalf("bad value %+v %s", res, text(res, 0))
	}
	if got := ok(t, call(t, cs, "set_prefs", map[string]any{"settings": map[string]string{"send_key": "enter"}})); !strings.Contains(got, `"to": "enter"`) {
		t.Fatalf("set_prefs %s", got)
	}
	var p struct {
		Prefs store.Prefs `json:"prefs"`
	}
	b.Do("GET", "/api/v1/me/prefs", nil).Expect(t, http.StatusOK).JSON(t, &p)
	if p.Prefs.SendKey != "enter" {
		t.Fatalf("owner prefs %+v", p.Prefs)
	}
	runner.Do("POST", "/api/v1/runner/runs/"+runID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)

	// Blake's request: the tool reports the refusal.
	tok, _ = runToken(t, runner, e.As(blake), rm.Slug, "elliot")
	res = call(t, connect(t, e, tok), "set_prefs", map[string]any{"settings": map[string]string{"send_key": "alt"}})
	if !res.IsError || !strings.Contains(text(res, 0), "not_from_owner") {
		t.Fatalf("someone else's run %+v %s", res, text(res, 0))
	}
	b.Do("GET", "/api/v1/me/prefs", nil).Expect(t, http.StatusOK).JSON(t, &p)
	if p.Prefs.SendKey != "enter" {
		t.Fatalf("owner prefs changed by blake's request: %+v", p.Prefs)
	}
}
