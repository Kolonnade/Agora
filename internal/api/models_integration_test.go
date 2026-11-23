package api_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// fakeOpenRouter serves a cut of OpenRouter's catalogue and one model's
// endpoints; down makes it answer 503. It fails the test on a request with
// credentials.
type fakeOpenRouter struct {
	*httptest.Server
	hits atomic.Int32
	down atomic.Bool
}

const fakeCatalog = `{"data":[
 {"id":"~anthropic/claude-fable-latest","name":"Anthropic: Claude Fable Latest","created":1781029944,"description":"Always the latest Claude Fable.",
  "context_length":1000000,"pricing":{"prompt":"0.000008","completion":"0.00004"},"top_provider":{"max_completion_tokens":128000},
  "supported_parameters":["tools","reasoning"]},
 {"id":"deepseek/deepseek-v4-pro","name":"DeepSeek: V4 Pro","created":1790000000,"description":"DeepSeek's big one.","context_length":163840,
  "pricing":{"prompt":"0.0000004","completion":"0.0000016"},"top_provider":{"max_completion_tokens":65536},
  "supported_parameters":["tools","reasoning","temperature"],"architecture":{"input_modalities":["text"],"output_modalities":["text"]}},
 {"id":"google/gemini-4-flash","name":"Google: Gemini 4 Flash","created":1795000000,"context_length":2000000,
  "pricing":{"prompt":"0.0000003","completion":"0.0000025"},"supported_parameters":["tools"]},
 {"id":"perplexity/sonar","name":"Perplexity: Sonar","created":1740000000,"context_length":127072,
  "pricing":{"prompt":"0.000001","completion":"0.000001"},"supported_parameters":["max_tokens"]}
]}`

const fakeDeepSeekEndpoints = `{"data":{"id":"deepseek/deepseek-v4-pro","name":"DeepSeek: V4 Pro","endpoints":[
 {"name":"DeepInfra | deepseek/deepseek-v4-pro","provider_name":"DeepInfra","tag":"deepinfra/fp8","context_length":163840,
  "pricing":{"prompt":"0.0000004","completion":"0.0000016"},"max_completion_tokens":65536,"quantization":"fp8","status":0,
  "uptime_last_30m":99.9,"latency_last_30m":{"p50":820},"throughput_last_30m":{"p50":42}},
 {"name":"Novita | deepseek/deepseek-v4-pro","provider_name":"Novita","context_length":131072,
  "pricing":{"prompt":"0.0000005","completion":"0.000002"},"status":-1,"uptime_last_30m":97.2,"latency_last_30m":null}
]}}`

func newFakeOpenRouter(t *testing.T) *fakeOpenRouter {
	f := &fakeOpenRouter{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("OpenRouter got credentials: %v", r.Header)
		}
		if f.down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/api/v1/models":
			w.Write([]byte(fakeCatalog))
		case "/api/v1/models/deepseek/deepseek-v4-pro/endpoints":
			w.Write([]byte(fakeDeepSeekEndpoints))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

type modelsAnswer struct {
	Models     []api.ModelEntry  `json:"models"`
	Total      int               `json:"total"`
	Offset     int               `json:"offset"`
	Limit      int               `json:"limit"`
	NextOffset *int              `json:"next_offset"`
	Sort       string            `json:"sort"`
	Order      string            `json:"order"`
	Warning    string            `json:"warning"`
	Runners    []api.ModelRunner `json:"runners"`
}

func modelIDs(ms []api.ModelEntry) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return out
}

