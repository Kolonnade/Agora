package mcp_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// report_progress (0064) is offered only to a run token while its run is
// running, and its answer is the acknowledgement with the budget.
func TestReportProgressRunTokenOnly(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	room := e.Room(brennan, "Core")
	b := e.As(brennan)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "elliot", "runtime": "claude"}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+room.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}}).
		Expect(t, http.StatusOK)
	b.Post(room.Slug, "@elliot hello")
	var c struct {
		Run struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		} `json:"run"`
	}
	runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c)
	if c.Run.Token == "" {
		t.Fatal("no run token")
	}

	_, person := e.Key(brennan, api.KeyRequest{Label: "laptop", Preset: "read-only"})
	if slices.Contains(toolNames(t, connect(t, e, person)), "report_progress") {
		t.Fatal("a person's key is offered report_progress")
	}
	cs := connect(t, e, c.Run.Token)
	if !slices.Contains(toolNames(t, cs), "report_progress") {
		t.Fatal("the run token is not offered report_progress")
	}
	res := call(t, cs, "report_progress", map[string]any{"doing": "reading the thread", "eta_minutes": 3})
	if res.IsError || !strings.Contains(text(res, 0), "Next report in about 5 minutes") || !strings.Contains(text(res, 0), `"minutes_left"`) {
		t.Fatalf("report_progress: %v %q", res.IsError, text(res, 0))
	}
	res = call(t, cs, "report_progress", map[string]any{"doing": "", "eta_minutes": 3})
	if !res.IsError {
		t.Fatalf("empty doing accepted: %q", text(res, 0))
	}
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
}
