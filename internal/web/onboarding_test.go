package web

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

// A new person's guided start (0106): finishing Welcome makes the starter
// room, which opens first and shows the Getting started card; the setup
// agent is made with one button and joins it. People who were members
// before never get a starter room.
func TestStarterRoomOnWelcome(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	// An existing member: no starter room, ever.
	e.createRoom(e.alex, "Studio")
	if id, err := e.st.StarterRoomOf(ctx, e.alex.ID); err != nil || id != "" {
		t.Fatalf("existing member's starter room %q %v", id, err)
	}

	nia, err := e.st.UpsertMember(ctx, "sub-nia", "nia@example.org", "Nia", "")
	if err != nil {
		t.Fatal(err)
	}
	w := e.post("/welcome", nia, url.Values{"name": {"Nia"}, "handle": {"nia"}})
	if w.Code != 303 || w.Header().Get("Location") != "/" {
		t.Fatalf("welcome: %d %q", w.Code, w.Header().Get("Location"))
	}
	id, err := e.st.StarterRoomOf(ctx, nia.ID)
	if err != nil || id == "" {
		t.Fatalf("no starter room: %v", err)
	}
	// Home opens it: it is her only room.
	w = e.get("/", nia)
	if w.Code != 302 || w.Header().Get("Location") != "/r/getting-started" {
		t.Fatalf("home: %d %q", w.Code, w.Header().Get("Location"))
	}
	body := expect(t, e.get("/r/getting-started", nia), 200, "data-onboarding", "Getting started", "0 of 3 done",
		"curl -fsSL "+testBase+"/install | sh", "Create your setup agent", "@setup please set up the personal team",
		`href="/r/getting-started/pins"`, `href="/docs/standard-teams"`)
	if strings.Contains(body, `action="/agents/new/setup"`) {
		t.Error("the card offers the setup agent before a computer is connected")
	}
	if strings.Contains(body, "Nothing here yet.") {
		t.Error("the starter room shows the empty state under the card")
	}
	expect(t, e.get("/r/getting-started/pins", nia), 200, "Step 1: Connect a computer.", "Step 3: Ask for a team.")

	// Another person in her room sees no card; nor does she in other rooms.
	e.addMember("getting-started", nia, e.alex)
	if b := expect(t, e.get("/r/getting-started", e.alex), 200); strings.Contains(b, "data-onboarding") {
		t.Error("someone else sees her Getting started card")
	}
	other := e.createRoom(nia, "Groceries")
	if b := expect(t, e.get("/r/"+other, nia), 200); strings.Contains(b, "data-onboarding") {
		t.Error("the card shows outside the starter room")
	}

	// The setup agent page waits for a computer (0213): its app and model
	// depend on what that has.
	if b := expect(t, e.get("/agents/new/setup", nia), 200, "First connect a computer", "#getting-started", "agents:manage", "curl -fsSL "+testBase+"/install | sh"); strings.Contains(b, "<form method=\"post\" action=\"/agents/new/setup\"") {
		t.Error("the button shows with no computer")
	}
	if h := e.get("/agents/new/setup", nia).Header().Get("Refresh"); !strings.HasPrefix(h, "10;") {
		t.Errorf("Refresh %q", h)
	}
	// Connecting: starter agents are unticked, and the setup agent is next.
	device, code := e.newConnect("opencode")
	if b := expect(t, e.get("/connect?code="+code, nia), 200, "Next, you create your <strong>setup agent</strong>", "Create agents yourself instead"); strings.Contains(b, "checked>") {
		t.Error("a starter agent is ticked for a new person")
	}
	e.post("/connect", nia, url.Values{"code": {code}, "action": {"approve"}})
	if b := expect(t, e.get("/connect?code="+code, nia), 200, `href="/agents/new/setup"`, "Create the setup agent"); strings.Contains(b, "Your agents") {
		t.Error("the connected page offers more than the next step")
	}
	st, out := e.poll(device)
	if st != 200 || out["setup_url"] != testBase+"/agents/new/setup" {
		t.Fatalf("poll: %d %v", st, out)
	}
	keys, err := e.st.ListKeys(ctx, nia.ID)
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys %v %v", keys, err)
	}
	report := func(rts string) {
		if err := e.st.RunnerHeartbeat(ctx, keys[0].ID, nia.ID, "pi", "pi.lan", "kolo v1", []byte(rts)); err != nil {
			t.Fatal(err)
		}
	}
	report(`{}`)
	expect(t, e.get("/agents/new/setup", nia), 200, "Waiting for your computer")
	report(`{"opencode":{"models":["opencode/hy4-flash-free"]}}`)
	expect(t, e.get("/r/getting-started", nia), 200, "1 of 3 done", `action="/agents/new/setup"`)
	if w := e.get("/agents/new/setup", nia); w.Header().Get("Refresh") != "" || !strings.Contains(w.Body.String(), "<strong>Hy4 Flash</strong>") {
		t.Errorf("ready: Refresh %q %s", w.Header().Get("Refresh"), clip(w.Body.String()))
	}
	w = e.post("/agents/new/setup", nia, url.Values{})
	if w.Code != 303 || w.Header().Get("Location") != "/r/getting-started" {
		t.Fatalf("create setup agent: %d %q %s", w.Code, w.Header().Get("Location"), clip(w.Body.String()))
	}
	expect(t, e.get("/r/getting-started", nia), 200, "2 of 3 done", `href="/agents/setup"`, "@setup</a> is in this room", "<code>@setup please set up the personal team</code>")
	expect(t, e.get("/agents/new/setup", nia), 200, "You have one:", "@setup")
	// Again: the API's refusal, on the page.
	expect(t, e.post("/agents/new/setup", nia, url.Values{}), 422, "already have a setup agent")

	// Welcome happens once, so the starter room does too.
	if w := e.post("/welcome", nia, url.Values{"name": {"Nia"}, "handle": {"nia"}}); w.Code != 303 {
		t.Fatalf("welcome again: %d", w.Code)
	}
	if id2, _ := e.st.StarterRoomOf(ctx, nia.ID); id2 != id {
		t.Fatalf("starter room changed %q → %q", id, id2)
	}
}

