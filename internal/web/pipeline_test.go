package web

import (
	"net/http"
	"net/url"
	"testing"
)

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
