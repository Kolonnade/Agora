package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// A retired room (0024): the owner retires it from its settings; it moves
// to the sidebar's Retired list, says it is archived, has no composer,
// no claim or pin buttons and no new-task form; the owner un-retires it;
// the team page has the auto-retire days.
func TestRetireRoomWeb(t *testing.T) {
	e := newEnv(t)
	core := e.createRoom(e.alex, "core")
	e.addMember(core, e.alex, e.mina)
	if w := e.post("/r/"+core+"/team", e.alex, url.Values{"action": {"create"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("team: %d %s", w.Code, clip(w.Body.String()))
	}
	if w := e.post("/r/"+core+"/tasks", e.alex, url.Values{"title": {"Fix the upload retry"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("task: %d %s", w.Code, clip(w.Body.String()))
	}
	// The settings page offers it to the owner, not to a member.
	expect(t, e.get("/r/"+core+"/settings", e.alex), 200, `action="/r/`+core+`/retire"`, "Nothing is deleted")
	if body := expect(t, e.get("/r/"+core+"/settings", e.mina), 200); strings.Contains(body, "/retire") {
		t.Fatal("retire offered to a member")
	}
	if w := e.post("/r/"+core+"/retire", e.mina, nil); w.Code != http.StatusForbidden {
		t.Fatalf("member retires: %d", w.Code)
	}
	w := e.post("/r/"+core+"/retire", e.alex, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/"+core {
		t.Fatalf("retire: %d %s", w.Code, w.Header().Get("Location"))
	}
	body := expect(t, e.get("/r/"+core, e.alex), 200, `class="room-retired"`, "Retired by @alex on", "archived and read-only", "Un-retire",
		`class="composer-retired"`, `id="retired-label"`, `class="room-link is-retired"`, "This room is now archived and read-only")
	for _, no := range []string{`data-composer`, `>Claim</button>`, `aria-label="Pin this message"`, `aria-label="Make this a task"`} {
		if strings.Contains(body, no) {
			t.Fatalf("retired room page has %s", no)
		}
	}
	// A member sees it read-only too, without the Un-retire button.
	mb := expect(t, e.get("/r/"+core, e.mina), 200, "Retired by @alex on")
	if strings.Contains(mb, `/unretire"`) {
		t.Fatal("un-retire offered to a member")
	}
	if tb := expect(t, e.get("/r/"+core+"/tasks", e.alex), 200, "Fix the upload retry"); strings.Contains(tb, `id="t-new"`) {
		t.Fatal("new-task form in a retired room")
	}
	// The team page marks the room retired and offers no claim on its task.
	if tp := expect(t, e.get("/teams/"+core, e.alex), 200, "(retired)", "Fix the upload retry"); strings.Contains(tp, `>Claim</button>`) {
		t.Fatal("claim offered on the team page for a retired room's task")
	}
	// Posting through the web form is refused.
	if w := e.post("/r/"+core+"/messages", e.alex, url.Values{"body": {"hello"}}); w.Code == http.StatusSeeOther {
		t.Fatal("posted in a retired room")
	}
	// Un-retire.
	if w := e.post("/r/"+core+"/unretire", e.alex, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("unretire: %d %s", w.Code, clip(w.Body.String()))
	}
	body = expect(t, e.get("/r/"+core, e.alex), 200, `data-composer`, "This room is open again")
	if strings.Contains(body, `class="room-retired"`) || strings.Contains(body, `id="retired-label"`) {
		t.Fatal("still shown retired")
	}
	// The team page: auto-retire days.
	expect(t, e.get("/teams/"+core, e.alex), 200, `name="retire_after_days"`)
	if w := e.post("/teams/"+core+"/lead", e.alex, url.Values{"lead": {""}, "lull_minutes": {"30"}, "idle_minutes": {"30"}, "retire_after_days": {"5"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("lead card: %d %s", w.Code, clip(w.Body.String()))
	}
	if b := e.get("/teams/"+core, e.alex).Body.String(); !strings.Contains(b, `name="retire_after_days" type="number" min="0" max="365" value="5"`) {
		t.Fatalf("retire days not saved:\n%s", clip(b))
	}
	expect(t, e.post("/teams/"+core+"/lead", e.alex, url.Values{"lead": {""}, "lull_minutes": {"30"}, "retire_after_days": {"400"}}), 422, "must be 0 (off) to 365")
}
