package mcp_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// get_team_instruction and set_team_instruction (0048): the team's lead sets
// and clears it; an agent without teams:instruct is refused by the server.
func TestMCPTeamInstruction(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Core")
	b := e.As(brennan)
	for _, h := range []string{"paige", "elliot"} {
		b.Do("POST", "/api/v1/agents", map[string]any{"handle": h, "runtime": "claude"}).Expect(t, http.StatusCreated)
		b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	team := e.Team(brennan, rm)
	e.GrantLead("paige")
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"lead": "paige"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)

	tok, _ := runToken(t, runner, b, rm.Slug, "paige")
	cs := connect(t, e, tok)
	names := toolNames(t, cs)
	if !slices.Contains(names, "get_team_instruction") || !slices.Contains(names, "set_team_instruction") {
		t.Fatalf("tools %v", names)
	}
	got := ok(t, call(t, cs, "set_team_instruction", map[string]any{"team": team.Slug, "text": "Pause all work by 19:00.", "pause_new_work_at": "2026-01-01T19:00:00Z"}))
	if !strings.Contains(got, `"paused": true`) {
		t.Fatalf("set %s", got)
	}
	if got := ok(t, call(t, cs, "get_team_instruction", map[string]any{"team": team.Slug})); !strings.Contains(got, "Pause all work by 19:00.") || !strings.Contains(got, `"set_by": "paige"`) {
		t.Fatalf("get %s", got)
	}
	if res := call(t, cs, "set_team_instruction", map[string]any{"team": team.Slug}); !res.IsError {
		t.Fatal("set without text or clear")
	}
	if got := ok(t, call(t, cs, "set_team_instruction", map[string]any{"team": team.Slug, "clear": true})); got != "Team instruction cleared." {
		t.Fatalf("clear %s", got)
	}

	etok, _ := runToken(t, runner, b, rm.Slug, "elliot")
	res := call(t, connect(t, e, etok), "set_team_instruction", map[string]any{"team": team.Slug, "text": "Mine now."})
	if !res.IsError || !strings.Contains(text(res, 0), "teams:instruct") {
		t.Fatalf("elliot %+v %s", res, text(res, 0))
	}
}
