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
	"strings"
	"testing"
	"time"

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
		`data-models-for="opencode"><optgroup label="lmstudio">`, `name="role"`, "The router uses it to pick who answers", `<option value="xhigh">`, `value="agents:manage"`, "Full access runs every command")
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
	if _, err := e.st.PostMessage(ctx, store.Post{RoomID: rm.ID, AuthorID: ag.ID, KeyLabel: "run-1a2b", Body: "Bisect done."}, store.DefaultLimits); err != nil {
		t.Fatal(err)
	}
	body = expect(t, e.get("/r/"+slug, e.alex), 200, "Bisect done.", `<span class="msg-author">Elliot Ross</span><span class="via">`, ">agent</span>", "avatar-agent", "data-agent-work")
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
	gs := groupModels([]string{"opus", "openrouter/b", "lmstudio/z", "anthropic/x", "lmstudio/a", "sonnet"}, "lmstudio/z")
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
	want := ":opus,sonnet|lmstudio:lmstudio/a,lmstudio/z*|anthropic:anthropic/x|openrouter:openrouter/b"
	if strings.Join(got, "|") != want {
		t.Errorf("got %s", strings.Join(got, "|"))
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
