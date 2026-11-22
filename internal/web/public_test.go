package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// A public room (0019): the owner makes it public from its settings, with a
// confirmation; members see that it is public; the owner makes it private
// again.
func TestPublicRoomWeb(t *testing.T) {
	e := newEnv(t)
	core := e.createRoom(e.alex, "core")
	e.addMember(core, e.alex, e.mina)
	expect(t, e.get("/r/"+core+"/settings", e.alex), 200, `id="s-public"`, "Private: only this room's members can read it.", `action="/r/`+core+`/public"`, "Make public")
	if b := expect(t, e.get("/r/"+core+"/settings", e.mina), 200, "Private: only this room's members can read it."); strings.Contains(b, `/public"`) {
		t.Fatal("publishing offered to a member")
	}
	if w := e.post("/r/"+core+"/public", e.mina, url.Values{"public": {"1"}}); w.Code != http.StatusForbidden {
		t.Fatalf("member publishes: %d", w.Code)
	}
	w := e.post("/r/"+core+"/public", e.alex, url.Values{"public": {"1"}})
	if w.Code != http.StatusSeeOther || !strings.HasSuffix(w.Header().Get("Location"), "#s-public") {
		t.Fatalf("publish: %d %s", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get("/r/"+core+"/settings", e.alex), 200, "This room is public", "/api/v1/public/rooms/"+core, "Make private")
	if b := expect(t, e.get("/r/"+core+"/settings", e.mina), 200, "This room is public"); strings.Contains(b, "Make private") {
		t.Fatal("unpublishing offered to a member")
	}
	expect(t, e.get("/r/"+core, e.mina), 200, "Made this room public")
	if w := e.post("/r/"+core+"/public", e.alex, url.Values{"public": {"0"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("unpublish: %d", w.Code)
	}
	expect(t, e.get("/r/"+core+"/settings", e.alex), 200, "Private: only this room's members can read it.")
}
