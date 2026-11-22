package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The team instruction (0048) on the web: set from the team page and shown
// there, with Edit and Clear only for those allowed; the owner allows
// people to set it; earlier instructions are listed. Rooms don't show it
// (0082): it guides the agents, who are given it with their work.
func TestTeamInstructionBanner(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "deploys")
	e.addMember(slug, e.alex, e.mina)
	e.post("/r/"+slug+"/team", e.alex, url.Values{"action": {"create"}})
	team := "/teams/" + slug

	// Bad times are refused with the form kept.
	body := expect(t, e.post(team+"/instruction", e.alex, url.Values{"text": {"Wrap up"}, "pause_new_work_at": {"tomorrow-ish"}}), http.StatusUnprocessableEntity)
	if !strings.Contains(body, "Enter times as a date and a time.") || !strings.Contains(body, ">Wrap up</textarea>") {
		t.Fatalf("bad time not shown")
	}
	pause := time.Now().Add(-48 * time.Hour).Format("2006-01-02T15:04") // past in any time zone
	w := e.post(team+"/instruction", e.alex, url.Values{"text": {"Pause all work by 19:00 <b>now</b>.\nPost a status note."}, "pause_new_work_at": {pause}})
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "done=instruction-set") {
		t.Fatalf("set: %d %s", w.Code, w.Header().Get("Location"))
	}
	body = expect(t, e.get(team, e.alex), 200)
	if !strings.Contains(body, `class="team-instruction is-paused"`) || !strings.Contains(body, "Pause all work by 19:00 &lt;b&gt;now&lt;/b&gt;.\nPost a status note.") ||
		!strings.Contains(body, "new work paused since") || !strings.Contains(body, `action="/teams/`+slug+`/instruction/clear"`) || !strings.Contains(body, ">Edit</a>") {
		t.Errorf("team page: banner missing or wrong")
	}
	// Not in the team's rooms (0082).
	for _, p := range []string{"/r/" + slug, "/r/" + slug + "/tasks"} {
		if body := expect(t, e.get(p, e.alex), 200); strings.Contains(body, `aria-label="Team instruction"`) || strings.Contains(body, "Pause all work by 19:00") {
			t.Errorf("%s shows the team instruction", p)
		}
	}
	// Mina is on the team but not allowed: the banner, no Edit or Clear.
	body = expect(t, e.get(team, e.mina), 200)
	if !strings.Contains(body, "Pause all work by 19:00") || strings.Contains(body, "/instruction/clear") {
		t.Errorf("member's banner wrong")
	}
	if w := e.post(team+"/instruction/clear", e.mina, url.Values{"back": {"/r/" + slug}}); w.Code == http.StatusSeeOther {
		t.Errorf("a member not allowed cleared it")
	}
	// The owner allows her.
	body = expect(t, e.get(team, e.alex), 200)
	if !strings.Contains(body, `name="allow" value="`+e.mina.Handle+`"`) {
		t.Fatalf("no instructors form")
	}
	if w := e.post(team+"/instructors", e.alex, url.Values{"member": {e.mina.Handle}, "allow": {e.mina.Handle}}); w.Code != http.StatusSeeOther {
		t.Fatalf("instructors: %d", w.Code)
	}
	body = expect(t, e.get(team, e.mina), 200)
	if !strings.Contains(body, "/instruction/clear") {
		t.Errorf("allowed member has no Clear")
	}
	// Clear from the room goes back to the room; the banner is gone, and
	// the team page lists it as earlier.
	w = e.post(team+"/instruction/clear", e.mina, url.Values{"back": {"/r/" + slug + "/tasks"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/"+slug+"/tasks?done=instruction-cleared" {
		t.Fatalf("clear: %d %s", w.Code, w.Header().Get("Location"))
	}
	body = expect(t, e.get(team, e.alex), 200)
	if strings.Contains(body, `aria-label="Team instruction"`) {
		t.Errorf("banner after clearing")
	}
	if !strings.Contains(body, "Earlier instructions") || !strings.Contains(body, "cleared by <span class=\"mono\">@"+e.mina.Handle) {
		t.Errorf("history missing")
	}
	// Back only to a local page.
	e.post(team+"/instruction", e.alex, url.Values{"text": {"Again."}})
	if w := e.post(team+"/instruction/clear", e.alex, url.Values{"back": {"//evil.example/x"}}); w.Header().Get("Location") != team+"?done=instruction-cleared" {
		t.Errorf("open redirect: %s", w.Header().Get("Location"))
	}
}