// The setup agent page names what it will run on (0212).
func TestSetupAgentPageModel(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	k, err := e.st.CreateKey(ctx, store.NewKey{MemberID: e.alex.ID, Label: "pi", Hash: []byte("h-pi-0123456789abcdef0123456789"), Hint: "agora_p", Scopes: []string{"agents:run"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ runtimes, want, not string }{
		{`{"opencode":{"models":["opencode/big-pickle","opencode/deepseek-v4.1-flash-free"]}}`, "<strong>DeepSeek V4.1 Flash</strong>", "may keep it"},
		{`{"opencode":{"models":["opencode/muse-ember-1.1-free"]}}`, "but may keep it for a while", "may be used to improve"},
		{`{"opencode":{"models":["opencode/big-pickle"]}}`, "may be used to improve that model", "train on"},
		{`{"opencode":{"models":["openrouter/a/b"]}}`, "with OpenCode and its default model", "free model"},
		{`{"claude":{"models":["sonnet"]},"opencode":{"models":["opencode/big-pickle"]}}`, "with Claude Code (Sonnet)", "OpenCode"},
	} {
		if err := e.st.RunnerHeartbeat(ctx, k.ID, e.alex.ID, "pi", "pi.lan", "kolo v1", []byte(c.runtimes)); err != nil {
			t.Fatal(err)
		}
		if b := expect(t, e.get("/agents/new/setup", e.alex), 200, c.want); strings.Contains(b, c.not) {
			t.Errorf("%s: the page says %q", c.runtimes, c.not)
		}
	}
}
