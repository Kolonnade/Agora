package web

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

// The team page's duty form sets each agent's duty and says whether a
// coder's owner has a runner that takes pipeline jobs; a task's thread
// lists its pipeline jobs with their output and diff (0050).
func TestPipelineDutiesAndJobs(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	core := e.createRoom(e.alex, "core")
	if w := e.post("/r/"+core+"/team", e.alex, url.Values{"action": {"create"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("team: %d %s", w.Code, clip(w.Body.String()))
	}
	if w := e.post("/teams/"+core+"/roster", e.alex, url.Values{"prefix": {"acme"}, "coders": {"1"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("roster: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/teams/"+core, e.alex), 200, "@acme-coder-1</span> Coder 1: coder <span class=\"text-muted\">· no runner of its owner is online: builds and merges wait</span>",
		`action="/teams/`+core+`/duties"`, `<select class="select" id="duty-acme-coder-1" name="duty-acme-coder-1">`, `<option value="coder" selected>coder</option>`)

	// Swap the coder and the reviewer.
	if w := e.post("/teams/"+core+"/duties", e.alex, url.Values{"duty-acme-coder-1": {"reviewer"}, "duty-acme-reviewer": {"coder"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("duties: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/teams/"+core, e.alex), 200, "@acme-coder-1</span> Coder 1: reviewer", "@acme-reviewer</span> Reviewer: coder")
	expect(t, e.post("/teams/"+core+"/duties", e.alex, url.Values{"duty-acme-pm": {"boss"}}), 422, "A duty is planner, coder, reviewer", `role="alert"`)

	// A task with two jobs: a failed build and a queued one.
	var out struct {
		Task store.Task `json:"task"`
	}
	if c := e.apiJSON("POST", "/api/v1/tasks", e.alex, map[string]any{"room": core, "title": "Fix the login bug"}, &out); c != http.StatusCreated {
		t.Fatalf("task: %d", c)
	}
	task := out.Task
	if body := e.get("/r/"+core+"/t/"+task.MessageID, e.alex).Body.String(); contains(body, "Pipeline jobs") {
		t.Fatal("a task without jobs lists jobs")
	}
	coder, err := e.st.MemberByHandleOrEmail(ctx, "acme-coder-1")
	if err != nil {
		t.Fatal(err)
	}
	agent := store.PipelineAgent{ID: coder.ID, Handle: coder.Handle, OwnerID: e.alex.ID}
	if _, err := e.st.EnqueueTaskJob(ctx, task, store.JobBuild, agent); err != nil {
		t.Fatal(err)
	}
	j, err := e.st.ClaimTaskJob(ctx, e.alex.ID)
	if err != nil || j == nil {
		t.Fatalf("claim %v %v", j, err)
	}
	if _, err := e.st.FinishTaskJob(ctx, j.ID, e.alex.ID, store.JobFailed, "--- FAIL: TestLogin <b>", "-return 302\n+return 200", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.EnqueueTaskJob(ctx, task, store.JobBuild, agent); err != nil {
		t.Fatal(err)
	}
	expect(t, e.get("/r/"+core+"/t/"+task.MessageID, e.alex), 200, "Pipeline jobs · 2", `<span class="pill pill-blocked">failed</span> <strong>build</strong>`,
		`<span class="pill pill-queued">queued</span>`, "for @acme-coder-1", "--- FAIL: TestLogin &lt;b&gt;", "&#43;return 200", "<summary>Output</summary>", "<summary>Diff</summary>")
}

// The team page's Pipeline card: "Create this team" makes the roster and
// turns the pipeline on, the duties are listed, and the owner can turn it
// off; a bad prefix is shown on the form (0018).
func TestPipelineCard(t *testing.T) {
	e := newEnv(t)
	core := e.createRoom(e.alex, "core")
	e.addMember(core, e.alex, e.mina)
	if w := e.post("/r/"+core+"/team", e.alex, url.Values{"action": {"create"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("team: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/teams/"+core, e.alex), 200, "Pipeline", "Create this team", `name="prefix"`, "Turn the pipeline on")
	wx := e.post("/teams/"+core+"/roster", e.alex, url.Values{"prefix": {"Not OK!"}, "coders": {"2"}, "planner": {"1"}})
	expect(t, wx, 422, "Prefix is a lower-case letter")
	if w := e.post("/teams/"+core+"/roster", e.alex, url.Values{"prefix": {"acme"}, "coders": {"1"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("roster: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/teams/"+core, e.alex), 200, "@acme-coder-1</span> Coder 1: coder", "@acme-reviewer</span> Reviewer: reviewer",
		`<span class="pill pill-done">on</span>`, "Turn the pipeline off")
	// No planner was asked for.
	if body := e.get("/teams/"+core, e.alex).Body.String(); contains(body, "acme-planner") {
		t.Fatal("a planner was made without being asked for")
	}
	if w := e.post("/teams/"+core+"/pipeline", e.alex, url.Values{"pipeline": {"off"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("off: %d", w.Code)
	}
	expect(t, e.get("/teams/"+core, e.alex), 200, "Turn the pipeline on")
	// Mina is on the team but not its owner: no forms.
	if body := e.get("/teams/"+core, e.mina).Body.String(); contains(body, "Create this team") {
		t.Fatal("a member who is not the owner sees the roster form")
	}
}

func contains(s, sub string) bool { return len(sub) > 0 && len(s) >= len(sub) && indexOf(s, sub) >= 0 }

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
