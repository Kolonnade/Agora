package api_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// imageCatalog is a cut of OpenRouter's catalogue with image models
// (0096): two that output images (with their image prices as OpenRouter
// gives them), and text models.
const imageCatalog = `{"data":[
 {"id":"google/gemini-3.1-flash-image-preview","name":"Google: Gemini 3.1 Flash Image","created":1790000000,"context_length":65536,
  "pricing":{"prompt":"0.0000003","completion":"0.0000025","image":"0.001238","image_output":"0.00003"},
  "architecture":{"input_modalities":["text","image"],"output_modalities":["image","text"]},"supported_parameters":["max_tokens","temperature"]},
 {"id":"openai/gpt-5-image","name":"OpenAI: GPT-5 Image","created":1780000000,"context_length":400000,
  "pricing":{"prompt":"0.00001","completion":"0.00001","image":"0.01"},
  "architecture":{"input_modalities":["text","image"],"output_modalities":["image","text"]},"supported_parameters":["tools","max_tokens"]},
 {"id":"deepseek/deepseek-v4-pro","name":"DeepSeek: V4 Pro","created":1790000000,"context_length":163840,
  "pricing":{"prompt":"0.0000004","completion":"0.0000016"},"architecture":{"input_modalities":["text"],"output_modalities":["text"]},
  "supported_parameters":["tools","reasoning"]}
]}`