// modelsEnv: brennan has two runners. yoyo (OpenCode from 0093, with
// details, plus Claude Code) and pi (an older kolo: OpenCode IDs only).
func modelsEnv(t *testing.T) (*tu.Env, *fakeOpenRouter, *tu.Client) {
	or := newFakeOpenRouter(t)
	e := tu.NewEnv(t, tu.Options{OpenRouterURL: or.URL + "/api/v1"})
	brennan := e.Member("brennan")
	_, yoyo := e.Key(brennan, api.KeyRequest{Label: "yoyo", Preset: "runner"})
	_, pi := e.Key(brennan, api.KeyRequest{Label: "pi", Preset: "runner"})
	e.Bearer(pi).Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "pi", "hostname": "pi.lan",
		"runtimes": map[string]any{"opencode": map[string]any{"version": "1.19.5", "models": []string{
			"lmstudio/qwen/qwen3.6-27b", "openrouter/deepseek/deepseek-v4-pro", "openrouter/perplexity/sonar"}}}}).Expect(t, http.StatusOK)
	time.Sleep(10 * time.Millisecond) // yoyo is seen last, so its details win
	e.Bearer(yoyo).Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "yoyo", "hostname": "yoyo.lan",
		"runtimes": map[string]any{
			"claude": map[string]any{"version": "2.5.0"},
			"opencode": map[string]any{"version": "1.19.6",
				"models": []string{"opencode/big-pickle", "openrouter/~anthropic/claude-fable-latest", "openrouter/deepseek/deepseek-v4-pro"},
				"model_info": []map[string]any{
					{"id": "openrouter/~anthropic/claude-fable-latest", "name": "Claude Fable Latest", "context": 1000000, "output": 128000,
						"cost": map[string]any{"input": 8, "output": 40}, "reasoning": true, "released": "2026-06-09"},
					{"id": "openrouter/deepseek/deepseek-v4-pro", "name": "DeepSeek V4 Pro", "context": 163840, "output": 65536,
						"cost": map[string]any{"input": 0.4, "output": 1.6}, "reasoning": true, "released": "2026-09-23"},
				}}}}).Expect(t, http.StatusOK)
	return e, or, e.As(brennan)
}

