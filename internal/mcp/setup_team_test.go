package mcp_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// A new person's guided start, end to end at the API (0106): the starter
// room, a runner, the setup agent made in one step, and the setup agent
// building the personal team and the coding team from
// docs/standard-teams.md with the same MCP tools a real run uses, skipping
// the profiles whose runtime the runner lacks (it has claude and codex,
// not opencode).
func TestSetupAgentBuildsStandardTeams(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	nia := e.Member("nia")
	n := e.As(nia)

	type onboarding struct {
		Stage          string  `json:"stage"`
		GettingStarted bool    `json:"getting_started"`
		StarterRoom    *string `json:"starter_room"`
		SetupAgent     *string `json:"setup_agent"`
		Teams          int     `json:"teams"`
		Next           string  `json:"next"`
	}
	stage := func() onboarding {
		t.Helper()
		var me struct {
			Onboarding onboarding `json:"onboarding"`
		}
		n.Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK).JSON(t, &me)
		return me.Onboarding
	}
	if o := stage(); o.Stage != store.StageConnect || !o.GettingStarted || o.StarterRoom != nil || !strings.Contains(o.Next, "/install | sh") {
		t.Fatalf("new person %+v", o)
	}

	var sr struct {
		Room    store.Room `json:"room"`
		Created bool       `json:"created"`
	}
	n.Do("POST", "/api/v1/me/starter-room", nil).Expect(t, http.StatusCreated).JSON(t, &sr)
	starter := sr.Room.Slug
	if !sr.Created || sr.Room.Name != api.StarterRoomName {
		t.Fatalf("starter room %+v", sr)
	}

	_, rs := e.Key(nia, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{
		"claude": map[string]any{"version": "2"}, "codex": map[string]any{"version": "1"}}}).Expect(t, http.StatusOK)
	if o := stage(); o.Stage != store.StageSetupAgent || o.GettingStarted || o.StarterRoom == nil || *o.StarterRoom != starter {
		t.Fatalf("after connecting %+v", o)
	}

	var made struct {
		Agent store.Agent `json:"agent"`
		Room  string      `json:"room"`
	}
	n.Do("POST", "/api/v1/agents/setup", nil).Expect(t, http.StatusCreated).JSON(t, &made)
	setup := made.Agent
	if setup.Handle != "setup" || setup.Runtime != "claude" || setup.Model != "claude-sonnet-5-5" || setup.Access != "workspace" ||
		slices.Contains(setup.Scopes, "prefs:write") || !slices.Contains(setup.Scopes, "agents:manage") || made.Room != starter {
		t.Fatalf("setup agent %+v room %q", setup, made.Room)
	}
	if o := stage(); o.Stage != store.StageBuildTeam || !strings.Contains(o.Next, "@setup please set up the personal team") {
		t.Fatalf("after the setup agent %+v", o)
	}

	// Nia asks in the starter room; the runner claims the setup agent's run.
	n.Post(starter, "@setup please set up the personal team")
	var c struct {
		Run struct {
			Token string `json:"token"`
			Agent struct {
				Handle string `json:"handle"`
			} `json:"agent"`
		} `json:"run"`
	}
	runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c)
	if c.Run.Agent.Handle != "setup" || c.Run.Token == "" {
		t.Fatalf("claim %+v", c)
	}
	cs := connect(t, e, c.Run.Token)

	// It reads the standard teams and what the runner can run.
	if s := ok(t, call(t, cs, "get_agent_guide", map[string]any{"topic": "standard-teams"})); !strings.Contains(s, "## The personal team") ||
		!strings.Contains(s, "/docs/teams#recommended-roster-and-workflow)") {
		t.Fatalf("standard teams guide: %.300s", s)
	}
	if res := call(t, cs, "get_agent_guide", map[string]any{"topic": "nope"}); !res.IsError {
		t.Fatal("unknown guide topic accepted")
	}
	var rts struct {
		Runners []struct {
			Runtimes json.RawMessage `json:"runtimes"`
		} `json:"runners"`
	}
	if err := json.Unmarshal([]byte(ok(t, call(t, cs, "list_agent_runtimes", nil))), &rts); err != nil || len(rts.Runners) != 1 {
		t.Fatalf("runtimes %v %+v", err, rts)
	}
	var have map[string]any
	_ = json.Unmarshal(rts.Runners[0].Runtimes, &have)
	runs := func(rt string) bool { _, ok := have[rt]; return ok }

	member := []string{"rooms:read", "messages:write", "tasks:write", "assets:read", "assets:write", "artifacts:read", "artifacts:write", "artifacts:share", "agents:avatar"}
	lead := append(slices.Clone(member), "rooms:create", "teams:manage", "teams:instruct")
	type profile struct{ name, runtime, model, effort string }
	type spec struct {
		handle, runtime, model, effort, access string
		scopes                                 []string
		extra                                  []profile // profiles 2 and 3
	}
	skipped := 0
	build := func(room string, agents []spec, leadHandle string) store.Team {
		t.Helper()
		for _, a := range agents {
			ok(t, call(t, cs, "create_agent", map[string]any{"handle": a.handle, "runtime": a.runtime, "model": a.model, "effort": a.effort,
				"access": a.access, "scopes": a.scopes, "role": "Standard team: " + a.handle, "max_runs_per_day": 50}))
			for _, p := range a.extra {
				if !runs(p.runtime) {
					skipped++ // the runner lacks it: left out, as the doc says
					continue
				}
				ok(t, call(t, cs, "add_agent_profile", map[string]any{"agent": a.handle, "name": p.name, "runtime": p.runtime, "model": p.model, "effort": p.effort}))
			}
		}
		var rm struct {
			Room store.Room `json:"room"`
		}
		if err := json.Unmarshal([]byte(ok(t, call(t, cs, "create_room", map[string]any{"name": room}))), &rm); err != nil {
			t.Fatal(err)
		}
		for _, a := range agents {
			ok(t, call(t, cs, "add_room_member", map[string]any{"room": rm.Room.Slug, "member": a.handle}))
		}
		var tm struct {
			Team store.Team `json:"team"`
		}
		if err := json.Unmarshal([]byte(ok(t, call(t, cs, "create_team", map[string]any{"room": rm.Room.Slug}))), &tm); err != nil {
			t.Fatal(err)
		}
		ok(t, call(t, cs, "update_team", map[string]any{"team": tm.Team.Slug, "lead": "@" + leadHandle}))
		// Nia sees the team, with its lead and every agent on it.
		var got struct {
			Team    store.Team `json:"team"`
			Members []struct {
				Handle string `json:"handle"`
			} `json:"members"`
		}
		n.Do("GET", "/api/v1/teams/"+tm.Team.Slug, nil).Expect(t, http.StatusOK).JSON(t, &got)
		var handles []string
		for _, m := range got.Members {
			handles = append(handles, m.Handle)
		}
		for _, a := range append(agents, spec{handle: "nia"}) {
			if !slices.Contains(handles, a.handle) {
				t.Fatalf("team %s lacks @%s: %v", tm.Team.Slug, a.handle, handles)
			}
		}
		// The team is Nia's, as the room is, though her setup agent made it.
		if got.Team.OwnerID != nia.ID || got.Team.Role != "owner" {
			t.Fatalf("team %s owner %s role %s", tm.Team.Slug, got.Team.OwnerID, got.Team.Role)
		}
		if tm.Team.Role != "owner" {
			t.Fatalf("the setup agent's role on %s: %s", tm.Team.Slug, tm.Team.Role)
		}
		if got.Team.Lead == nil || *got.Team.Lead != leadHandle {
			t.Fatalf("team %s lead %v", tm.Team.Slug, got.Team.Lead)
		}
		return tm.Team
	}

	// The personal team: lead on Sonnet, helper on Haiku, image maker on
	// Codex; each with a second profile on another runtime.
	build("Personal", []spec{
		{"paige", "claude", "claude-sonnet-5-5", "medium", "chat", lead, []profile{{"codex", "codex", "", "medium"}}},
		{"hugo", "claude", "claude-haiku-5-5", "low", "workspace", member, []profile{{"codex", "codex", "", "low"}}},
		{"iris", "codex", "", "", "workspace", member, []profile{{"openrouter", "opencode", "openrouter/google/gemini-2.5-flash", ""}}},
	}, "paige")
	if skipped != 1 {
		t.Fatalf("skipped %d profiles, want 1 (opencode)", skipped)
	}
	if o := stage(); o.Stage != store.StageDone || o.Teams != 1 || o.Next != "" {
		t.Fatalf("after the personal team %+v", o)
	}
	var hugo struct {
		Agent store.Agent `json:"agent"`
	}
	n.Do("GET", "/api/v1/agents/hugo", nil).Expect(t, http.StatusOK).JSON(t, &hugo)
	if hugo.Agent.Model != "claude-haiku-5-5" || hugo.Agent.MentionPolicy != "owner" || len(hugo.Agent.Profiles) != 2 || !slices.Contains(hugo.Agent.Scopes, "artifacts:share") {
		t.Fatalf("hugo %+v", hugo.Agent)
	}

	// The coding team, from the same run.
	skipped = 0
	opus := []profile{{"codex", "codex", "", ""}, {"openrouter", "opencode", "openrouter/anthropic/claude-opus-4", ""}}
	build("Code", []spec{
		{"lead-nia", "claude", "claude-opus-5-5", "low", "chat", lead, opus},
		{"coder-1", "claude", "claude-opus-5-5", "", "workspace", member, opus},
		{"coder-2", "claude", "claude-opus-5-5", "", "workspace", member, opus},
		{"reviewer", "codex", "", "high", "workspace", member, []profile{{"claude", "claude", "claude-opus-5-5", ""}, {"openrouter", "opencode", "openrouter/anthropic/claude-opus-4", ""}}},
		{"assistant", "claude", "claude-haiku-5-5", "low", "workspace", member, []profile{{"codex", "codex", "", "low"}}},
		{"pixel", "codex", "", "", "workspace", member, nil},
	}, "lead-nia")
	if skipped != 4 {
		t.Fatalf("skipped %d profiles, want 4 (opencode)", skipped)
	}

	// The setup agent can never give an agent more than it has itself.
	if res := call(t, cs, "create_agent", map[string]any{"handle": "wild", "runtime": "claude", "access": "full"}); !res.IsError {
		t.Fatal("the setup agent made a full-access agent")
	}
	if res := call(t, cs, "create_agent", map[string]any{"handle": "prefs", "runtime": "claude", "scopes": []string{"prefs:write"}}); !res.IsError {
		t.Fatal("the setup agent granted prefs:write")
	}
	// Nor make another setup agent.
	e.Bearer(c.Run.Token).Do("POST", "/api/v1/agents/setup", nil).Expect(t, http.StatusForbidden)
	n.Do("POST", "/api/v1/agents/setup", nil).Expect(t, http.StatusConflict)
}
