package api_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// Runners report OpenCode's OpenRouter models with details (0093): a kolo
// from 0093 sends IDs in models and the details in model_info; one from
// before sends IDs only; models given as objects are accepted too. The
// runtimes answer merges them, with no hardcoded OpenCode models.
func TestRuntimeModelDetails(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	b := e.As(brennan)
	_, newKey := e.Key(brennan, api.KeyRequest{Label: "new", Preset: "runner"})
	_, oldKey := e.Key(brennan, api.KeyRequest{Label: "old", Preset: "runner"})
	_, objKey := e.Key(brennan, api.KeyRequest{Label: "obj", Preset: "runner"})

	e.Bearer(oldKey).Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "old", "hostname": "old.lan",
		"runtimes": map[string]any{"opencode": map[string]any{"version": "1.19.5", "models": []string{"lmstudio/qwen/qwen3.6-27b", "openrouter/anthropic/claude-sonnet-5.5"}}}}).
		Expect(t, http.StatusOK)
	e.Bearer(objKey).Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "obj", "hostname": "obj.lan",
		"runtimes": map[string]any{"opencode": map[string]any{"version": "1.19.6", "models": []any{
			map[string]any{"id": "openrouter/x-ai/grok-5", "name": "Grok 5", "context": 2000000},
			42, "bad id with spaces", map[string]any{"name": "no id"},
		}}}}).Expect(t, http.StatusOK)
	e.Bearer(newKey).Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "new", "hostname": "new.lan",
		"runtimes": map[string]any{"opencode": map[string]any{"version": "1.19.6", "models_stale": true,
			"models": []string{"opencode/big-pickle", "openrouter/~anthropic/claude-fable-latest", "openrouter/anthropic/claude-sonnet-5.5"},
			"model_info": []map[string]any{
				{"id": "openrouter/~anthropic/claude-fable-latest", "name": "Claude Fable Latest", "context": 1000000, "output": 128000,
					"cost": map[string]any{"input": 8, "output": 40}, "reasoning": true, "released": "2026-06-09"},
				{"id": "openrouter/anthropic/claude-sonnet-5.5", "name": "Claude Sonnet 5.5", "context": 1000000, "cost": map[string]any{"input": 2, "output": 10}},
				{"id": "openrouter/negative", "name": "Bad price", "cost": map[string]any{"input": -1, "output": 1}},
			}}}}).Expect(t, http.StatusOK)

	var out struct {
		Runtimes []api.Runtime `json:"runtimes"`
	}
	b.Do("GET", "/api/v1/agents/runtimes", nil).Expect(t, http.StatusOK).JSON(t, &out)
	var oc api.Runtime
	for _, rt := range out.Runtimes {
		if rt.ID == "opencode" {
			oc = rt
		}
	}
	for _, want := range []string{"lmstudio/qwen/qwen3.6-27b", "opencode/big-pickle", "openrouter/~anthropic/claude-fable-latest",
		"openrouter/anthropic/claude-sonnet-5.5", "openrouter/x-ai/grok-5"} {
		if !slices.Contains(oc.Models, want) {
			t.Errorf("models lack %s: %q", want, oc.Models)
		}
	}
	if len(oc.Models) != 5 {
		t.Errorf("models %q", oc.Models)
	}
	// The hardcoded OpenRouter suggestion is gone.
	for _, m := range api.Runtimes {
		for _, id := range m.Models {
			if strings.HasPrefix(id, "openrouter/") {
				t.Errorf("hardcoded %s in %s", id, m.ID)
			}
		}
	}
	info := map[string]api.ModelInfo{}
	for _, m := range oc.ModelInfo {
		info[m.ID] = m
	}
	fable := info["openrouter/~anthropic/claude-fable-latest"]
	if fable.Name != "Claude Fable Latest" || fable.Context != 1000000 || fable.Output != 128000 || fable.Cost == nil || fable.Cost.Input != 8 ||
		fable.Cost.Output != 40 || !fable.Reasoning || fable.Released != "2026-06-09" {
		t.Errorf("fable %+v", fable)
	}
	if info["openrouter/x-ai/grok-5"].Name != "Grok 5" || info["openrouter/x-ai/grok-5"].Context != 2000000 {
		t.Errorf("object model %+v", info["openrouter/x-ai/grok-5"])
	}
	if _, ok := info["openrouter/negative"]; ok {
		t.Errorf("details of a model not listed are kept: %+v", info["openrouter/negative"])
	}
	if len(oc.ModelInfo) != 3 || !oc.ModelsStale {
		t.Errorf("model info %+v stale %v", oc.ModelInfo, oc.ModelsStale)
	}

	// An agent can use one of them, unchanged.
	createAgent(t, b, map[string]any{"handle": "orbit", "runtime": "opencode", "model": "openrouter/~anthropic/claude-fable-latest"})
}
