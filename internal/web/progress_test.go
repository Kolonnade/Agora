package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/keys"
	"github.com/Kolonnade/Agora/internal/store"
)

// A running run's last report_progress (0064) shows on the Agents
// activity page and on its task's card, "overdue" 15 minutes past its ETA.
func TestRunProgressWeb(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	core := e.createRoom(e.alex, "core")
	rm, _ := e.st.RoomFor(ctx, core, e.alex.ID)
	if w := e.post("/r/"+core+"/team", e.alex, url.Values{"action": {"create"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("team: %d %s", w.Code, clip(w.Body.String()))
	}
	form := url.Values{"name": {"Elliot"}, "handle": {"elliot"}, "runtime": {"claude"}, "access": {"chat"}, "mention_policy": {"owner"}, "scopes": {"rooms:read"}}
	if w := e.post("/agents", e.alex, form); w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", w.Code, clip(w.Body.String()))
	}
	if w := e.post("/agents/elliot/rooms", e.alex, url.Values{"room": {rm.ID}}); w.Code != http.StatusSeeOther {
		t.Fatalf("add: %d", w.Code)
	}
	if w := e.post("/r/"+core+"/tasks", e.alex, url.Values{"title": {"Fix the upload retry"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("task: %d %s", w.Code, clip(w.Body.String()))
	}
	var ts struct {
		Tasks []store.Task `json:"tasks"`
	}
	e.apiJSON("GET", "/api/v1/tasks?room="+core, e.alex, nil, &ts)
	if len(ts.Tasks) != 1 {
		t.Fatalf("tasks %+v", ts)
	}
	task := ts.Tasks[0]

	e.post("/agents/runners/key", e.alex, url.Values{})
	ks, _ := e.st.ListKeys(ctx, e.alex.ID)
	var keyID string
	for _, k := range ks {
		if k.Label == "runner" {
			keyID = k.ID
		}
	}
	if err := e.st.RunnerReport(ctx, keyID, e.alex.ID, "studio-mac", "studio-mac.lan", "kolo v1.3.0", []byte(`{"claude":{"version":"2.1"}}`),
		store.RunnerLoad{Concurrency: 2}); err != nil {
		t.Fatal(err)
	}
	e.post("/r/"+core+"/messages", e.alex, url.Values{"body": {"@elliot fix the upload retry"}})
	_, hash, hint, _ := keys.New()
	c, err := e.st.ClaimRun(ctx, keyID, e.alex.ID, []string{"claude"}, store.RunToken{Label: "run-test", Hash: hash, Hint: hint})
	if err != nil || c == nil {
		t.Fatalf("claim %+v %v", c, err)
	}
	var tok string
	if err := e.st.Pool.QueryRow(ctx, `SELECT token_key_id FROM agent_runs WHERE id = $1`, c.Run.ID).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	// Not reported yet: nothing shown.
	body := expect(t, e.get("/agents/activity", e.alex), 200, `data-agent="elliot" data-state="running"`)
	if strings.Contains(body, "data-run-progress") {
		t.Fatal("progress shown before any report")
	}
	pct := 70
	if _, err := e.st.ReportRunProgress(ctx, tok, "current", store.ProgressReport{Doing: "running the tests", ETAMinutes: 10, Percent: &pct, TaskID: task.ID}); err != nil {
		t.Fatal(err)
	}
	line := "doing: running the tests · 70% · ETA ~10 min · last report just now"
	body = expect(t, e.get("/agents/activity", e.alex), 200, "data-run-progress", line)
	if strings.Contains(body, "pill-overdue") {
		t.Fatal("overdue before its ETA")
	}
	expect(t, e.get("/r/"+core+"/tasks", e.alex), 200, "data-task-progress", line)

	// 20 minutes past its ETA, last reported 25 minutes ago: overdue.
	if _, err := e.st.Pool.Exec(ctx, `UPDATE agent_runs SET progress_eta_at = now() - interval '20 minutes',
		progress_at = now() - interval '25 minutes' WHERE id = $1`, c.Run.ID); err != nil {
		t.Fatal(err)
	}
	expect(t, e.get("/agents/activity", e.alex), 200, "ETA passed 20 min ago · last report 25 min ago", `<span class="pill pill-overdue"`)
	expect(t, e.get("/r/"+core+"/tasks", e.alex), 200, "ETA passed 20 min ago", `<span class="pill pill-overdue"`)

	// Unit: the line's parts.
	now := time.Now()
	eta := now.Add(-10 * time.Minute)
	v := progressViewOf(&store.RunProgress{Doing: "x", At: now.Add(-3 * time.Minute), ETAAt: &eta}, now)
	if v.Line != "doing: x · ETA passed 10 min ago · last report 3 min ago" || v.Overdue {
		t.Fatalf("view %+v", v)
	}
	if progressViewOf(nil, now) != nil {
		t.Fatal("nil progress")
	}
}
