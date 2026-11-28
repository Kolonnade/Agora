package web

import (
	"net/url"
	"strings"
	"testing"
)

// TestProfileDescription (0103): a person sets, changes and clears their
// short description on Profile, a refused one is shown again with the
// reason, and it shows on the room's members list for others.
func TestProfileDescription(t *testing.T) {
	e := newEnv(t)
	expect(t, e.get("/settings/profile", e.mina), 200, `name="description"`, `maxlength="140"`, "Everyone who shares a room with you sees it")
	form := url.Values{"name": {"Mina Okafor"}, "handle": {e.mina.Handle}, "description": {"Runs the homelab and deploys"}}
	if w := e.post("/settings/profile/details", e.mina, form); w.Code != 303 {
		t.Fatalf("save: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/settings/profile", e.mina), 200, `value="Runs the homelab and deploys"`)
	form.Set("description", "ask @alex")
	expect(t, e.post("/settings/profile/details", e.mina, form), 422, "can&#39;t contain @mentions", `value="ask @alex"`, `role="alert"`)

	slug := e.createRoom(e.alex, "studio")
	e.addMember(slug, e.alex, e.mina)
	body := expect(t, e.get("/r/"+slug, e.alex), 200, `class="members-peek-desc truncate"`)
	list := body[strings.Index(body, `class="members-peek-list"`):]
	if !strings.Contains(list[:strings.Index(list, "Manage members")], "Runs the homelab and deploys") {
		t.Errorf("members list lacks Mina's description: %s", clip(list))
	}

	form.Set("description", "")
	if w := e.post("/settings/profile/details", e.mina, form); w.Code != 303 {
		t.Fatalf("clear: %d %s", w.Code, clip(w.Body.String()))
	}
	if body := expect(t, e.get("/r/"+slug, e.alex), 200); strings.Contains(body, "Runs the homelab") {
		t.Error("a cleared description still shows")
	}
}
