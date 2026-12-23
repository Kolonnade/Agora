package api_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type meOnboarding struct {
	Onboarding api.Onboarding `json:"onboarding"`
}

// The starter room (0106): made once, with the steps pinned in order and
// no notices, on the person's Ground floor; GET /api/v1/me follows the
// stages; a hosted agent sees its owner's.
func TestStarterRoomAndOnboarding(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	nia := e.Member("nia")
	n := e.As(nia)
	me := func(c *tu.Client) api.Onboarding {
		t.Helper()
		var out meOnboarding
		c.Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK).JSON(t, &out)
		return out.Onboarding
	}
	o := me(n)
	if o.Stage != store.StageConnect || !o.GettingStarted || o.StarterRoom != nil || o.SetupAgent != nil ||
		o.InstallCommand != "curl -fsSL "+e.URL+"/install | sh" || !strings.HasSuffix(o.Teams, "/docs/standard-teams") {
		t.Fatalf("new person %+v", o)
	}

	var out struct {
		Room    store.Room `json:"room"`
		Created bool       `json:"created"`
	}
	n.Do("POST", "/api/v1/me/starter-room", nil).Expect(t, http.StatusCreated).JSON(t, &out)
	rm := out.Room
	if !out.Created || rm.Name != "Getting started" || rm.Role != "owner" {
		t.Fatalf("starter room %+v", out)
	}
	n.Do("POST", "/api/v1/me/starter-room", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Created || out.Room.ID != rm.ID {
		t.Fatalf("again %+v", out)
	}
	var pins struct {
		Pins []store.Pin `json:"pins"`
	}
	n.Do("GET", "/api/v1/rooms/"+rm.Slug+"/pins", nil).Expect(t, http.StatusOK).JSON(t, &pins)
	want := []string{"**Welcome to Agora.**", "**Step 1: Connect a computer.**", "**Step 2: Create your setup agent.**", "**Step 3: Ask for a team.**", "**What you can do with rooms.**"}
	if len(pins.Pins) != len(want) {
		t.Fatalf("%d pins", len(pins.Pins))
	}
	for i, p := range pins.Pins {
		if !strings.HasPrefix(p.Body, want[i]) || p.Kind != "note" {
			t.Fatalf("pin %d: %.60q", i, p.Body)
		}
	}
	if !strings.Contains(pins.Pins[1].Body, "curl -fsSL "+e.URL+"/install | sh") || !strings.Contains(pins.Pins[2].Body, e.URL+"/agents/new/setup") {
		t.Fatalf("steps lack the command or the link: %q %q", pins.Pins[1].Body, pins.Pins[2].Body)
	}
	for _, p := range pins.Pins {
		for _, jargon := range []string{"MCP", "scope", "worktree", "API key"} {
			if strings.Contains(p.Body, jargon) {
				t.Errorf("a starter note says %q: %.80q", jargon, p.Body)
			}
		}
	}
	var msgs struct {
		Messages []store.Message `json:"messages"`
	}
	n.Do("GET", "/api/v1/rooms/"+rm.Slug+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &msgs)
	if len(msgs.Messages) != 0 {
		t.Fatalf("the starter room has messages: %+v", msgs.Messages)
	}
	var floors struct {
		Floors []struct {
			Ground bool `json:"ground"`
			Rooms  int  `json:"rooms"`
		} `json:"floors"`
	}
	n.Do("GET", "/api/v1/me/floors", nil).Expect(t, http.StatusOK).JSON(t, &floors)
	if len(floors.Floors) != 1 || !floors.Floors[0].Ground || floors.Floors[0].Rooms != 1 {
		t.Fatalf("floors %+v", floors)
	}
	// The starter room is not a room of their own: still getting started.
	if o = me(n); !o.GettingStarted || o.StarterRoom == nil || *o.StarterRoom != rm.Slug || o.Rooms != 0 {
		t.Fatalf("with the starter room %+v", o)
	}
	other := e.Room(nia, "Groceries")
	if o = me(n); o.GettingStarted || o.Rooms != 1 || o.Stage != store.StageConnect {
		t.Fatalf("with a room %+v", o)
	}

	// A person's key with rooms:create can make it too; agents never.
	sam := e.Member("sam")
	_, sk := e.Key(sam, api.KeyRequest{Label: "cli", Preset: "agent"})
	if r := e.Bearer(sk).Do("POST", "/api/v1/me/starter-room", nil); r.Status != http.StatusForbidden || r.ErrCode() != "missing_scope" {
		t.Fatalf("without rooms:create: %d %s", r.Status, r.Body)
	}

	// The setup agent: one step, a runner's runtime, the starter room.
	_, rs := e.Key(nia, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"codex": map[string]any{"version": "1"}}}).Expect(t, http.StatusOK)
	if o = me(n); o.Stage != store.StageSetupAgent || o.Runners != 1 || o.RunnersOnline != 1 || !strings.Contains(o.Next, "/agents/new/setup") {
		t.Fatalf("with a runner %+v", o)
	}
	if o = me(runner); o.Stage != store.StageSetupAgent {
		t.Fatalf("the runner key sees %+v", o)
	}
	n.Do("POST", "/api/v1/agents/setup", map[string]any{"runtime": "nope"}).Expect(t, http.StatusBadRequest)
	var made struct {
		Agent store.Agent `json:"agent"`
		Room  string      `json:"room"`
	}
	n.Do("POST", "/api/v1/agents/setup", nil).Expect(t, http.StatusCreated).JSON(t, &made)
	ag := made.Agent
	if ag.Handle != "setup" || ag.Runtime != "codex" || ag.Effort != "medium" || ag.Access != "workspace" || ag.MentionPolicy != "owner_only" ||
		ag.Role != api.SetupAgentRole || !strings.Contains(ag.Instructions, "standard-teams") || made.Room != rm.Slug {
		t.Fatalf("setup agent %+v in %q", ag, made.Room)
	}
	if slices.Contains(ag.Scopes, "prefs:write") || slices.Contains(ag.Scopes, "agents:run") || len(ag.Scopes) != len(api.SetupAgentScopes()) {
		t.Fatalf("setup scopes %v", ag.Scopes)
	}
	for _, s := range []string{"rooms:create", "rooms:manage", "rooms:delete", "teams:manage", "teams:instruct", "agents:manage", "artifacts:share", "assets:write"} {
		if !slices.Contains(ag.Scopes, s) {
			t.Fatalf("setup scopes lack %s: %v", s, ag.Scopes)
		}
	}
	var members struct {
		Members []store.Member `json:"members"`
	}
	n.Do("GET", "/api/v1/rooms/"+rm.Slug+"/members", nil).Expect(t, http.StatusOK).JSON(t, &members)
	if !slices.ContainsFunc(members.Members, func(m store.Member) bool { return m.Handle == "setup" }) {
		t.Fatalf("the setup agent is not in the starter room: %+v", members.Members)
	}
	if o = me(n); o.Stage != store.StageBuildTeam || o.SetupAgent == nil || *o.SetupAgent != "setup" || !strings.Contains(o.Next, "#"+rm.Slug) {
		t.Fatalf("with the setup agent %+v", o)
	}
	if r := n.Do("POST", "/api/v1/agents/setup", nil); r.Status != http.StatusConflict || r.ErrCode() != "setup_agent_exists" {
		t.Fatalf("a second setup agent: %d %s", r.Status, r.Body)
	}

	// Sam's is setup-sam: handles are global.
	s := e.As(sam)
	made.Room = ""
	s.Do("POST", "/api/v1/agents/setup", map[string]any{"runtime": "claude"}).Expect(t, http.StatusCreated).JSON(t, &made)
	if made.Agent.Handle != "setup-sam" || made.Agent.Model != "claude-sonnet-5-5" || made.Room != "" {
		t.Fatalf("sam's setup agent %+v in %q", made.Agent, made.Room)
	}

	// Only OpenCode, with no provider set up: a free model that doesn't
	// train on what people write (0212), unless they ask for another.
	for i, c := range []struct {
		models      []string
		ask, want   string
		free, train bool
	}{
		{models: []string{"opencode/big-pickle", "opencode/hy4-flash-free", "opencode/deepseek-v4.1-flash-free"}, want: "opencode/deepseek-v4.1-flash-free", free: true},
		{models: []string{"opencode/big-pickle", "opencode/hy4-flash-free"}, want: "opencode/hy4-flash-free", free: true},
		{models: []string{"opencode/big-pickle", "opencode/new-free"}, train: true},
		{models: []string{"opencode/deepseek-v4.1-flash-free", "openrouter/a/b"}},
		{models: []string{"opencode/deepseek-v4.1-flash-free"}, ask: "opencode/x", want: "opencode/x", free: true},
		{},
	} {
		m := e.Member(fmt.Sprintf("oc%d", i))
		_, rs := e.Key(m, api.KeyRequest{Label: "pi", Preset: "runner"})
		e.Bearer(rs).Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "pi", "runtimes": map[string]any{"opencode": map[string]any{"version": "2.6.7", "models": c.models}}}).Expect(t, http.StatusOK)
		if ch := api.SetupChoiceFor(t.Context(), e.Store, m.ID, ""); ch.Runtime != "opencode" || !ch.Found || (ch.Free != nil) != c.free || ch.Trains != c.train {
			t.Errorf("%v: choice %+v", c.models, ch)
		}
		var in any
		if c.ask != "" {
			in = map[string]any{"model": c.ask}
		}
		e.As(m).Do("POST", "/api/v1/agents/setup", in).Expect(t, http.StatusCreated).JSON(t, &made)
		if made.Agent.Runtime != "opencode" || made.Agent.Model != c.want {
			t.Errorf("%v: made with %s %q, want %q", c.models, made.Agent.Runtime, made.Agent.Model, c.want)
		}
	}

	// A team: done.
	e.Team(nia, other)
	if o = me(n); o.Stage != store.StageDone || o.Next != "" {
		t.Fatalf("with a team %+v", o)
	}
}
