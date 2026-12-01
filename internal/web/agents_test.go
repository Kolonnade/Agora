package web

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
)

func testPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for x := 0; x < 40; x++ {
		for y := 0; y < 30; y++ {
			img.Set(x, y, color.RGBA{156, 66, 34, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// postFile posts a multipart form with one file field named "avatar".
func (e *env) postFile(path string, m store.Member, data []byte, ct string) *httptest.ResponseRecorder {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	h := make(map[string][]string)
	h["Content-Disposition"] = []string{`form-data; name="avatar"; filename="a.png"`}
	h["Content-Type"] = []string{ct}
	fw, _ := mw.CreatePart(h)
	_, _ = fw.Write(data)
	_ = mw.Close()
	base := e.ui.cfg.BaseURL
	r := httptest.NewRequest("POST", base+path, &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("Origin", base)
	r.Header.Set("X-Test-Member", m.ID)
	r = r.WithContext(context.WithValue(r.Context(), ctxMember{}, m.ID))
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func TestAgents(t *testing.T) {
	e := newEnvWith(t, envOpts{AllowShared: true})
	ctx := context.Background()
	slug := e.createRoom(e.alex, "studio")
	e.addMember(slug, e.alex, e.mina)

	expect(t, e.get("/agents", e.alex), 200, "You have no agents yet.", `href="/agents/new"`)
	body := expect(t, e.get("/agents/new", e.alex), 200, "New agent", `name="runtime"`, `<option value="claude"`, `<option value="codex"`,
		`<select class="select select-mono" id="agent-model" name="model"`, `<option value="">Default</option>`, `<option value="claude-opus-5-5">`,
		`data-models-for="opencode"></select>`, `name="role"`, "The router uses it to pick who answers", `<option value="xhigh">`, `value="agents:manage"`, "Full access runs every command")
	if strings.Contains(body, `value="agents:run"`) {
		t.Error("agents:run offered as an agent scope")
	}
	// agents:avatar (0047) is offered and ticked by default for a new agent,
	// and offered, unticked by the agent preset, for keys.
	for _, want := range []string{`value="agents:avatar" checked`, "itself and its owner&#39;s other agents"} {
		if !strings.Contains(body, want) {
			t.Errorf("new agent form lacks %q", want)
		}
	}
	if strings.Contains(body, `value="agents:manage" checked`) {
		t.Error("agents:manage ticked by default")
	}
	expect(t, e.get("/settings/keys", e.alex), 200, `value="agents:avatar"`, "Set and remove the avatars of the agents the member owns")

	// Errors keep the form.
	expect(t, e.post("/agents", e.alex, url.Values{"name": {""}, "handle": {"x"}}), 422, "Enter a name for the agent.")
	expect(t, e.post("/agents", e.alex, url.Values{"name": {"Elliot"}, "handle": {"Bad Handle!"}, "runtime": {"claude"}}), 422, `id="agent-handle-error"`, `value="Elliot"`)

	w := e.post("/agents", e.alex, url.Values{"name": {"Elliot"}, "handle": {"elliot"}, "role": {"Top engineer: code, bugs and reviews."}, "runtime": {"claude"}, "model": {"opus"}, "effort": {"high"},
		"instructions": {"Be brief."}, "access": {"workspace"}, "mention_policy": {"room"}, "scopes": {"rooms:read", "messages:write"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/agents/elliot?done=created" {
		t.Fatalf("create: %d %s %s", w.Code, w.Header().Get("Location"), clip(w.Body.String()))
	}
	expect(t, e.get("/agents/elliot?done=created", e.alex), 200, "Agent created.", "@elliot", "runner offline", `value="high" selected`, `<option value="opus" selected>`, `value="Top engineer: code, bugs and reviews."`,
		"Be brief.", "Not in any rooms yet.", "No runs yet.", "Delete agent", "Disable agent")
	expect(t, e.get("/agents", e.alex), 200, "Elliot", `<div class="agent-role">Top engineer: code, bugs and reviews.</div>`, "model <span class=\"mono\">opus</span>", "effort <span class=\"mono\">high</span>", "runner offline")

	// Edit.
	w = e.post("/agents/elliot", e.alex, url.Values{"name": {"Elliot Ross"}, "handle": {"elliot"}, "role": {"Top engineer: code, bugs and reviews."}, "runtime": {"codex"}, "model": {"gpt-5.5"},
		"access": {"full"}, "mention_policy": {"owner"}, "shared": {"1"}, "scopes": {"rooms:read"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("update: %d %s", w.Code, clip(w.Body.String()))
	}
	body = expect(t, e.get("/agents/elliot", e.alex), 200, "Elliot Ross", `<option value="gpt-5.5" selected data-custom>gpt-5.5 (custom)</option>`, `value="Top engineer: code, bugs and reviews."`, `value="full" data-access checked`, `name="shared" value="1" checked`)
	if strings.Contains(body, `data-access-warning hidden`) {
		t.Error("full access warning hidden while full is chosen")
	}

	// Rooms: add from the agent page, then it shows in the room's members.
	rm, _ := e.st.RoomFor(ctx, slug, e.alex.ID)
	w = e.post("/agents/elliot/rooms", e.alex, url.Values{"room": {rm.ID}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("add to room: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/agents/elliot", e.alex), 200, `href="/r/studio"`, "Remove from room")
	e.post("/r/"+slug+"/messages", e.mina, url.Values{"body": {"@elliot look at this"}})
	expect(t, e.get("/r/"+slug, e.alex), 200, `<span class="mention mention-agent">@elliot</span>`)
	expect(t, e.get("/r/"+slug+"/settings", e.mina), 200, `href="/agents/elliot"`, `<span class="via">`, "owned by Alex Rivera")

	// Mina sees the shared agent, read-only, without runs or settings form.
	body = expect(t, e.get("/agents", e.mina), 200, "Shared with you", "Elliot Ross", "owned by")
	body = expect(t, e.get("/agents/elliot", e.mina), 200, "Only its owner can change these.")
	for _, s := range []string{"Delete agent", "Recent runs", `data-agent-form`} {
		if strings.Contains(body, s) {
			t.Errorf("non-owner sees %q", s)
		}
	}

	// Avatar without script.
	w = e.postFile("/agents/elliot/avatar", e.alex, testPNG(t), "image/png")
	if w.Code != http.StatusSeeOther {
		t.Fatalf("avatar: %d %s", w.Code, clip(w.Body.String()))
	}
	body = expect(t, e.get("/agents/elliot?done=avatar", e.alex), 200, "Avatar updated.", `form="avatar-remove" data-avatar-remove-btn`, "Change the picture")
	if !strings.Contains(body, `<img src="/api/v1/members/`) {
		t.Error("no avatar image")
	}
	expect(t, e.postFile("/agents/elliot/avatar", e.alex, []byte("not an image"), "text/plain"), 422, "The image was not uploaded.")
	if w := e.post("/agents/elliot/avatar/remove", e.alex, url.Values{}); w.Code != http.StatusSeeOther {
		t.Fatalf("remove avatar: %d", w.Code)
	}

	// A message by the agent shows its badge and no "via".
	ag, err := e.st.MemberByHandleOrEmail(ctx, "elliot")
	if err != nil {
		t.Fatal(err)
	}
	bisect, err := e.st.PostMessage(ctx, store.Post{RoomID: rm.ID, AuthorID: ag.ID, KeyLabel: "run-1a2b", Body: "Bisect done."}, store.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	body = expect(t, e.get("/r/"+slug, e.alex), 200, "Bisect done.", `<span class="msg-author">Elliot Ross</span><span class="via">`, ">agent</span>", "avatar-agent", "data-agent-work",
		// Its owner may delete it (0129).
		"Delete @elliot&#39;s message?", "/m/"+bisect.ID+"/delete")
	if w := e.post("/r/"+slug+"/m/"+bisect.ID+"/delete", e.alex, url.Values{}); w.Code != http.StatusSeeOther {
		t.Fatalf("delete the agent's message: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/r/"+slug, e.alex), 200, "This message was deleted.")
	if strings.Contains(body, "run-1a2b") {
		t.Error("agent post shows its run token label")
	}

	// Disable, enable, delete.
	if w := e.post("/agents/elliot/status", e.alex, url.Values{"status": {"disabled"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("disable: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/agents/elliot?done=disabled", e.alex), 200, "Agent disabled.", "This agent is disabled.", "Enable agent")
	if w := e.post("/agents/elliot/status", e.alex, url.Values{"status": {"active"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("enable: %d", w.Code)
	}
	expect(t, e.post("/agents/elliot/delete", e.mina, url.Values{}), 403)
	if w := e.post("/agents/elliot/delete", e.alex, url.Values{}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/agents?done=deleted" {
		t.Fatalf("delete: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/agents?done=deleted", e.alex), 200, "Agent deleted.")
}

func TestAddAgentInRoom(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "bench")
	e.addMember(slug, e.alex, e.mina)
	expect(t, e.get("/r/"+slug, e.alex), 200, "Add an agent", `href="/r/bench/settings#s-agents"`, "Or create an API key")
	// Mina owns two agents and adds both to Alex's room in one go.
	for _, h := range []string{"fizz", "buzz"} {
		w := e.post("/agents", e.mina, url.Values{"name": {strings.ToUpper(h[:1]) + h[1:]}, "handle": {h}, "runtime": {"opencode"}, "scopes": {"rooms:read", "messages:write"}})
		if w.Code != http.StatusSeeOther {
			t.Fatalf("create: %d %s", w.Code, clip(w.Body.String()))
		}
	}
	expect(t, e.get("/r/"+slug+"/settings", e.mina), 200, `id="s-agents"`, `name="member" value="fizz"`, `name="member" value="buzz"`, "Add all 2")
	expect(t, e.post("/r/"+slug+"/members", e.mina, url.Values{"kind": {"agent"}}), 422, "Choose at least one agent.")
	w := e.post("/r/"+slug+"/members", e.mina, url.Values{"kind": {"agent"}, "all": {"1"}})
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "done=agents-added") {
		t.Fatalf("add agents: %d %s %s", w.Code, w.Header().Get("Location"), clip(w.Body.String()))
	}
	expect(t, e.get("/r/"+slug+"/settings?done=agents-added", e.alex), 200, "Agents added.", "Fizz", "Buzz", "owned by Mina Okafor")
	// Alex has no agents of his own and theirs are not shared: nothing to add.
	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, "Every agent you can add is already in this room.")
	// The empty state suggests mentioning one that is here.
	expect(t, e.get("/r/"+slug, e.alex), 200, `<span class="mention mention-agent">@`, "Add more agents")
}

func TestProfileAvatar(t *testing.T) {
	e := newEnv(t)
	expect(t, e.get("/settings/profile", e.alex), 200, "Profile", "@alex", "Upload avatar", `data-api="/api/v1/me/avatar"`)
	w := e.postFile("/settings/profile/avatar", e.alex, testPNG(t), "image/png")
	if w.Code != http.StatusSeeOther {
		t.Fatalf("avatar: %d %s", w.Code, clip(w.Body.String()))
	}
	body := expect(t, e.get("/settings/profile?done=avatar", e.alex), 200, "Avatar updated.", `form="avatar-remove" data-avatar-remove-btn`, "Change the picture")
	if n := strings.Count(body, `<img src="/api/v1/members/`+e.alex.ID+`/avatar`); n < 2 {
		t.Errorf("avatar image shown %d times, want the editor and the sidebar", n)
	}
	// Messages show it.
	slug := e.createRoom(e.alex, "pics")
	e.post("/r/"+slug+"/messages", e.alex, url.Values{"body": {"hi"}})
	expect(t, e.get("/r/"+slug, e.alex), 200, `<span class="avatar" aria-hidden="true"><img src="/api/v1/members/`+e.alex.ID+`/avatar`)
	if w := e.post("/settings/profile/avatar/remove", e.alex, url.Values{}); w.Code != http.StatusSeeOther {
		t.Fatalf("remove: %d", w.Code)
	}
	body = expect(t, e.get("/settings/profile", e.alex), 200)
	if strings.Contains(body, "data-avatar-remove-btn") || !strings.Contains(body, "Add a picture") {
		t.Error("remove offered with no avatar")
	}
}

func TestRunnerKey(t *testing.T) {
	e := newEnv(t)
	expect(t, e.get("/settings/keys", e.alex), 200, `value="runner"`, `data-scopes="agents:run"`)
	expect(t, e.post("/settings/keys", e.alex, url.Values{"label": {"mini"}, "preset": {"runner"}}), 200,
		"kolo config set --profile mini --url http://agora.test --key agora_", "kolo runner --profile mini")
}

func TestDecodeRuntimes(t *testing.T) {
	rs := decodeRuntimes([]byte(`{"runtimes":[{"id":"claude","name":"Claude Code","models":["opus"],"efforts":["low","high"],"default_effort":"high"},{"id":"codex","name":"Codex"}],
		"runners":[{"name":"mini","online":true,"runtimes":{"claude":{"version":"2"}}},{"online":false,"runtimes":{"codex":{}}}]}`))
	if len(rs) != 2 || rs[0].Name != "claude" || rs[0].Label != "Claude Code" || !rs[0].Online || rs[1].Online || rs[0].DefaultEffort != "high" {
		t.Fatalf("%+v", rs)
	}
	if localAvatar("//evil.example/x") != "" || localAvatar("https://x/y") != "" || localAvatar("/api/v1/members/1/avatar?v=2") == "" {
		t.Error("localAvatar")
	}
}

func TestGroupModels(t *testing.T) {
	gs := groupModels([]string{"opus", "openrouter/b", "lmstudio/z", "anthropic/x", "lmstudio/a", "sonnet"}, nil, "lmstudio/z")
	var got []string
	for _, g := range gs {
		var ms []string
		for _, m := range g.Models {
			v := m.Value
			if m.Selected {
				v += "*"
			}
			ms = append(ms, v)
		}
		got = append(got, g.Label+":"+strings.Join(ms, ","))
	}
	want := ":opus,sonnet|lmstudio:lmstudio/a,lmstudio/z*|anthropic:anthropic/x|OpenRouter · b:openrouter/b"
	if strings.Join(got, "|") != want {
		t.Errorf("got %s", strings.Join(got, "|"))
	}
}

// OpenRouter models are grouped by author, newest first, labelled with name,
// context and price (0093).
func TestGroupOpenRouterModels(t *testing.T) {
	cost := func(in, out float64) *api.ModelCost { return &api.ModelCost{Input: in, Output: out} }
	info := map[string]api.ModelInfo{
		"openrouter/~anthropic/claude-fable-latest": {Name: "Claude Fable Latest", Context: 1000000, Cost: cost(8, 40), Released: "2026-06-09"},
		"openrouter/anthropic/claude-haiku-5.5":     {Name: "Claude Haiku 5.5", Context: 1000000, Cost: cost(0.1, 0.5), Released: "2026-10-07"},
		"openrouter/anthropic/claude-sonnet-5.5":    {Name: "Claude Sonnet 5.5", Context: 1000000, Cost: cost(2, 10), Released: "2026-09-28"},
		"openrouter/~z-ai/glm-latest":               {Name: "GLM Latest", Context: 1048576, Cost: cost(0.0699, 1.4), Released: "2026-08-19"},
		"openrouter/google/gemma-4-31b-it:free":     {Name: "Gemma 4 31B (free)", Context: 262144, Cost: cost(0, 0), Released: "2026-04-02"},
		"openrouter/qwen/qwen3.6-27b":               {Name: "Qwen3.6 27B", Context: 262144, Cost: cost(0.32, 3.2)},
	}
	models := []string{"openrouter/~z-ai/glm-latest", "openrouter/anthropic/claude-sonnet-5.5", "lmstudio/qwen/qwen3.6-27b", "openrouter/qwen/qwen3.6-27b",
		"openrouter/anthropic/claude-haiku-5.5", "openrouter/google/gemma-4-31b-it:free", "openrouter/~anthropic/claude-fable-latest",
		"openrouter/anthropic/unknown", "opencode/big-pickle"}
	var got []string
	for _, g := range groupModels(models, info, "openrouter/anthropic/claude-sonnet-5.5") {
		var ms []string
		for _, m := range g.Models {
			v := m.Label
			if m.Selected {
				v += "*"
			}
			ms = append(ms, v)
		}
		got = append(got, g.Label+": "+strings.Join(ms, ", "))
	}
	want := []string{
		"lmstudio: lmstudio/qwen/qwen3.6-27b",
		"opencode: opencode/big-pickle",
		"OpenRouter · anthropic: Claude Haiku 5.5 — 1M ctx · $0.1/$0.5, Claude Sonnet 5.5 — 1M ctx · $2/$10*, Claude Fable Latest — 1M ctx · $8/$40, openrouter/anthropic/unknown",
		"OpenRouter · google: Gemma 4 31B (free) — 262K ctx · free",
		"OpenRouter · qwen: Qwen3.6 27B — 262K ctx · $0.32/$3.2",
		"OpenRouter · z-ai: GLM Latest — 1M ctx · $0.07/$1.4",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for in, want := range map[int64]string{1000000: "1M", 1048576: "1M", 2000000: "2M", 1050000: "1.1M", 262144: "262K", 131072: "131K", 512: "512"} {
		if got := tokenCount(in); got != want {
			t.Errorf("tokenCount(%d) = %s, want %s", in, got, want)
		}
	}
	for in, want := range map[float64]string{8: "$8", 0.25: "$0.25", 11.0055: "$11.01", 0.0699: "$0.07", 0.044: "$0.044", 0.0025: "$0.0025"} {
		if got := dollars(in); got != want {
			t.Errorf("dollars(%v) = %s, want %s", in, got, want)
		}
	}
}

// The new-agent form shows the models a runner reports for OpenCode:
// lmstudio as before, OpenRouter grouped by author with names and prices
// (0093); with no runner there are no hardcoded OpenCode models.
func TestAgentFormOpenRouterModels(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	body := expect(t, e.get("/agents/new", e.alex), 200, `data-models-for="opencode"></select>`)
	if strings.Contains(body, `value="openrouter/`) {
		t.Error("OpenRouter models without a runner")
	}
	k, err := e.st.CreateKey(ctx, store.NewKey{MemberID: e.alex.ID, Label: "yoyo", Hash: []byte("h-yoyo-0123456789abcdef0123456789"),
		Hint: "agora_y", Scopes: []string{"agents:run"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.RunnerReport(ctx, k.ID, e.alex.ID, "yoyo", "yoyo.lan", "kolo v1", []byte(`{"opencode":{"version":"1.19.6","models_stale":true,
		"models":["lmstudio/qwen/qwen3.6-27b","openrouter/~anthropic/claude-fable-latest","openrouter/deepseek/deepseek-v4-pro"],
		"model_info":[{"id":"openrouter/~anthropic/claude-fable-latest","name":"Claude Fable Latest","context":1000000,"cost":{"input":8,"output":40}},
			{"id":"openrouter/deepseek/deepseek-v4-pro","name":"DeepSeek V4 Pro","context":1048576,"cost":{"input":0.9,"output":1.5}}]}}`),
		store.RunnerLoad{}); err != nil {
		t.Fatal(err)
	}
	expect(t, e.get("/agents/new", e.alex), 200,
		`data-models-for="opencode"><optgroup label="lmstudio"><option value="lmstudio/qwen/qwen3.6-27b">lmstudio/qwen/qwen3.6-27b</option></optgroup>`,
		`<optgroup label="OpenRouter · anthropic"><option value="openrouter/~anthropic/claude-fable-latest" title="openrouter/~anthropic/claude-fable-latest">Claude Fable Latest — 1M ctx · $8/$40</option></optgroup>`,
		`<optgroup label="OpenRouter · deepseek"><option value="openrouter/deepseek/deepseek-v4-pro" title="openrouter/deepseek/deepseek-v4-pro">DeepSeek V4 Pro — 1M ctx · $0.9/$1.5</option></optgroup>`,
		"the last list it had")
	// The chosen ID is saved unchanged, and selected again on edit.
	w := e.post("/agents", e.alex, url.Values{"name": {"Orbit"}, "handle": {"orbit"}, "runtime": {"opencode"}, "model": {"openrouter/~anthropic/claude-fable-latest"},
		"scopes": {"rooms:read", "messages:write"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	a, err := e.st.AgentByRef(ctx, "orbit")
	if err != nil {
		t.Fatal(err)
	}
	if a.Model != "openrouter/~anthropic/claude-fable-latest" {
		t.Errorf("model %q", a.Model)
	}
}

// TestModelFilterScript checks the agent form script is served: the filter
// rebuilds the model select from the hidden per-runtime lists.
func TestModelFilterScript(t *testing.T) {
	e := newEnv(t)
	body := expect(t, e.get("/agents/new", e.alex), 200, `data-models-for="claude"`, `data-models-for="codex"`, `data-models-for="opencode"`, `<span class="hint" id="agent-model-hint" data-model-hint>`)
	_ = body
	expect(t, e.get("/static/js/agora.js", store.Member{}), 200, "function rebuildModels(q)", "'Filter models'", "' of ' + total + ' models'", "span[data-model-hint]")
}

func TestSentence(t *testing.T) {
	for in, want := range map[string]string{"a model id": "A model id.", "lmstudio/… models run locally": "lmstudio/… models run locally.", "Done.": "Done.", "": ""} {
		if got := sentence(in); got != want {
			t.Errorf("sentence(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		300 * time.Millisecond: "under a second", 45 * time.Second: "45 seconds", 130 * time.Second: "2 minutes 10 seconds",
		15 * time.Minute: "15 minutes", 90 * time.Minute: "1 hour 30 minutes", 2 * time.Hour: "2 hours", 72 * time.Hour: "3 days",
	} {
		if got := duration(d); got != want {
			t.Errorf("duration(%v) = %q, want %q", d, got, want)
		}
	}
}

// TestRunViaHidden: a task claimed by an agent with its run token shows the
// agent badge, never the token's label.
func TestRunViaHidden(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	slug := e.createRoom(e.alex, "tasks-agent")
	rm, _ := e.st.RoomFor(ctx, slug, e.alex.ID)
	w := e.post("/agents", e.alex, url.Values{"name": {"Elliot"}, "handle": {"elliot"}, "runtime": {"claude"}, "scopes": {"rooms:read", "messages:write", "tasks:write"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", w.Code, clip(w.Body.String()))
	}
	e.post("/agents/elliot/rooms", e.alex, url.Values{"room": {rm.ID}})
	rc, err := e.ui.loadRoom(ctx, &viewer{M: e.alex}, slug)
	if err != nil {
		t.Fatal(err)
	}
	who := rc.who("elliot/run-two8l8ns")
	if who.Via != "" || !who.Agent || who.Name != "Elliot" {
		t.Errorf("who = %+v", who)
	}
	if w := rc.who("alex/fizz-mini"); w.Via != "fizz-mini" || w.Agent {
		t.Errorf("key who = %+v", w)
	}
	if w := rc.who("gone/run-abc123"); w.Via != "" {
		t.Errorf("unknown run who = %+v", w)
	}
}