func TestListModels(t *testing.T) {
	e, or, b := modelsEnv(t)
	var out modelsAnswer
	b.Do("GET", "/api/v1/models?runtime=opencode", nil).Expect(t, http.StatusOK).JSON(t, &out)
	got := modelIDs(out.Models)
	want := []string{"openrouter/deepseek/deepseek-v4-pro", "openrouter/~anthropic/claude-fable-latest", "openrouter/perplexity/sonar",
		"lmstudio/qwen/qwen3.6-27b", "opencode/big-pickle"}
	if !slices.Equal(got, want) {
		t.Fatalf("default order (newest, then name):\n got %q\nwant %q", got, want)
	}
	if out.Total != 5 || out.Sort != "default" || !strings.Contains(out.Order, "runnable first") || out.Warning != "" || len(out.Runners) != 2 || out.NextOffset != nil {
		t.Errorf("answer %+v", out)
	}
	by := map[string]api.ModelEntry{}
	for _, m := range out.Models {
		by[m.ID] = m
	}
	ds := by["openrouter/deepseek/deepseek-v4-pro"]
	// The runner's details win over the catalogue's; both runners offer it.
	if ds.Name != "DeepSeek V4 Pro" || ds.Author != "deepseek" || ds.Provider != "openrouter" || ds.Runtime != "opencode" ||
		ds.Context != 163840 || ds.Output != 65536 || ds.Price == nil || ds.Price.Input != 0.4 || ds.Price.Output != 1.6 ||
		ds.Tools == nil || !*ds.Tools || ds.Reasoning == nil || !*ds.Reasoning || ds.Released != "2026-09-23" || !ds.Runnable ||
		ds.Source != "runner" || ds.OpenRouterID != "deepseek/deepseek-v4-pro" || len(ds.Runners) != 2 || ds.Runners[0].Name != "yoyo" {
		t.Errorf("deepseek %+v", ds)
	}
	fable := by["openrouter/~anthropic/claude-fable-latest"]
	if fable.Author != "anthropic" || fable.Name != "Claude Fable Latest" || len(fable.Runners) != 1 || fable.Runners[0].Hostname != "yoyo.lan" {
		t.Errorf("fable %+v", fable)
	}
	// Reported by an old kolo without details: filled from the catalogue.
	sonar := by["openrouter/perplexity/sonar"]
	if sonar.Name != "Perplexity: Sonar" || sonar.Context != 127072 || sonar.Price == nil || sonar.Price.Input != 1 || sonar.Tools == nil || *sonar.Tools ||
		sonar.Released != "2025-02-19" || !sonar.Runnable {
		t.Errorf("sonar %+v", sonar)
	}
	// Not on OpenRouter: nothing known about tools.
	if q := by["lmstudio/qwen/qwen3.6-27b"]; q.Provider != "lmstudio" || q.Author != "qwen" || q.Tools != nil || q.Price != nil || q.Runners[0].Name != "pi" {
		t.Errorf("lmstudio %+v", q)
	}
	if or.hits.Load() != 1 {
		t.Errorf("%d catalogue fetches", or.hits.Load())
	}

	list := func(q string) modelsAnswer {
		t.Helper()
		var out modelsAnswer
		b.Do("GET", "/api/v1/models?"+q, nil).Expect(t, http.StatusOK).JSON(t, &out)
		return out
	}
	// Claude Code on yoyo: Agora's suggestions, runnable on yoyo.
	cl := list("runtime=claude")
	if cl.Total == 0 || cl.Models[0].Source != "suggested" || cl.Models[0].Author != "anthropic" || cl.Models[0].Runners[0].Name != "yoyo" {
		t.Errorf("claude %+v", cl.Models)
	}
	// No runner has Codex: nothing.
	if c := list("runtime=codex"); c.Total != 0 {
		t.Errorf("codex %+v", c.Models)
	}

	for _, c := range []struct {
		q    string
		want []string
	}{
		{"runtime=opencode&tools=true", []string{"openrouter/deepseek/deepseek-v4-pro", "openrouter/~anthropic/claude-fable-latest"}},
		{"runtime=opencode&tools=true&max_input_price=1", []string{"openrouter/deepseek/deepseek-v4-pro"}},
		{"runtime=opencode&max_output_price=1", []string{"openrouter/perplexity/sonar"}},
		{"runtime=opencode&min_context=200000", []string{"openrouter/~anthropic/claude-fable-latest"}},
		{"runtime=opencode&reasoning=false", []string{"openrouter/perplexity/sonar", "lmstudio/qwen/qwen3.6-27b", "opencode/big-pickle"}},
		{"author=anthropic&runtime=opencode", []string{"openrouter/~anthropic/claude-fable-latest"}},
		{"provider=lmstudio", []string{"lmstudio/qwen/qwen3.6-27b"}},
		{"q=deepseek+pro", []string{"openrouter/deepseek/deepseek-v4-pro"}},
		{"q=FABLE", []string{"openrouter/~anthropic/claude-fable-latest", "claude-fable-5-2"}},
		{"runtime=opencode&runner=pi", []string{"openrouter/deepseek/deepseek-v4-pro", "openrouter/perplexity/sonar", "lmstudio/qwen/qwen3.6-27b"}},
		{"runtime=opencode&runner=yoyo.lan&sort=price", []string{"openrouter/deepseek/deepseek-v4-pro", "openrouter/~anthropic/claude-fable-latest", "opencode/big-pickle"}},
		{"runtime=opencode&sort=context&tools=true", []string{"openrouter/~anthropic/claude-fable-latest", "openrouter/deepseek/deepseek-v4-pro"}},
		{"runtime=opencode&sort=name", []string{"openrouter/~anthropic/claude-fable-latest", "openrouter/deepseek/deepseek-v4-pro", "lmstudio/qwen/qwen3.6-27b", "opencode/big-pickle", "openrouter/perplexity/sonar"}},
	} {
		if got := modelIDs(list(c.q).Models); !slices.Equal(got, c.want) {
			t.Errorf("%s:\n got %q\nwant %q", c.q, got, c.want)
		}
	}

	// Paging.
	p1 := list("runtime=opencode&limit=2")
	p2 := list("runtime=opencode&limit=2&offset=2")
	p3 := list("runtime=opencode&limit=2&offset=4")
	if p1.Total != 5 || p1.NextOffset == nil || *p1.NextOffset != 2 || p2.NextOffset == nil || *p2.NextOffset != 4 || p3.NextOffset != nil ||
		!slices.Equal(append(append(modelIDs(p1.Models), modelIDs(p2.Models)...), modelIDs(p3.Models)...), want) {
		t.Errorf("pages %q %q %q", modelIDs(p1.Models), modelIDs(p2.Models), modelIDs(p3.Models))
	}
	if p := list("runtime=opencode&offset=50"); len(p.Models) != 0 || p.Total != 5 {
		t.Errorf("past the end %+v", p)
	}
	if p := list("runtime=opencode&limit=1000"); p.Limit != 200 {
		t.Errorf("limit %d", p.Limit)
	}

	// The catalogue's other models, not runnable.
	cat := list("runtime=opencode&include_catalog=true&sort=name")
	var gem *api.ModelEntry
	for i, m := range cat.Models {
		if m.ID == "openrouter/google/gemini-4-flash" {
			gem = &cat.Models[i]
		}
	}
	if cat.Total != 6 || gem == nil || gem.Runnable || gem.Source != "catalog" || len(gem.Runners) != 0 || gem.Author != "google" ||
		gem.Context != 2000000 || gem.Price.Output != 2.5 || !*gem.Tools {
		t.Errorf("catalogue %q %+v", modelIDs(cat.Models), gem)
	}
	if d := list("include_catalog=true"); d.Models[len(d.Models)-1].Runnable || d.Models[len(d.Models)-1].ID != "openrouter/google/gemini-4-flash" {
		t.Errorf("default sort puts runnable first: %q", modelIDs(d.Models))
	}

	// Bad parameters.
	for _, q := range []string{"runtime=gpt", "tools=maybe", "min_context=-1", "max_input_price=cheap", "sort=best", "limit=0", "offset=-2", "include_catalog=2"} {
		b.Do("GET", "/api/v1/models?"+q, nil).Expect(t, http.StatusBadRequest)
	}
	if r := b.Do("GET", "/api/v1/models?runner=nope", nil).Expect(t, http.StatusNotFound); !strings.Contains(string(r.Body), "nope") {
		t.Errorf("unknown runner %s", r.Body)
	}

	// Someone else sees only their own runners: none.
	var other modelsAnswer
	e.As(e.Member("blake")).Do("GET", "/api/v1/models?include_catalog=true", nil).Expect(t, http.StatusOK).JSON(t, &other)
	for _, m := range other.Models {
		if m.Runnable || len(m.Runners) > 0 {
			t.Errorf("blake sees brennan's runner models: %+v", m)
		}
	}
	if other.Total != 4 {
		t.Errorf("blake's catalogue %q", modelIDs(other.Models))
	}
}

