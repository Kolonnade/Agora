package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/openrouter"
)

// The agent form's Image model picker (0096): OpenRouter's image models,
// grouped by author, with names and prices, None by default; the choice
// is saved and shown selected again; a text model is refused on the field.
func TestAgentFormImageModel(t *testing.T) {
	or := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"data":[
 {"id":"google/gemini-3.1-flash-image-preview","name":"Google: Gemini 3.1 Flash Image","created":1790000000,"context_length":65536,
  "pricing":{"prompt":"0.0000003","completion":"0.0000025","image_output":"0.00003"},"architecture":{"output_modalities":["image","text"]}},
 {"id":"google/gemini-3-pro-image-preview","name":"Google: Gemini 3 Pro Image","created":1780000000,
  "pricing":{"prompt":"0.000002","completion":"0.000012","image_output":"0.00012"},"architecture":{"output_modalities":["image","text"]}},
 {"id":"openai/gpt-5-image","name":"OpenAI: GPT-5 Image","created":1770000000,"pricing":{"prompt":"0.00001","completion":"0.00001","image":"0.01"},
  "architecture":{"output_modalities":["image","text"]}},
 {"id":"deepseek/deepseek-v4-pro","name":"DeepSeek: V4 Pro","pricing":{"prompt":"0.0000004","completion":"0.0000016"},"architecture":{"output_modalities":["text"]}}
]}`))
	}))
	defer or.Close()
	e := newEnvWith(t, envOpts{OpenRouterURL: or.URL + "/api/v1"})
	ctx := context.Background()
	body := expect(t, e.get("/agents/new", e.alex), 200,
		`<label class="label" for="agent-image-model">Image model <span class="optional">(optional)</span></label>`,
		`<select class="select select-mono" id="agent-image-model" name="image_model" data-image-model`,
		`<option value="">None</option>`,
		`<optgroup label="OpenRouter · google"><option value="openrouter/google/gemini-3.1-flash-image-preview" title="openrouter/google/gemini-3.1-flash-image-preview">Gemini 3.1 Flash Image — $0.3/$2.5 · images $30/M tok</option>`+
			`<option value="openrouter/google/gemini-3-pro-image-preview" title="openrouter/google/gemini-3-pro-image-preview">Gemini 3 Pro Image — $2/$12 · images $120/M tok</option></optgroup>`,
		`<optgroup label="OpenRouter · openai"><option value="openrouter/openai/gpt-5-image" title="openrouter/openai/gpt-5-image">GPT-5 Image — $10/$10 · $0.01/input image</option></optgroup>`,
		"generate_image", "data-image-models")
	// The text model is never in the image picker.
	i, j := strings.Index(body, `id="agent-image-model"`), strings.Index(body, `id="agent-image-model-hint"`)
	if i < 0 || j < i || strings.Contains(body[i:j], "deepseek") {
		t.Error("a text model in the image picker")
	}
	if strings.Contains(body, `selected>Gemini`) {
		t.Error("an image model is selected by default")
	}

	w := e.post("/agents", e.alex, url.Values{"name": {"Flyers"}, "handle": {"flyers"}, "runtime": {"claude"},
		"image_model": {"openrouter/google/gemini-3.1-flash-image-preview"}, "scopes": {"rooms:read", "messages:write"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	a, err := e.st.AgentByRef(ctx, "flyers")
	if err != nil || a.ImageModel != "openrouter/google/gemini-3.1-flash-image-preview" {
		t.Fatalf("saved %q %v", a.ImageModel, err)
	}
	expect(t, e.get("/agents/flyers", e.alex), 200,
		`<option value="openrouter/google/gemini-3.1-flash-image-preview" title="openrouter/google/gemini-3.1-flash-image-preview" selected>Gemini 3.1 Flash Image`)

	// A text model is refused, the error on the field.
	w = e.post("/agents/flyers", e.alex, url.Values{"name": {"Flyers"}, "handle": {"flyers"}, "image_model": {"openrouter/deepseek/deepseek-v4-pro"},
		"scopes": {"rooms:read", "messages:write"}, "access": {"workspace"}})
	expect(t, w, http.StatusUnprocessableEntity, `id="agent-image-model-error"`, "doesn&#39;t make images")
	// None clears it; a form without the field leaves it alone.
	w = e.post("/agents/flyers", e.alex, url.Values{"name": {"Flyers"}, "handle": {"flyers"}, "image_model": {""}, "scopes": {"rooms:read", "messages:write"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("clear: %d %s", w.Code, w.Body.String())
	}
	if a, _ := e.st.AgentByRef(ctx, "flyers"); a.ImageModel != "" {
		t.Errorf("not cleared: %q", a.ImageModel)
	}
}

// Without OpenRouter, the picker offers None and says why, and keeps a
// saved image model as custom so saving doesn't drop it.
func TestAgentFormImageModelOffline(t *testing.T) {
	e := newEnv(t)
	expect(t, e.get("/agents/new", e.alex), 200, `<option value="">None</option>`, "OpenRouter&#39;s image models can&#39;t be listed now")
	f := agentForm{ImageModel: "openrouter/google/gemini-3.1-flash-image-preview"}
	f.fillImageModels(nil, "x")
	if f.CustomImageModel != f.ImageModel || len(f.ImageGroups) != 0 {
		t.Errorf("%+v", f)
	}
	v, w := 30.0, 3.0
	gs, n := imageModelGroups([]api.ModelEntry{{ID: "openrouter/google/a", Name: "Google: A", Released: "2026-01-01", ImagePrice: &openrouter.ImagePrice{Output: &v}},
		{ID: "openrouter/google/b", Name: "B", Released: "2026-06-01", Price: &api.ModelCost{Input: 0, Output: 0}},
		{ID: "openrouter/google/c", Name: "C", Released: "2026-03-01", Price: &api.ModelCost{Input: 0, Output: 0}, ImagePrice: &openrouter.ImagePrice{Output: &w}}}, "openrouter/google/a")
	if n != 3 || len(gs) != 1 || gs[0].Label != "OpenRouter · google" || gs[0].Models[0].Label != "B — free" || gs[0].Models[1].Label != "C · images $3/M tok" ||
		gs[0].Models[2].Label != "A · images $30/M tok" || !gs[0].Models[2].Selected {
		t.Errorf("groups %+v", gs)
	}
}

func TestImageFilterScript(t *testing.T) {
	e := newEnv(t)
	expect(t, e.get("/static/js/agora.js", e.alex), 200, "select[data-image-model]", "'Filter image models'", "[data-image-models]")
}
