package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

// apiJSON calls the API as m's browser session with a JSON body.
func (e *env) apiJSON(method, path string, m store.Member, in, out any) int {
	e.t.Helper()
	b, _ := json.Marshal(in)
	r := httptest.NewRequest(method, testBase+path, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", testBase)
	r.Header.Set("X-Test-Member", m.ID)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	if out != nil {
		_ = json.Unmarshal(w.Body.Bytes(), out)
	}
	return w.Code
}

// A task worked in a work room shows its status note and who is working it
// on the Tasks tab of the team's main room; the team page marks the work
// room and has the idle minutes (0023).
func TestWorkRoomWeb(t *testing.T) {
	e := newEnv(t)
	core := e.createRoom(e.alex, "core")
	e.addMember(core, e.alex, e.mina)
	if w := e.post("/r/"+core+"/team", e.alex, url.Values{"action": {"create"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("team: %d %s", w.Code, clip(w.Body.String()))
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
	var wr struct {
		Room store.Room `json:"room"`
	}
	if code := e.apiJSON("POST", "/api/v1/teams/"+core+"/rooms", e.alex, map[string]any{"name": "Upload batch", "members": []string{"mina"},
		"tasks": []string{ts.Tasks[0].ID}}, &wr); code != http.StatusCreated {
		t.Fatalf("work room: %d", code)
	}
	id := ts.Tasks[0].ID
	if code := e.apiJSON("POST", "/api/v1/tasks/"+id+"/claim", e.mina, nil, nil); code != http.StatusOK {
		t.Fatalf("claim: %d", code)
	}
	if code := e.apiJSON("PATCH", "/api/v1/tasks/"+id, e.mina, map[string]any{"status_note": "Retry loop done; tests next."}, nil); code != http.StatusOK {
		t.Fatalf("note: %d", code)
	}
	// The main room's Tasks tab: the task is announced in the work room,
	// with its claim, status note and who wrote it.
	expect(t, e.get("/r/"+core+"/tasks", e.alex), 200, "Fix the upload retry", "#"+wr.Room.Slug, "Claimed ", "not working now",
		`data-task-note`, "Status:</span> Retry loop done; tests next.", "Mina, ")
	// The card in the work room shows the note too.
	expect(t, e.get("/r/"+wr.Room.Slug, e.alex), 200, `class="task-note"`, "Retry loop done; tests next.")
	// The team page: the work room and the idle minutes.
	expect(t, e.get("/teams/"+core, e.alex), 200, "(work room, opened by @alex)", `name="idle_minutes"`, `value="30"`)
	if w := e.post("/teams/"+core+"/lead", e.alex, url.Values{"lead": {""}, "lull_minutes": {"30"}, "idle_minutes": {"45"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("lead card: %d %s", w.Code, clip(w.Body.String()))
	}
	body := expect(t, e.get("/teams/"+core, e.alex), 200, `name="idle_minutes"`)
	if !strings.Contains(body, `id="team-idle" name="idle_minutes" type="number" min="0" max="1440" value="45"`) {
		t.Fatalf("idle minutes not saved:\n%s", clip(body))
	}
	expect(t, e.post("/teams/"+core+"/lead", e.alex, url.Values{"lead": {""}, "lull_minutes": {"30"}, "idle_minutes": {"x"}}), 422, "Enter the idle time in minutes")
	// Agent context limits (0025): blank is the server's default.
	expect(t, e.get("/teams/"+core, e.alex), 200, `name="context_days"`, `placeholder="Server default"`)
	if w := e.post("/teams/"+core+"/lead", e.alex, url.Values{"lead": {""}, "lull_minutes": {"30"}, "idle_minutes": {"45"}, "context_days": {"3"}, "context_messages": {""}}); w.Code != http.StatusSeeOther {
		t.Fatalf("context limits: %d %s", w.Code, clip(w.Body.String()))
	}
	body = expect(t, e.get("/teams/"+core, e.alex), 200)
	if !strings.Contains(body, `name="context_days" type="number" min="0" max="365" value="3"`) || !strings.Contains(body, `name="context_messages" type="number" min="1" max="200" value=""`) {
		t.Fatalf("context limits not saved:\n%s", clip(body))
	}
	expect(t, e.post("/teams/"+core+"/lead", e.alex, url.Values{"lead": {""}, "lull_minutes": {"30"}, "context_days": {"400"}}), 422, "Enter the days of history as a whole number, 0 to 365")
	expect(t, e.post("/teams/"+core+"/lead", e.alex, url.Values{"lead": {""}, "lull_minutes": {"30"}, "context_messages": {"0"}}), 422, "Enter the number of messages as a whole number, 1 to 200")
}