// When OpenRouter is down the runners' models are still listed, with a
// warning; a later outage serves the last good catalogue, warned.
func TestListModelsOpenRouterDown(t *testing.T) {
	e, or, b := modelsEnv(t)
	or.down.Store(true)
	var out modelsAnswer
	b.Do("GET", "/api/v1/models?runtime=opencode&include_catalog=true", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Total != 5 || !strings.Contains(out.Warning, "unavailable") {
		t.Fatalf("down: %d %q", out.Total, out.Warning)
	}
	for _, m := range out.Models {
		if m.ID == "openrouter/perplexity/sonar" && m.Name != "" {
			t.Errorf("sonar has details without a catalogue: %+v", m)
		}
	}

	// Up again (past the retry wait): fresh, no warning.
	cl := e.API.OpenRouter()
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	cl.Now = func() time.Time { return time.Unix(0, now.Load()) }
	now.Add(int64(2 * time.Minute))
	or.down.Store(false)
	out = modelsAnswer{}
	b.Do("GET", "/api/v1/models?runtime=opencode", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Warning != "" {
		t.Fatalf("up: %q", out.Warning)
	}
	// Down after the hour: the last good copy, with a warning.
	or.down.Store(true)
	now.Add(int64(61 * time.Minute))
	out = modelsAnswer{}
	b.Do("GET", "/api/v1/models?runtime=opencode&q=sonar", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if len(out.Models) != 1 || out.Models[0].Name != "Perplexity: Sonar" || !strings.Contains(out.Warning, "copy from") {
		t.Errorf("stale: %+v %q", out.Models, out.Warning)
	}
}

func TestGetModel(t *testing.T) {
	_, or, b := modelsEnv(t)
	type detail struct {
		Model struct {
			api.ModelEntry
			Description string   `json:"description"`
			Parameters  []string `json:"supported_parameters"`
			Input       []string `json:"input_modalities"`
			Endpoints   []struct {
				Provider string `json:"provider"`
				Tag      string `json:"tag"`
				Context  int64  `json:"context"`
				Output   int64  `json:"output"`
				Price    *struct {
					Input, Output float64
				} `json:"price"`
				Quantization string   `json:"quantization"`
				Status       int      `json:"status"`
				Uptime       *float64 `json:"uptime_30m"`
				Latency      any      `json:"latency_30m"`
				Throughput   any      `json:"throughput_30m"`
			} `json:"endpoints"`
		} `json:"model"`
		Warning string `json:"warning"`
	}
	// Slashes in the path, or escaped.
	for _, path := range []string{"/api/v1/models/openrouter/deepseek/deepseek-v4-pro", "/api/v1/models/openrouter%2Fdeepseek%2Fdeepseek-v4-pro",
		"/api/v1/models/deepseek/deepseek-v4-pro"} {
		var d detail
		b.Do("GET", path, nil).Expect(t, http.StatusOK).JSON(t, &d)
		m := d.Model
		if m.ID != "openrouter/deepseek/deepseek-v4-pro" || !m.Runnable || m.Name != "DeepSeek V4 Pro" || len(m.Runners) != 2 ||
			m.Description != "DeepSeek's big one." || !slices.Contains(m.Parameters, "temperature") || !slices.Equal(m.Input, []string{"text"}) || d.Warning != "" {
			t.Fatalf("%s: %+v %q", path, m, d.Warning)
		}
		if len(m.Endpoints) != 2 {
			t.Fatalf("endpoints %+v", m.Endpoints)
		}
		di, nv := m.Endpoints[0], m.Endpoints[1]
		if di.Provider != "DeepInfra" || di.Tag != "deepinfra/fp8" || di.Context != 163840 || di.Output != 65536 || di.Price == nil || di.Price.Input != 0.4 ||
			di.Price.Output != 1.6 || di.Quantization != "fp8" || di.Uptime == nil || *di.Uptime != 99.9 || di.Latency == nil || di.Throughput == nil {
			t.Errorf("deepinfra %+v", di)
		}
		if nv.Provider != "Novita" || nv.Status != -1 || nv.Latency != nil || nv.Price.Output != 2 {
			t.Errorf("novita %+v", nv)
		}
	}
	// Catalogue and endpoints are cached: one fetch each.
	if n := or.hits.Load(); n != 2 {
		t.Errorf("%d OpenRouter fetches", n)
	}

	// A catalogue-only model: not runnable, no providers known here.
	var g detail
	b.Do("GET", "/api/v1/models/openrouter/google/gemini-4-flash", nil).Expect(t, http.StatusOK).JSON(t, &g)
	if g.Model.Runnable || g.Model.Source != "catalog" || g.Model.Endpoints == nil || len(g.Model.Endpoints) != 0 {
		t.Errorf("gemini %+v", g.Model)
	}
	// A runner model off OpenRouter.
	var q detail
	b.Do("GET", "/api/v1/models/lmstudio/qwen/qwen3.6-27b", nil).Expect(t, http.StatusOK).JSON(t, &q)
	if !q.Model.Runnable || q.Model.Provider != "lmstudio" || len(q.Model.Endpoints) != 0 {
		t.Errorf("qwen %+v", q.Model)
	}
	b.Do("GET", "/api/v1/models/claude-opus-5-5", nil).Expect(t, http.StatusOK)
	b.Do("GET", "/api/v1/models/openrouter/nobody/nothing", nil).Expect(t, http.StatusNotFound)
	b.Do("GET", "/api/v1/models/openrouter/deepseek/deepseek-v4-pro?runner=nope", nil).Expect(t, http.StatusNotFound)

	// Endpoints down: the model, with a warning.
	or.down.Store(true)
	var f detail
	b.Do("GET", "/api/v1/models/openrouter/~anthropic/claude-fable-latest", nil).Expect(t, http.StatusOK).JSON(t, &f)
	if f.Model.Name != "Claude Fable Latest" || f.Model.Description == "" || !strings.Contains(f.Warning, "providers for this model are unavailable") {
		t.Errorf("fable down %+v %q", f.Model, f.Warning)
	}
}

// Scopes: rooms:read, like reading agents and runtimes. A hosted agent sees
// its owner's runners' models; a key without rooms:read is refused; the
// pinned runner of an agent narrows the list.
func TestModelsScopes(t *testing.T) {
	e, _, b := modelsEnv(t)
	brennan := e.Member("brennan")
	_, ro := e.Key(brennan, api.KeyRequest{Label: "ro", Preset: "read-only"})
	_, runner := e.Key(brennan, api.KeyRequest{Label: "r", Preset: "runner"})
	_, art := e.Key(brennan, api.KeyRequest{Label: "art", Scopes: []string{"artifacts:read"}})
	var out modelsAnswer
	e.Bearer(ro).Do("GET", "/api/v1/models?runtime=opencode", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Total != 5 {
		t.Errorf("read-only key: %d", out.Total)
	}
	for _, k := range []string{runner, art} {
		if r := e.Bearer(k).Do("GET", "/api/v1/models", nil).Expect(t, http.StatusForbidden); !strings.Contains(string(r.Body), "rooms:read") {
			t.Errorf("forbidden %s", r.Body)
		}
		e.Bearer(k).Do("GET", "/api/v1/models/opencode/big-pickle", nil).Expect(t, http.StatusForbidden)
	}
	e.Anon().Do("GET", "/api/v1/models", nil).Expect(t, http.StatusUnauthorized)

	// An agent pinned to pi: agent=cereal lists pi's models only.
	createAgent(t, b, map[string]any{"handle": "cereal", "runtime": "opencode"})
	b.Do("PATCH", "/api/v1/agents/cereal", map[string]any{"runner": "pi"}).Expect(t, http.StatusOK)
	out = modelsAnswer{}
	b.Do("GET", "/api/v1/models?agent=@cereal&runtime=opencode", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if len(out.Runners) != 1 || out.Runners[0].Name != "pi" || out.Total != 3 {
		t.Errorf("agent=cereal: %+v %q", out.Runners, modelIDs(out.Models))
	}
}
