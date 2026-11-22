package api_test

import (
	"net/http"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestRunnerTaskState: a runner learns where the tasks stand whose files
// folders it keeps (0053), but only for its owner's agents on the task's
// team; anything else is left out, as a gone task is.
func TestRunnerTaskState(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	core := e.Room(brennan, "Core", blake)
	b := e.As(brennan)
	elliot := createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	// rex is brennan's too, but not on the team.
	rex := createAgent(t, b, map[string]any{"handle": "rex", "runtime": "claude"})
	// bea is blake's, on the team.
	bea := createAgent(t, e.As(blake), map[string]any{"handle": "bea", "runtime": "claude"})
	e.As(blake).Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": "bea"}).Expect(t, http.StatusOK)
	team := e.Team(brennan, core)

	var created struct {
		Task store.Task `json:"task"`
	}
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": core.Slug, "title": "crop the logo"}).Expect(t, http.StatusCreated).JSON(t, &created)
	task := created.Task
	var done struct {
		Task store.Task `json:"task"`
	}
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": core.Slug, "title": "finished"}).Expect(t, http.StatusCreated).JSON(t, &done)
	b.Do("PATCH", "/api/v1/tasks/"+done.Task.ID, map[string]any{"status": "done"}).Expect(t, http.StatusOK)

	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	type state struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		RoomID string `json:"room_id"`
		TeamID string `json:"team_id"`
	}
	ask := func(c *tu.Client, items ...map[string]string) map[string]state {
		t.Helper()
		var out struct {
			Tasks []state `json:"tasks"`
		}
		c.Do("POST", "/api/v1/runner/tasks/state", map[string]any{"tasks": items}).Expect(t, http.StatusOK).JSON(t, &out)
		m := map[string]state{}
		for _, s := range out.Tasks {
			m[s.ID] = s
		}
		return m
	}
	gone := "00000000-0000-4000-8000-000000000000"
	got := ask(runner,
		map[string]string{"id": task.ID, "agent": elliot.ID},
		map[string]string{"id": done.Task.ID, "agent": elliot.ID},
		map[string]string{"id": gone, "agent": elliot.ID},
		map[string]string{"id": "not-an-id", "agent": elliot.ID},
	)
	if s := got[task.ID]; s.Status != "open" || s.RoomID != core.ID || s.TeamID != team.ID {
		t.Errorf("task %+v (room %s team %s)", s, core.ID, team.ID)
	}
	if s := got[done.Task.ID]; s.Status != "done" {
		t.Errorf("done task %+v", s)
	}
	if len(got) != 2 {
		t.Errorf("answered %v", got)
	}
	// Another owner's agent, and the owner's agent off the team: left out.
	if got := ask(runner, map[string]string{"id": task.ID, "agent": bea.ID}, map[string]string{"id": task.ID, "agent": rex.ID}); len(got) != 0 {
		t.Errorf("answered for agents not the runner's or not on the team: %v", got)
	}
	// A person's key without agents:run is refused.
	b.Do("POST", "/api/v1/runner/tasks/state", map[string]any{"tasks": []any{}}).Expect(t, http.StatusForbidden)
	// At most 200 at a time.
	many := make([]map[string]string, 201)
	for i := range many {
		many[i] = map[string]string{"id": task.ID, "agent": elliot.ID}
	}
	runner.Do("POST", "/api/v1/runner/tasks/state", map[string]any{"tasks": many}).Expect(t, http.StatusBadRequest)
}
