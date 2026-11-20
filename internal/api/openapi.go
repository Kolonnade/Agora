package api

import (
	"net/http"
	"regexp"
	"strings"
)

var pathParam = regexp.MustCompile(`\{([a-z]+)\}`)

// OpenAPI builds the OpenAPI 3.1 document from Routes, so it cannot drift
// from what is served.
func (a *API) OpenAPI() map[string]any {
	paths := map[string]any{}
	for _, rt := range Routes {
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
		if rt.Session {
			desc += ". Browser session only; API keys get 403."
			op["security"] = []any{map[string]any{"session": []string{}}}
		} else if rt.Scope != "" {
			desc += ". Needs scope " + string(rt.Scope) + "."
			op["x-agora-scope"] = string(rt.Scope)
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
			"description": "Rooms, messages, tasks and files for people and their agents. Authenticate with Authorization: Bearer agora_... An API key acts as the member who created it, limited to its scopes.",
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
