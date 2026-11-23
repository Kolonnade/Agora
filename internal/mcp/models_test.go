package mcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// A hosted agent looks up its owner's runners' models (0094): list_models
// and get_model are read-only, need rooms:read like list_agents, and see the
// owner's runners, not the agent's own (it has none).
func TestMCPModelTools(t *testing.T) {
	or := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/models":
			w.Write([]byte(`{"data":[{"id":"deepseek/deepseek-v4-pro","name":"DeepSeek: V4 Pro","description":"Big.","context_length":163840,
				"pricing":{"prompt":"0.0000004","completion":"0.0000016"},"supported_parameters":["tools","reasoning"]},
				{"id":"google/gemini-4-flash","name":"Google: Gemini 4 Flash","context_length":2000000,"pricing":{"prompt":"0.0000003","completion":"0.0000025"},"supported_parameters":["tools"]}]}`))
		case "/api/v1/models/deepseek/deepseek-v4-pro/endpoints":
			w.Write([]byte(`{"data":{"id":"deepseek/deepseek-v4-pro","endpoints":[{"provider_name":"DeepInfra","context_length":163840,
				"pricing":{"prompt":"0.0000004","completion":"0.0000016"},"status":0,"uptime_last_30m":99.9}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer or.Close()
	e := tu.NewEnv(t, tu.Options{OpenRouterURL: or.URL + "/api/v1"})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Studio")
	b := e.As(brennan)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "data", "runtime": "claude", "mention_policy": "room"}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "data"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "yoyo", Preset: "runner"})
	e.Bearer(rs).Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "yoyo", "hostname": "yoyo.lan",
		"runtimes": map[string]any{"claude": map[string]any{"version": "2.5.0"}, "opencode": map[string]any{"version": "1.19.6",
			"models": []string{"openrouter/deepseek/deepseek-v4-pro", "lmstudio/qwen/qwen3.6-27b"}}}}).Expect(t, http.StatusOK)
	tok, _ := runToken(t, e.Bearer(rs), b, rm.Slug, "data")
	cs := connect(t, e, tok)

	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, tl := range res.Tools {
		if tl.Name == "list_models" || tl.Name == "get_model" {
			seen++
			if tl.Annotations == nil || !tl.Annotations.ReadOnlyHint || !strings.Contains(tl.Description, "runnable") {
				t.Errorf("%s: annotations %+v, description %q", tl.Name, tl.Annotations, tl.Description)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("hosted agent sees %d of list_models and get_model", seen)
	}

	var list struct {
		Models []api.ModelEntry `json:"models"`
		Total  int              `json:"total"`
	}
	if err := json.Unmarshal([]byte(ok(t, call(t, cs, "list_models", map[string]any{"runtime": "opencode", "tools": true, "max_input_price": 1,
		"include_catalog": true, "sort": "price"}))), &list); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range list.Models {
		got = append(got, m.ID)
	}
	if want := []string{"openrouter/google/gemini-4-flash", "openrouter/deepseek/deepseek-v4-pro"}; !slices.Equal(got, want) {
		t.Fatalf("list_models %q, want %q", got, want)
	}
	if list.Models[0].Runnable || !list.Models[1].Runnable || list.Models[1].Runners[0].Name != "yoyo" {
		t.Errorf("runnable %+v", list.Models)
	}
	// Zero is a real price limit, not "no limit".
	list.Models = nil
	json.Unmarshal([]byte(ok(t, call(t, cs, "list_models", map[string]any{"runtime": "opencode", "max_input_price": 0}))), &list)
	if len(list.Models) != 0 {
		t.Errorf("max_input_price 0: %+v", list.Models)
	}

	var one struct {
		Model struct {
			ID          string           `json:"id"`
			Description string           `json:"description"`
			Endpoints   []map[string]any `json:"endpoints"`
		} `json:"model"`
	}
	if err := json.Unmarshal([]byte(ok(t, call(t, cs, "get_model", map[string]any{"id": "openrouter/deepseek/deepseek-v4-pro"}))), &one); err != nil {
		t.Fatal(err)
	}
	if one.Model.ID != "openrouter/deepseek/deepseek-v4-pro" || one.Model.Description != "Big." || len(one.Model.Endpoints) != 1 || one.Model.Endpoints[0]["provider"] != "DeepInfra" {
		t.Errorf("get_model %+v", one.Model)
	}
	if res := call(t, cs, "get_model", map[string]any{"id": "openrouter/nobody/nothing"}); !res.IsError {
		t.Errorf("unknown model: %s", text(res, 0))
	}

	// A runner key (agents:run only) doesn't get them.
	if names := toolNames(t, connect(t, e, rs)); slices.Contains(names, "list_models") || slices.Contains(names, "get_model") {
		t.Errorf("runner key sees model tools")
	}
}
