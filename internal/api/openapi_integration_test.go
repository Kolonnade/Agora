package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

func TestOpenAPIListsEveryRoute(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	r := e.Anon().Do("GET", "/api/v1/openapi.json", nil).Expect(t, http.StatusOK)
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("content type %q", r.Header.Get("Content-Type"))
	}
	var doc struct {
		OpenAPI string                               `json:"openapi"`
		Servers []struct{ URL string }               `json:"servers"`
		Paths   map[string]map[string]map[string]any `json:"paths"`
	}
	r.JSON(t, &doc)
	if doc.OpenAPI != "3.1.0" || len(doc.Servers) != 1 || doc.Servers[0].URL != e.URL {
		t.Fatalf("doc header %+v", doc)
	}
	ops := 0
	seen := map[string]bool{}
	for _, item := range doc.Paths {
		ops += len(item)
		for _, op := range item {
			id, _ := op["operationId"].(string)
			if seen[id] {
				t.Errorf("duplicate operationId %s", id)
			}
			seen[id] = true
		}
	}
	if ops != len(api.Routes)+len(api.PublicRoutes) {
		t.Errorf("%d operations, %d routes", ops, len(api.Routes)+len(api.PublicRoutes))
	}
	for _, rt := range api.PublicRoutes {
		op, ok := doc.Paths[rt.Path][strings.ToLower(rt.Method)]
		if !ok {
			t.Errorf("missing public %s %s", rt.Method, rt.Path)
			continue
		}
		sec, _ := op["security"].([]any)
		if op["x-agora-access"] != "public" || sec == nil || len(sec) != 0 {
			t.Errorf("public %s %s not marked public: %v %v", rt.Method, rt.Path, op["x-agora-access"], op["security"])
		}
	}
	for _, rt := range api.Routes {
		op, ok := doc.Paths[rt.Path][strings.ToLower(rt.Method)]
		if !ok {
			t.Errorf("missing %s %s", rt.Method, rt.Path)
			continue
		}
		desc, _ := op["description"].(string)
		if op["x-agora-access"] == "public" {
			t.Errorf("%s %s marked public", rt.Method, rt.Path)
		}
		switch {
		case rt.Session:
			if !strings.Contains(desc, "Browser session only") || op["security"] == nil {
				t.Errorf("%s %s not marked session-only", rt.Method, rt.Path)
			}
		case rt.Scope != "":
			if op["x-agora-scope"] != string(rt.Scope) || !strings.Contains(desc, string(rt.Scope)) {
				t.Errorf("%s %s scope %v", rt.Method, rt.Path, op["x-agora-scope"])
			}
		}
		if strings.Contains(rt.Path, "{") && op["parameters"] == nil {
			t.Errorf("%s %s has no path parameters", rt.Method, rt.Path)
		}
	}
}

// TestEveryRouteIsServed makes sure each documented route reaches a handler
// (anything but the catch-all 404 with an unknown id is fine).
func TestEveryRouteIsServed(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	c := e.As(alex)
	for _, rt := range api.Routes {
		if rt.Path == "/api/v1/stream" {
			continue
		}
		r := c.Do(rt.Method, rt.Path, nil)
		if r.Status == http.StatusMethodNotAllowed {
			t.Errorf("%s %s: 405", rt.Method, rt.Path)
		}
	}
	// Unknown routes are JSON 404s.
	r := c.Do("GET", "/api/v1/nope", nil).Expect(t, http.StatusNotFound)
	if r.ErrCode() != "not_found" || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("unknown route %v %s", r.Header, r.Body)
	}
}