func imageOpenRouter(t *testing.T) (*httptest.Server, *atomic.Bool) {
	down := &atomic.Bool{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("OpenRouter got credentials")
		}
		if down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == "/api/v1/models" {
			w.Write([]byte(imageCatalog))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	return s, down
}

// list_models output=image lists the catalogue's image models with their
// image prices, whatever the runners report; output=text leaves them out.
func TestListImageModels(t *testing.T) {
	or, down := imageOpenRouter(t)
	e := tu.NewEnv(t, tu.Options{OpenRouterURL: or.URL + "/api/v1"})
	brennan := e.Member("brennan")
	b := e.As(brennan)
	var out modelsAnswer
	b.Do("GET", "/api/v1/models?output=image", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if got := modelIDs(out.Models); !slices.Equal(got, []string{"openrouter/google/gemini-3.1-flash-image-preview", "openrouter/openai/gpt-5-image"}) {
		t.Fatalf("image models %v (%s)", got, out.Warning)
	}
	g := out.Models[0]
	if !g.Image || g.Runnable || g.Source != "catalog" || g.Author != "google" || g.Name != "Google: Gemini 3.1 Flash Image" || g.Price == nil || g.Price.Input != 0.3 ||
		g.ImagePrice == nil || g.ImagePrice.Output == nil || *g.ImagePrice.Output != 30 || g.ImagePrice.Input == nil || *g.ImagePrice.Input != 0.001238 {
		t.Errorf("gemini %+v %+v", g, g.ImagePrice)
	}
	if o := out.Models[1]; o.ImagePrice == nil || o.ImagePrice.Output != nil || *o.ImagePrice.Input != 0.01 {
		t.Errorf("gpt-5-image %+v", o.ImagePrice)
	}
	// The other filters still apply.
	b.Do("GET", "/api/v1/models?output=image&author=openai", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if got := modelIDs(out.Models); !slices.Equal(got, []string{"openrouter/openai/gpt-5-image"}) {
		t.Errorf("author openai %v", got)
	}
	b.Do("GET", "/api/v1/models?output=image&sort=price", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if got := modelIDs(out.Models); got[0] != "openrouter/google/gemini-3.1-flash-image-preview" {
		t.Errorf("by price %v", got)
	}
	// With catalogue models listed, output=text leaves the image ones out.
	b.Do("GET", "/api/v1/models?include_catalog=true&output=text", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if got := modelIDs(out.Models); !slices.Equal(got, []string{"openrouter/deepseek/deepseek-v4-pro"}) {
		t.Errorf("output text %v", got)
	}
	b.Do("GET", "/api/v1/models?output=video", nil).Expect(t, http.StatusBadRequest)
	// get_model says it too.
	var one struct {
		Model api.ModelDetail `json:"model"`
	}
	b.Do("GET", "/api/v1/models/google/gemini-3.1-flash-image-preview", nil).Expect(t, http.StatusOK).JSON(t, &one)
	if !one.Model.Image || one.Model.ImagePrice == nil || !slices.Contains(one.Model.OutputModalities, "image") {
		t.Errorf("get_model %+v", one.Model.ModelEntry)
	}
	// OpenRouter down, with no copy: a warning, no models.
	down.Store(true)
	e2 := tu.NewEnv(t, tu.Options{OpenRouterURL: or.URL + "/api/v1"})
	var none modelsAnswer
	e2.As(e2.Member("casey")).Do("GET", "/api/v1/models?output=image", nil).Expect(t, http.StatusOK).JSON(t, &none)
	if len(none.Models) != 0 || !strings.Contains(none.Warning, "image models can't be listed now") {
		t.Errorf("down: %+v", none)
	}
}

// image_model: set on create and update, checked against the catalogue's
// image models, cleared with "", kept across profile switches, and given
// to the runner with the run.
func TestAgentImageModel(t *testing.T) {
	or, down := imageOpenRouter(t)
	e := tu.NewEnv(t, tu.Options{OpenRouterURL: or.URL + "/api/v1"})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Studio")
	b := e.As(brennan)

	flyers := createAgent(t, b, map[string]any{"handle": "flyers", "runtime": "opencode", "model": "openrouter/deepseek/deepseek-v4-pro",
		"image_model": "openrouter/google/gemini-3.1-flash-image-preview"})
	if flyers.ImageModel != "openrouter/google/gemini-3.1-flash-image-preview" {
		t.Fatalf("created %+v", flyers)
	}
	// A bare OpenRouter ID gets openrouter/.
	var up struct {
		Agent store.Agent `json:"agent"`
	}
	b.Do("PATCH", "/api/v1/agents/flyers", map[string]any{"image_model": "openai/gpt-5-image"}).Expect(t, http.StatusOK).JSON(t, &up)
	if up.Agent.ImageModel != "openrouter/openai/gpt-5-image" {
		t.Fatalf("patched %q", up.Agent.ImageModel)
	}
	// Refused: a text model, one OpenRouter doesn't have, a bad shape.
	for body, want := range map[string]string{
		"openrouter/deepseek/deepseek-v4-pro": "doesn't make images",
		"openrouter/google/nothing-like-it":   "not in OpenRouter's catalogue",
		"gemini; rm -rf /":                    "image_model must be an OpenRouter model ID",
		"openrouter/only-author":              "image_model must be an OpenRouter model ID",
	} {
		r := b.Do("PATCH", "/api/v1/agents/flyers", map[string]any{"image_model": body})
		if r.Status != http.StatusBadRequest || !strings.Contains(string(r.Body), want) {
			t.Errorf("%s: %d %s", body, r.Status, r.Body)
		}
	}
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "x", "runtime": "claude", "image_model": "openrouter/deepseek/deepseek-v4-pro"}).Expect(t, http.StatusBadRequest)
	// Someone else can't set it.
	e.As(blake).Do("PATCH", "/api/v1/agents/flyers", map[string]any{"image_model": ""}).Expect(t, http.StatusNotFound)
	// Switching profiles keeps it: it is the agent's.
	b.Do("POST", "/api/v1/agents/flyers/profiles", map[string]any{"name": "B", "runtime": "claude"}).Expect(t, http.StatusCreated)
	b.Do("PATCH", "/api/v1/agents/flyers", map[string]any{"active_profile": "B"}).Expect(t, http.StatusOK).JSON(t, &up)
	if up.Agent.Runtime != "claude" || up.Agent.ImageModel != "openrouter/openai/gpt-5-image" {
		t.Fatalf("after switching %+v", up.Agent)
	}
	// A hosted agent with agents:manage may set it on a sibling, like a model.
	gibson := createAgent(t, b, map[string]any{"handle": "gibson", "runtime": "claude", "scopes": []string{"rooms:read", "messages:write", "agents:manage"}})
	_ = gibson
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "gibson"}).Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "flyers"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "yoyo", Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "yoyo", "hostname": "yoyo.lan",
		"runtimes": map[string]any{"claude": map[string]any{"version": "2"}, "opencode": map[string]any{"version": "1"}}}).Expect(t, http.StatusOK)
	b.Post(rm.Slug, "@gibson give flyers the Gemini image model")
	cl := claim(t, runner)
	if cl == nil || cl.Run.Agent.Handle != "gibson" {
		t.Fatalf("claim %+v", cl)
	}
	e.Bearer(cl.Run.Token).Do("PATCH", "/api/v1/agents/flyers", map[string]any{"image_model": "openrouter/google/gemini-3.1-flash-image-preview"}).Expect(t, http.StatusOK).JSON(t, &up)
	if up.Agent.ImageModel != "openrouter/google/gemini-3.1-flash-image-preview" {
		t.Fatalf("set by gibson %q", up.Agent.ImageModel)
	}
	runner.Do("POST", "/api/v1/runner/runs/"+cl.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)

	// The run's claim carries it to the runner.
	b.Post(rm.Slug, "@flyers make a flyer")
	cl = claim(t, runner)
	if cl == nil || cl.Run.Agent.Handle != "flyers" || cl.Run.Agent.ImageModel != "openrouter/google/gemini-3.1-flash-image-preview" {
		t.Fatalf("claim %+v", cl)
	}
	// Cleared with "".
	b.Do("PATCH", "/api/v1/agents/flyers", map[string]any{"image_model": ""}).Expect(t, http.StatusOK).JSON(t, &up)
	if up.Agent.ImageModel != "" {
		t.Errorf("cleared %q", up.Agent.ImageModel)
	}
	// With OpenRouter down (and no copy), a well-formed ID is taken.
	down.Store(true)
	e2 := tu.NewEnv(t, tu.Options{OpenRouterURL: or.URL + "/api/v1"})
	c := e2.Member("casey")
	if a := createAgent(t, e2.As(c), map[string]any{"handle": "pics", "runtime": "claude", "image_model": "openrouter/black-forest-labs/flux-3"}); a.ImageModel != "openrouter/black-forest-labs/flux-3" {
		t.Errorf("down: %+v", a)
	}
	e2.As(c).Do("PATCH", "/api/v1/agents/pics", map[string]any{"image_model": "not an id"}).Expect(t, http.StatusBadRequest)

}
