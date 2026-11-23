package mcp_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// An agent's image model over MCP (0096): list_models output image lists
// the models that make images, and update_agent image_model sets one.
func TestMCPImageModel(t *testing.T) {
	or := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"data":[{"id":"google/gemini-3.1-flash-image-preview","name":"Google: Gemini 3.1 Flash Image","context_length":65536,
			"pricing":{"prompt":"0.0000003","completion":"0.0000025","image_output":"0.00003"},"architecture":{"output_modalities":["image","text"]}},
			{"id":"deepseek/deepseek-v4-pro","name":"DeepSeek: V4 Pro","pricing":{"prompt":"0.0000004","completion":"0.0000016"},"supported_parameters":["tools"],
			"architecture":{"output_modalities":["text"]}}]}`))
	}))
	defer or.Close()
	e := tu.NewEnv(t, tu.Options{OpenRouterURL: or.URL + "/api/v1"})
	brennan := e.Member("brennan")
	e.As(brennan).Do("POST", "/api/v1/agents", map[string]any{"handle": "flyers", "runtime": "opencode"}).Expect(t, http.StatusCreated)
	_, secret := e.Key(brennan, api.KeyRequest{Label: "mcp", Scopes: []string{"rooms:read", "agents:manage"}})
	cs := connect(t, e, secret)

	var list struct {
		Models []api.ModelEntry `json:"models"`
	}
	if err := json.Unmarshal([]byte(ok(t, call(t, cs, "list_models", map[string]any{"output": "image"}))), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Models) != 1 || list.Models[0].ID != "openrouter/google/gemini-3.1-flash-image-preview" || !list.Models[0].Image ||
		list.Models[0].ImagePrice == nil || *list.Models[0].ImagePrice.Output != 30 {
		t.Fatalf("list_models output image %+v", list.Models)
	}
	var out struct {
		Agent store.Agent `json:"agent"`
	}
	if err := json.Unmarshal([]byte(ok(t, call(t, cs, "update_agent", map[string]any{"agent": "flyers", "image_model": list.Models[0].ID}))), &out); err != nil {
		t.Fatal(err)
	}
	if out.Agent.ImageModel != "openrouter/google/gemini-3.1-flash-image-preview" {
		t.Fatalf("update_agent %+v", out.Agent)
	}
	if res := call(t, cs, "update_agent", map[string]any{"agent": "flyers", "image_model": "openrouter/deepseek/deepseek-v4-pro"}); !res.IsError || !strings.Contains(text(res, 0), "doesn't make images") {
		t.Errorf("a text model: %s", text(res, 0))
	}
	tools, _ := cs.ListTools(t.Context(), nil)
	for _, tl := range tools.Tools {
		if tl.Name == "update_agent" || tl.Name == "create_agent" {
			b, _ := json.Marshal(tl.InputSchema)
			if !strings.Contains(string(b), "image_model") {
				t.Errorf("%s has no image_model", tl.Name)
			}
		}
		if tl.Name == "list_models" && !strings.Contains(tl.Description, "image_model") {
			t.Errorf("list_models description %q", tl.Description)
		}
	}
}
