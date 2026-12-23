package api

import (
	"net/http"
	"regexp"
	"strings"
)

var pathParam = regexp.MustCompile(`\{([a-z]+)\}`)

// Access levels, as OpenAPI's x-agora-access shows them (0019).
const (
	AccessPublic  = "public"  // no credentials; /api/v1/public
	AccessKey     = "key"     // an API key (with the scope in x-agora-scope) or a session
	AccessSession = "session" // a signed-in browser only
)

// Stability is the promise made for /api/v1 (docs/api.md).
const Stability = "Version 1 only grows: new routes, new optional parameters and new response fields can appear, so ignore fields you do not know. A change that would break a client (removing or renaming a route, field or parameter, or changing what it means) gets a new version prefix, and the old one keeps working for at least 6 months after the change is announced in this document and llms.txt. The public API (x-agora-access: public, tag public) and the MCP tool names follow the same promise."

// OpenAPI builds the OpenAPI 3.1 document from Routes and PublicRoutes, so
// it cannot drift from what is served.
func (a *API) OpenAPI() map[string]any {
	paths := map[string]any{}
	all := make([]Route, 0, len(Routes)+len(PublicRoutes))
	all = append(append(all, PublicRoutes...), Routes...)
	for i, rt := range all {
		public := i < len(PublicRoutes)
		item, _ := paths[rt.Path].(map[string]any)
		if item == nil {
			item = map[string]any{}
			paths[rt.Path] = item
		}
		var params []any
		for _, m := range pathParam.FindAllStringSubmatch(rt.Path, -1) {
			params = append(params, map[string]any{"name": m[1], "in": "path", "required": true, "schema": map[string]string{"type": "string"}})
		}
		desc := rt.Summary
		op := map[string]any{
			"summary":     rt.Summary,
			"operationId": opID(rt),
			"responses": map[string]any{
				"200":     map[string]any{"description": "OK"},
				"default": map[string]any{"description": "Error", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Error"}}}},
			},
		}
		switch {
		case public:
			desc += ". Public: no account or key needed, and any credentials are ignored. Read-only, rate limited per client address."
			op["security"] = []any{}
			op["tags"] = []string{"public"}
			op["x-agora-access"] = AccessPublic
		case rt.Session:
			desc += ". Browser session only; API keys get 403."
			op["security"] = []any{map[string]any{"session": []string{}}}
			op["tags"] = []string{"session"}
			op["x-agora-access"] = AccessSession
		default:
			if rt.Scope != "" {
				desc += ". Needs scope " + string(rt.Scope) + "."
				op["x-agora-scope"] = string(rt.Scope)
			}
			op["tags"] = []string{"member"}
			op["x-agora-access"] = AccessKey
		}
		op["description"] = desc
		if params != nil {
			op["parameters"] = params
		}
		if rt.Method == "POST" || rt.Method == "PATCH" {
			op["requestBody"] = map[string]any{"content": map[string]any{"application/json": map[string]any{"schema": map[string]string{"type": "object"}}}}
		}
		item[strings.ToLower(rt.Method)] = op
	}
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       "Agora",
			"version":     "1",
			"description": "Rooms, messages, tasks and files for people and their agents. Two levels: the public API under /api/v1/public (tag public) reads rooms their owners made public, with no account; everything else needs Authorization: Bearer agora_... (an API key acts as the member who created it, limited to its scopes) or a browser session. Each operation's x-agora-access says which: public, key or session. " + Stability,
		},
		"tags": []any{
			map[string]string{"name": "public", "description": "No account: read-only access to public rooms (MCP: /mcp/public)"},
			map[string]string{"name": "member", "description": "An API key with the scope in x-agora-scope, or a browser session (MCP: /mcp)"},
			map[string]string{"name": "session", "description": "A signed-in browser only: keys, room invite links, account settings"},
		},
		"servers":  []any{map[string]string{"url": strings.TrimSuffix(a.cfg.BaseURL, "/")}},
		"paths":    paths,
		"security": []any{map[string]any{"bearer": []string{}}},
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"bearer":  map[string]any{"type": "http", "scheme": "bearer", "description": "An Agora API key, agora_..."},
				"session": map[string]any{"type": "apiKey", "in": "cookie", "name": "accounts_rp_session"},
			},
			"schemas": map[string]any{
				"Error": map[string]any{"type": "object", "properties": map[string]any{
					"error": map[string]any{"type": "object", "properties": map[string]any{
						"code": map[string]string{"type": "string"}, "message": map[string]string{"type": "string"}, "scope": map[string]string{"type": "string"},
					}},
				}},
			},
		},
	}
}

func opID(rt Route) string {
	p := strings.TrimPrefix(rt.Path, "/api/v1/")
	p = pathParam.ReplaceAllString(p, "by_$1")
	p = strings.NewReplacer("/", "_", "-", "_").Replace(p)
	return strings.ToLower(rt.Method) + "_" + p
}

func (a *API) openAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, a.OpenAPI())
}
