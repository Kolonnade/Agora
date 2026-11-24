package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Room floors (0099): the /floors page and the sidebar's filter. The
// choice is per device, in the agora_floor cookie; the Rooms label names
// the chosen floor; what waits on the other floors is signalled (the
// Other floors line, the icon's dot); the Basement lists the viewer's
// pending rooms with Restore.
func TestFloorsWeb(t *testing.T) {
	e := newEnv(t)
	home := e.createRoom(e.alex, "home")
	garage := e.createRoom(e.alex, "garage")
	shop := e.createRoom(e.alex, "shop")
	e.addMember(shop, e.alex, e.mina)

	// The page: every floor, the forms; the Basement section only while a
	// room waits there.
	expect(t, e.get("/floors", e.alex), 200, "Ground floor", `action="/floors"`, "New floor", `name="name"`)
	// No floor chosen yet: the sidebar lists every room, and the label
	// says Rooms.
	body := expect(t, e.get("/r/"+home, e.alex), 200, `data-floors-open`, `id="rooms-label" data-floor-name`, ">Rooms</span>")
	for _, slug := range []string{home, garage, shop} {
		if !strings.Contains(body, `data-slug="`+slug+`"`) {
			t.Fatalf("room %s missing from the unfiltered sidebar", slug)
		}
	}

	// A second floor, and two rooms on it.
	var made struct {
		Floor struct{ ID, Name string }
	}
	if c := e.apiJSON("POST", "/api/v1/me/floors", e.alex, map[string]string{"name": "Development"}, &made); c != http.StatusCreated {
		t.Fatalf("create floor: %d", c)
	}
	dev := made.Floor.ID
	for _, slug := range []string{home, garage} {
		if c := e.apiJSON("PUT", "/api/v1/floors/"+dev+"/rooms/"+slug, e.alex, map[string]string{"room": slug}, nil); c != http.StatusOK {
			t.Fatalf("move %s: %d", slug, c)
		}
	}

	// Choosing (a link: ?floor=) sets the per-device cookie and comes
	// back, and the page offers moving rooms onto each floor. The sidebar
	// then shows only that floor's rooms -- plus the room you are in, even
	// when it is on another floor -- and the label names the floor.
	w := e.get("/floors?floor="+dev+"&next=/r/"+shop, e.alex)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/"+shop {
		t.Fatalf("choose floor: %d %s", w.Code, w.Header().Get("Location"))
	}
	cs := w.Result().Cookies()
	if len(cs) != 1 || cs[0].Name != "agora_floor" || cs[0].Value != dev {
		t.Fatalf("choice cookies: %+v", cs)
	}
	withFloor := func(path string) string {
		r := httptest.NewRequest("GET", testBase+path, nil)
		r.Header.Set("X-Test-Member", e.alex.ID)
		for _, c := range cs {
			r.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("with floor cookie %s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	body = withFloor("/r/" + home)
	if !strings.Contains(body, "Rooms") || !strings.Contains(body, ">Development</span>") {
		t.Fatal("the label does not name the chosen floor")
	}
	if !strings.Contains(body, `data-slug="`+home+`"`) || !strings.Contains(body, `data-slug="`+garage+`"`) {
		t.Fatal("the chosen floor's rooms missing")
	}
	if strings.Contains(body, `data-slug="`+shop+`"`) {
		t.Fatal("another floor's room listed while the floor is chosen")
	}
	if !strings.Contains(body, "data-other-floors") {
		t.Fatal("no Other floors line")
	}
	// The room you are in stays listed, even on another floor.
	body = withFloor("/r/" + shop)
	if !strings.Contains(body, `data-slug="`+shop+`"`) || !strings.Contains(body, `aria-current="page"`) {
		t.Fatal("the current room hidden by the floor filter")
	}

	// Mina talks in shop, on the other floor: the line and the dot count
	// it (mention: accent).
	if w := e.post("/r/"+shop+"/messages", e.mina, url.Values{"body": {"hello @alex"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("post: %d %s", w.Code, clip(w.Body.String()))
	}
	body = withFloor("/r/" + home)
	if !strings.Contains(body, `data-other-floors`) || !strings.Contains(body, "@1<") {
		t.Fatalf("the Other floors line does not count the mention:\n%s", clip(body))
	}
	if !strings.Contains(body, `class="floor-dot is-mention"`) {
		t.Fatal("no mention dot on the floors icon")
	}

	// Another device, without the cookie, sees every room: per device.
	expect(t, e.get("/r/"+home, e.alex), 200, `data-slug="`+shop+`"`)

	// The page moves rooms onto each floor (the new floor's checklist); a
	// floor with rooms is not removable, an empty one is.
	body = expect(t, e.get("/floors", e.alex), 200, "Development", "Move a room here", `value="`+shop+`"`,
		`action="/floors/`+dev+`/rename"`, "Move or delete its 2 rooms")
	if strings.Contains(body, `action="/floors/`+dev+`/remove"`) {
		t.Fatal("a floor with rooms offers Remove floor")
	}
	var empty struct {
		Floor struct{ ID, Name string }
	}
	if c := e.apiJSON("POST", "/api/v1/me/floors", e.alex, map[string]string{"name": "Attic"}, &empty); c != http.StatusCreated {
		t.Fatalf("create empty floor: %d", c)
	}
	expect(t, e.get("/floors", e.alex), 200, `action="/floors/`+empty.Floor.ID+`/remove"`, "Remove floor")

	// Choosing all rooms again (the empty value) clears the filter.
	if w := e.get("/floors?floor=&next=/r/"+home, e.alex); w.Code != http.StatusSeeOther {
		t.Fatalf("choose all: %d", w.Code)
	}
	expect(t, e.get("/r/"+home, e.alex), 200, `data-slug="`+shop+`"`)

	// The Basement: a deleted room waits 14 days, with Restore, and only
	// its owner sees it. Restoring returns it to the floor it came from.
	if w := e.apiJSON("DELETE", "/api/v1/rooms/"+garage+"?confirm="+garage, e.alex, nil, nil); w != 202 {
		t.Fatalf("delete garage: %d", w)
	}
	body = expect(t, e.get("/floors", e.alex), 200, "Basement", "demolished in", "Restore",
		`action="/floors/basement/`+garage+`/restore"`)
	if !strings.Contains(body, "Development") {
		t.Fatal("the floors page lost the floors to the Basement")
	}
	if strings.Contains(expect(t, e.get("/floors", e.mina), 200), "Basement") {
		t.Fatal("a member sees the owner's Basement")
	}
	if w := e.post("/floors/basement/"+garage+"/restore", e.alex, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("restore: %d %s", w.Code, clip(w.Body.String()))
	}
	body = expect(t, e.get("/floors", e.alex), 200, "Development")
	if strings.Contains(body, "demolished in") {
		t.Fatal("the restored room still in the Basement")
	}
	// Restored to the floor it came from.
	var on bool
	if err := e.st.Pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM room_members rm JOIN rooms r ON r.id = rm.room_id
		WHERE rm.member_id = $1 AND r.slug = $2 AND rm.floor_id = $3)`, e.alex.ID, garage, dev).Scan(&on); err != nil {
		_ = err
	}
	if !on {
		t.Fatal("the restored room did not land on its floor")
	}

	// A room created while on the floor lands there (0099): from All rooms
	// it lands on Ground floor.
	if w := e.post("/rooms", e.alex, url.Values{"name": {"attic"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("create attic: %d %s", w.Code, clip(w.Body.String()))
	}
	// No floor chosen: Ground floor.
	var ground string
	if err := e.st.Pool.QueryRow(context.Background(), `SELECT f.id FROM room_floors f WHERE f.member_id = $1 AND f.ground`, e.alex.ID).Scan(&ground); err != nil {
		t.Fatal(err)
	}
	if err := e.st.Pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM room_members rm JOIN rooms r ON r.id = rm.room_id
		JOIN members m ON m.id = rm.member_id WHERE m.handle = 'alex' AND r.slug = 'attic' AND rm.floor_id = $1)`, ground).Scan(&on); err != nil {
		t.Fatal(err)
	}
	if !on {
		t.Fatal("a room created from All rooms did not land on Ground floor")
	}
}
