package api_test

import (
	"net/http"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// Warm terminals (0180): a runner reports its warm live processes with
// its heartbeat; the agent's owner lists where the agent is warm and
// stops one, and the stop goes back to that runner once, in its next
// heartbeat's answer. Nobody else sees or stops them.
func TestRunnerWarmReportAndStop(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, mina := e.Member("brennan"), e.Member("mina")
	lab := e.Room(brennan, "Lab", mina)
	site := e.Room(brennan, "Site")
	b, m := e.As(brennan), e.As(mina)
	ag := createAgent(t, b, map[string]any{"handle": "elliot", "name": "Elliot", "runtime": "claude"})
	_, rsec := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rsec)
	const watch = "https://mac.tail1234.ts.net:8443/#/t/t0001/observer"
	warm := []map[string]any{
		{"agent_id": ag.ID, "room_id": lab.ID, "scope": "queue", "runtime": "claude", "since": "2026-12-13T09:00:00Z", "last_used": "2026-12-13T09:10:00Z", "busy": true, "terminal": "t0001", "watch_url": watch},
		{"agent_id": ag.ID, "room_id": site.ID, "scope": "review", "runtime": "claude", "since": "2026-12-13T09:05:00Z", "last_used": "2026-12-13T09:06:00Z", "terminal": "t0002", "watch_url": "http://localhost:7631/#/t/t0002/observer"},
	}
	hb := func(w any) map[string]any {
		t.Helper()
		return runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}, "warm": w}).
			Expect(t, http.StatusOK).Map(t)
	}
	if out := hb(warm); out["stop_warm"] != nil {
		t.Fatalf("stop_warm before any stop: %v", out)
	}
	var list struct {
		Warm []struct {
			RoomID   string `json:"room_id"`
			Scope    string `json:"scope"`
			Busy     bool   `json:"busy"`
			Terminal string `json:"terminal"`
			WatchURL string `json:"watch_url"`
			Runner   string `json:"runner"`
			Room     struct {
				Slug string `json:"slug"`
			} `json:"room"`
		} `json:"warm"`
	}
	b.Do("GET", "/api/v1/agents/elliot/warm", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Warm) != 2 || list.Warm[0].Room.Slug != lab.Slug || !list.Warm[0].Busy || list.Warm[0].WatchURL != watch || list.Warm[0].Runner != "mac" {
		t.Fatalf("warm = %+v", list.Warm)
	}
	if list.Warm[1].WatchURL != "" {
		t.Errorf("a loopback watch link was kept: %q", list.Warm[1].WatchURL)
	}
	// Not the owner: no list, no stop.
	m.Do("GET", "/api/v1/agents/elliot/warm", nil).Expect(t, http.StatusNotFound)
	m.Do("POST", "/api/v1/agents/elliot/warm/stop", map[string]any{"room_id": lab.ID}).Expect(t, http.StatusNotFound)
	// Warm nowhere there.
	b.Do("POST", "/api/v1/agents/elliot/warm/stop", map[string]any{"room_id": "00000000-0000-0000-0000-000000000000"}).Expect(t, http.StatusNotFound)

	b.Do("POST", "/api/v1/agents/elliot/warm/stop", map[string]any{"room_id": lab.ID}).Expect(t, http.StatusAccepted)
	out := hb(warm)
	stops, _ := out["stop_warm"].([]any)
	if len(stops) != 1 {
		t.Fatalf("stop_warm = %v", out["stop_warm"])
	}
	if s := stops[0].(map[string]any); s["agent_id"] != ag.ID || s["room_id"] != lab.ID {
		t.Fatalf("stop = %v", s)
	}
	// Handed out once.
	if out := hb(warm[1:]); out["stop_warm"] != nil {
		t.Fatalf("stop_warm again: %v", out)
	}
	b.Do("GET", "/api/v1/agents/elliot/warm", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Warm) != 1 || list.Warm[0].Room.Slug != site.Slug {
		t.Fatalf("after the stop: %+v", list.Warm)
	}
	// An older kolo sends no warm: the stored report stays as it was.
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac"}).Expect(t, http.StatusOK)
	b.Do("GET", "/api/v1/agents/elliot/warm", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Warm) != 1 {
		t.Fatalf("a heartbeat without warm changed it: %+v", list.Warm)
	}
	// Too many.
	many := make([]map[string]any, 65)
	for i := range many {
		many[i] = warm[0]
	}
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "warm": many}).Expect(t, http.StatusBadRequest)
}
