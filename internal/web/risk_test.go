package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Full-access warnings (0107) on the agent's page, the Agents list, Activity
// and the room's members, for the owner only, with working fix and Dismiss
// buttons.
func TestFullAccessWarningsPages(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "studio")
	e.addMember(slug, e.alex, e.mina)
	w := e.post("/agents", e.alex, url.Values{"name": {"Elliot"}, "handle": {"elliot"}, "runtime": {"claude"}, "model": {"claude-haiku-5-5"},
		"access": {"full"}, "mention_policy": {"owner"}, "scopes": {"rooms:read", "messages:write"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", w.Code, clip(w.Body.String()))
	}
	rm, _ := e.st.RoomFor(t.Context(), slug, e.alex.ID)
	e.post("/agents/elliot/rooms", e.alex, url.Values{"room": {rm.ID}})

	page := expect(t, e.get("/agents/elliot", e.alex), 200, "Full access: other agents or people can direct this agent.", "Your other agents can wake it",
		"Full access needs an Opus-level model.", `data-risk-fix="owner_only"`, ">Only I can wake it<", `value="claude-opus-5-5"`, ">Switch to claude-opus-5-5<",
		">Lower access to workspace<", "data-risk-dismiss", `name="mention_policy" value="owner_only"`)
	if strings.Count(page, `data-risk-warning=`) != 2 {
		t.Errorf("agent page: %d warnings", strings.Count(page, `data-risk-warning=`))
	}
	expect(t, e.get("/agents", e.alex), 200, `data-risk-warning="others_can_wake"`, `data-risk-warning="small_model"`, `name="back" value="/agents"`)
	expect(t, e.get("/agents/activity", e.alex), 200, `data-risk-warning="small_model"`, `name="back" value="/agents/activity"`)
	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, `data-risk-warning="small_model"`)
	// Not for anyone else.
	if body := e.get("/r/"+slug+"/settings", e.mina).Body.String(); strings.Contains(body, "data-risk-warning") {
		t.Error("another member sees the owner's warnings")
	}

	// Only I can wake it, from the Agents list: back there, saved.
	w = e.post("/agents/elliot/fix", e.alex, url.Values{"action": {"owner_only"}, "back": {"/agents"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/agents?done=risk-fixed" {
		t.Fatalf("fix: %d %s %s", w.Code, w.Header().Get("Location"), clip(w.Body.String()))
	}
	body := expect(t, e.get("/agents/elliot", e.alex), 200, `name="mention_policy" value="owner_only" checked`)
	if strings.Contains(body, `data-risk-warning="others_can_wake"`) {
		t.Error("wake warning stays after the fix")
	}
	// The room's wake setting gives way to owner only.
	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, "only your own messages wake it")

	// Dismiss the model warning: hidden for the owner, back to the page.
	w = e.post("/agents/elliot/warnings/small_model/dismiss", e.alex, url.Values{"back": {"/agents/elliot"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/agents/elliot?done=risk-dismissed" {
		t.Fatalf("dismiss: %d %s %s", w.Code, w.Header().Get("Location"), clip(w.Body.String()))
	}
	body = expect(t, e.get("/agents/elliot?done=risk-dismissed", e.alex), 200, "Warning hidden for 7 days.")
	if strings.Contains(body, "data-risk-warning") {
		t.Error("dismissed warning still shown")
	}
	// Switch to Opus: the other fix.
	w = e.post("/agents/elliot/fix", e.alex, url.Values{"action": {"model"}, "model": {"claude-opus-5-5"}, "back": {"//evil.example/"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/agents/elliot?done=risk-fixed" {
		t.Fatalf("model fix: %d %s", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get("/agents/elliot", e.alex), 200, `<option value="claude-opus-5-5" selected>`)
	expect(t, e.post("/agents/elliot/fix", e.alex, url.Values{"action": {"model"}, "model": {"haiku"}}), 400)
	expect(t, e.post("/agents/elliot/fix", e.mina, url.Values{"action": {"owner_only"}}), 404)
}
