package discovery_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/discovery"
	"github.com/Kolonnade/Agora/internal/mcp"
)

func handler() *discovery.Handler {
	h := &discovery.Handler{BaseURL: "https://agora.example"}
	for _, r := range api.Routes {
		h.Routes = append(h.Routes, discovery.Route{Method: r.Method, Path: r.Path, Scope: string(r.Scope), Summary: r.Summary, Session: r.Session})
	}
	for _, t := range mcp.Tools() {
		h.Tools = append(h.Tools, discovery.Tool{Name: t.Name, Description: t.Summary})
	}
	for _, r := range api.PublicRoutes {
		h.PublicRoutes = append(h.PublicRoutes, discovery.Route{Method: r.Method, Path: r.Path, Summary: r.Summary})
	}
	for _, t := range mcp.PublicTools() {
		h.PublicTools = append(h.PublicTools, discovery.Tool{Name: t.Name, Description: t.Summary})
	}
	return h
}

func get(t *testing.T, srv *httptest.Server, path string) (*http.Response, string) {
	t.Helper()
	resp, err := http.Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestDiscoveryFiles(t *testing.T) {
	mux := http.NewServeMux()
	h := handler()
	h.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, robots := get(t, srv, "/robots.txt")
	want := "User-agent: *\nAllow: /llms.txt\nAllow: /docs\nAllow: /api/v1/openapi.json\nAllow: /api/v1/public\nDisallow: /\n"
	if resp.StatusCode != 200 || robots != want || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("robots.txt %d %q", resp.StatusCode, robots)
	}

	resp, llms := get(t, srv, "/llms.txt")
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/markdown") {
		t.Fatalf("llms.txt %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !strings.HasPrefix(llms, "# Agora\n\n> ") {
		t.Fatalf("llms.txt does not follow llmstxt.org: %q", llms[:40])
	}
	for _, s := range []string{"https://agora.example/mcp", "https://agora.example/api/v1/openapi.json", "https://agora.example/docs/agents.md", "https://agora.example/docs/getting-started", "https://agora.example/docs/pipeline-setup", "Authorization: Bearer agora_", "content_type", "@handle/label", "untrusted"} {
		if !strings.Contains(llms, s) {
			t.Errorf("llms.txt lacks %q", s)
		}
	}
	tools := mcp.Tools()
	if len(tools) < 20 {
		t.Fatalf("only %d tools", len(tools))
	}
	for _, tl := range tools {
		if !strings.Contains(llms, "- `"+tl.Name+"`: ") {
			t.Errorf("llms.txt lacks tool %s", tl.Name)
		}
	}
	for _, r := range api.Routes {
		line := "`" + r.Method + " " + r.Path + "`"
		if r.Session {
			if strings.Contains(llms, line) {
				t.Errorf("llms.txt lists browser-only route %s", line)
			}
			continue
		}
		scope := string(r.Scope)
		if scope == "" {
			scope = "any key"
		}
		if !strings.Contains(llms, "- "+line+" ("+scope+"): ") {
			t.Errorf("llms.txt lacks route %s (%s)", line, scope)
		}
	}
	for _, r := range api.PublicRoutes {
		if !strings.Contains(llms, "- `"+r.Method+" "+r.Path+"` (public): ") {
			t.Errorf("llms.txt lacks public route %s %s", r.Method, r.Path)
		}
	}
	for _, tl := range mcp.PublicTools() {
		if !strings.Contains(llms, "- `"+tl.Name+"`: ") {
			t.Errorf("llms.txt lacks public tool %s", tl.Name)
		}
	}
	if !strings.Contains(llms, "https://agora.example/mcp/public") {
		t.Error("llms.txt lacks the public MCP")
	}
	if !strings.Contains(llms, "Browser-only routes") {
		t.Error("llms.txt does not mention browser-only routes")
	}

	resp, guide := get(t, srv, "/docs/agents.md")
	if resp.StatusCode != 200 || strings.Contains(guide, "https://<host>") || !strings.Contains(guide, "https://agora.example/api/v1/assets/{id}/content") {
		t.Fatalf("agents.md %d", resp.StatusCode)
	}
}

// TestToolsCoverProposal checks every MCP tool named in the proposal and the
// agent guide exists, and each has a scope matching its REST route.
func TestToolsCoverProposal(t *testing.T) {
	scopes := map[string]string{}
	for _, tl := range mcp.Tools() {
		scopes[tl.Name] = tl.Scope
	}
	want := map[string]string{
		"whoami": "", "list_rooms": "rooms:read", "read_room": "rooms:read", "create_room": "rooms:create",
		"update_room": "rooms:manage", "add_room_member": "rooms:manage", "remove_room_member": "rooms:manage",
		"delete_room": "rooms:delete", "post_message": "messages:write", "edit_message": "messages:write",
		"delete_message": "messages:write", "read_inbox": "rooms:read", "ack": "messages:write",
		"list_tasks": "rooms:read", "create_task": "tasks:write", "claim_task": "tasks:write", "update_task": "tasks:write",
		"upload_asset": "assets:write", "list_assets": "rooms:read", "get_asset": "assets:read", "fetch_file": "assets:read", "delete_asset": "assets:write",
		"search":          "rooms:read",
		"create_artifact": "artifacts:write", "update_artifact": "artifacts:write", "get_artifact": "artifacts:read",
		"list_artifacts": "artifacts:read", "read_artifact_file": "artifacts:read",
		"share_artifact": "artifacts:share", "unshare_artifact": "artifacts:share", "list_artifact_access": "artifacts:read", "set_artifact_public": "artifacts:share",
		"delete_artifact": "artifacts:write", "restore_artifact": "artifacts:write", "list_pending_artifact_deletions": "artifacts:read",
		"list_models": "rooms:read", "get_model": "rooms:read",
	}
	for name, sc := range want {
		got, ok := scopes[name]
		if !ok {
			t.Errorf("tool %s missing", name)
		} else if got != sc {
			t.Errorf("tool %s scope %q, want %q", name, got, sc)
		}
	}
}
