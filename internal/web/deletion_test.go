package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Deleting a room (0032): the settings page says when it will be deleted;
// deleting hides it at once and leads to the profile, which lists it with
// its date and a Cancel deletion button; cancelling brings it back.
func TestRoomDeletionWeb(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "doomed")
	e.addMember(slug, e.alex, e.mina)
	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, "hides it from all 2 members", "in 14 days, on ", "cancel the deletion from your")
	expect(t, e.get("/settings/profile", e.alex), 200)
	if body := expect(t, e.get("/settings/profile", e.alex), 200); strings.Contains(body, "Rooms pending deletion") {
		t.Fatal("pending section with nothing pending")
	}

	w := e.post("/r/"+slug+"/delete", e.alex, url.Values{"confirm": {slug}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings/profile?done=room-deleting#p-pending" {
		t.Fatalf("delete: %d %s", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get("/r/"+slug, e.alex), 404)
	expect(t, e.get("/r/"+slug, e.mina), 404)
	if body := expect(t, e.get("/sidebar", e.alex), 200); strings.Contains(body, "/r/"+slug+`"`) {
		t.Fatal("pending room in the sidebar")
	}
	expect(t, e.get("/settings/profile?done=room-deleting", e.alex), 200, "Room scheduled for deletion.",
		"Rooms pending deletion", "#"+slug, "Deleted on <time", "in 13 days", `action="/settings/profile/rooms/`+slug+`/restore"`, "Cancel deletion")
	if body := expect(t, e.get("/settings/profile", e.mina), 200); strings.Contains(body, "Rooms pending deletion") {
		t.Fatal("a member sees the owner's pending room")
	}
	// Only the owner can cancel.
	if w := e.post("/settings/profile/rooms/"+slug+"/restore", e.mina, nil); w.Code != http.StatusNotFound {
		t.Fatalf("member restores: %d", w.Code)
	}
	w = e.post("/settings/profile/rooms/"+slug+"/restore", e.alex, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/"+slug {
		t.Fatalf("restore: %d %s", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get("/r/"+slug, e.mina), 200, "Deletion cancelled by")
	if body := expect(t, e.get("/settings/profile", e.alex), 200); strings.Contains(body, "Rooms pending deletion") {
		t.Fatal("still listed as pending")
	}
}
