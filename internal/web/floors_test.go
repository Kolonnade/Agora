package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Room floors (0099, 0122): the /floors page and the sidebar. You always
// choose a room, never a floor: opening a room shows its floor in the
// sidebar and remembers it per device, in the agora_floor cookie; the
// label names the floor and opens the room picker; rooms on other floors
// with something waiting are listed under "Waiting elsewhere"; the phone's
// menu button has a dot; the Basement lists the viewer's pending rooms
// with Restore.
func TestFloorsWeb(t *testing.T) {
	e := newEnv(t)
	home := e.createRoom(e.alex, "home")
	garage := e.createRoom(e.alex, "garage")
	shop := e.createRoom(e.alex, "shop")
	e.addMember(shop, e.alex, e.mina)

	// The page manages the floors; choosing one to show is gone (0122).
	body := expect(t, e.get("/floors", e.alex), 200, "Ground floor", `action="/floors"`, "New floor", `name="name"`)
	if strings.Contains(body, "Show in the sidebar") || strings.Contains(body, "/floors?floor=") {
		t.Fatal("the Floors page still offers choosing a floor")
	}
	// One floor: the sidebar lists every room; the label says Rooms and
	// opens the picker (a link to /jump without script); nothing to
	// follow, so no cookie. No floors icon, no Other floors line.
	w := e.get("/r/"+home, e.alex)
	body = expect(t, w, 200, `<a class="sidebar-label-floor" id="rooms-label" href="/jump" data-jump-open`, `>Rooms<svg`)
	for _, slug := range []string{home, garage, shop} {
		if !strings.Contains(body, `data-slug="`+slug+`"`) {
			t.Fatalf("room %s missing from the sidebar", slug)
		}
	}
	for _, gone := range []string{"data-floors-open", "data-other-floors", "floor-dot", "room-visiting", "Waiting elsewhere", `class="room-floor`} {
		if strings.Contains(body, gone) {
			t.Fatalf("one floor: the sidebar has %q", gone)
		}
	}
	if len(w.Result().Cookies()) != 0 {
		t.Fatalf("one floor: a cookie set: %+v", w.Result().Cookies())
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
	ground := ground0(t, e)

	// A device keeps its cookies between pages.
	jar := map[string]*http.Cookie{}
	open := func(path string) (string, []*http.Cookie) {
		t.Helper()
		r := httptest.NewRequest("GET", testBase+path, nil)
		r.Header.Set("X-Test-Member", e.alex.ID)
		for _, c := range jar {
			r.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		cs := rec.Result().Cookies()
		for _, c := range cs {
			jar[c.Name] = c
		}
		return rec.Body.String(), cs
	}
	floorCookie := func(cs []*http.Cookie) string {
		for _, c := range cs {
			if c.Name == "agora_floor" {
				return c.Value
			}
		}
		return ""
	}

	// Opening a room shows its floor: shop is on Ground floor, so the
	// sidebar shows Ground floor's rooms, and the device remembers it.
	body, cs := open("/r/" + shop)
	if floorCookie(cs) != ground {
		t.Fatalf("opening #shop: floor cookie %q, want Ground floor %q", floorCookie(cs), ground)
	}
	if !strings.Contains(body, `>Ground floor<svg`) || strings.Contains(body, `data-slug="`+home+`"`) {
		t.Fatalf("opening #shop: the sidebar does not show Ground floor:\n%s", clip(body))
	}
	// Opening a room on another floor moves the sidebar there (0122): no
	// "visiting", the label names the floor, the cookie follows.
	body, cs = open("/r/" + home)
	if floorCookie(cs) != dev {
		t.Fatalf("opening #home: floor cookie %q, want Development", floorCookie(cs))
	}
	if !strings.Contains(body, `>Development<svg`) {
		t.Fatal("the label does not name the room's floor")
	}
	if !strings.Contains(body, `data-slug="`+home+`"`) || !strings.Contains(body, `data-slug="`+garage+`"`) {
		t.Fatal("the room's floor's rooms missing")
	}
	if strings.Contains(body, `data-slug="`+shop+`"`) {
		t.Fatal("another floor's room listed (nothing waits in it)")
	}
	if strings.Contains(body, "visiting") {
		t.Fatal("a room marked visiting")
	}
	// The picker's data: every room on any floor, with its floor, and
	// the floors in order with the one shown.
	if !strings.Contains(body, `&#34;slug&#34;:&#34;`+shop+`&#34;`) || !strings.Contains(body, `&#34;floor&#34;:&#34;`+ground+`&#34;`) {
		t.Fatal("the picker's rooms leave out another floor's room, or its floor")
	}
	if !strings.Contains(body, `data-floors="{&#34;shown&#34;:&#34;`+dev+`&#34;,&#34;floors&#34;:[{&#34;id&#34;:&#34;`+ground+`&#34;,&#34;name&#34;:&#34;Ground floor&#34;},{&#34;id&#34;:&#34;`+dev+`&#34;,&#34;name&#34;:&#34;Development&#34;}]}"`) {
		i := strings.Index(body, "data-floors=")
		t.Fatalf("the picker's floors:\n%s", clip(body[max(i, 0):]))
	}
	// The room's title opens the picker; on a desktop the floor is named
	// beside it.
	if !strings.Contains(body, `<a class="room-title-link" href="/jump" data-jump-open`) || !strings.Contains(body, `<span class="room-floor hide-phone"><span class="sr-only">on </span>Development</span>`) {
		t.Fatal("the room's title does not open the picker or name the floor")
	}
	// The room's own menu offers Move to floor…: the viewer's other
	// floors, each a button; its own floor is marked, not offered.
	body, _ = open("/r/" + shop)
	if !strings.Contains(body, `action="/r/`+shop+`/floor"`) || !strings.Contains(body, `name="floor" value="`+dev+`">Development</button>`) ||
		!strings.Contains(body, `Ground floor <span class="text-faint">(this room's floor)</span>`) {
		i := strings.Index(body, "room-menu")
		if i < 0 {
			i = 0
		}
		t.Fatalf("no Move to floor… in the room's menu:\n%s", clip(body[i:]))
	}
	// Nothing waits anywhere: no menu dot.
	if !strings.Contains(body, `data-menu-dot hidden`) {
		t.Fatal("a menu dot with nothing waiting")
	}

	// Mina mentions alex in shop, on the other floor: from #home it is
	// listed under "Waiting elsewhere", naming its floor, and the phone's
	// menu dot says mention.
	if w := e.post("/r/"+shop+"/messages", e.mina, url.Values{"body": {"hello @alex"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("post: %d %s", w.Code, clip(w.Body.String()))
	}
	body, _ = open("/r/" + home)
	i := strings.Index(body, `<span id="elsewhere-label">Waiting elsewhere</span>`)
	if i < 0 {
		t.Fatalf("no Waiting elsewhere:\n%s", clip(body))
	}
	if j := strings.Index(body[i:], `data-slug="`+shop+`"`); j < 0 || !strings.Contains(body[i:], `<span class="room-floor-tag"><span class="sr-only">on </span>Ground floor</span><span class="count count-mention">@1`) {
		t.Fatalf("Waiting elsewhere does not list #shop with its floor and mention:\n%s", clip(body[i:]))
	}
	if !strings.Contains(body, `<span class="menu-dot is-mention" aria-hidden="true" data-menu-dot></span>`) || !strings.Contains(body, `data-any-unread="mention"`) {
		t.Fatal("no mention dot on the menu button")
	}
	// The live refresh carries it all.
	expect(t, e.get("/sidebar?room="+home, e.alex), 200, "Waiting elsewhere", `data-floors=`, `data-any-unread="mention"`)
	// In shop itself, the mention isn't waiting elsewhere.
	body, _ = open("/r/" + shop)
	if strings.Contains(body, "Waiting elsewhere") || !strings.Contains(body, `data-menu-dot hidden`) {
		t.Fatal("the room you are in counted as waiting")
	}

	// Move to floor… (the room's menu) moves the viewer's room and comes
	// back to the room, whose floor the sidebar then shows.
	if w := e.post("/r/"+shop+"/floor", e.alex, url.Values{"floor": {dev}, "next": {"/r/" + shop}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/"+shop {
		t.Fatalf("move to floor: %d %s", w.Code, w.Header().Get("Location"))
	}
	if body, cs = open("/r/" + shop); floorCookie(cs) != dev || !strings.Contains(body, `>Development<svg`) {
		t.Fatal("the moved room's floor is not shown")
	}
	// Mina's arrangement is her own: shop is still on her Ground floor.
	if c := e.apiJSON("PUT", "/api/v1/floors/"+dev+"/rooms/"+shop, e.mina, nil, nil); c != http.StatusNotFound {
		t.Fatalf("mina moves to alex's floor: %d", c)
	}
	// Back to Ground floor for the rest of the test.
	if w := e.post("/r/"+shop+"/floor", e.alex, url.Values{"floor": {ground}}); w.Code != http.StatusSeeOther {
		t.Fatalf("move back: %d", w.Code)
	}

	// Away from a room the sidebar keeps the device's floor; another
	// device, without the cookie, sees every room.
	if body, cs = open("/teams"); len(cs) != 0 || !strings.Contains(body, `>Development<svg`) || strings.Contains(body, `data-slug="`+shop+`"`) {
		t.Fatalf("a page that isn't a room changed the floor or lost it: %+v", cs)
	}
	expect(t, e.get("/teams", e.alex), 200, `data-slug="`+shop+`"`)
	// Old links to choose a floor still set the cookie and come back.
	w = e.get("/floors?floor="+dev+"&next=/r/"+shop, e.alex)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/"+shop || len(w.Result().Cookies()) != 1 || w.Result().Cookies()[0].Value != dev {
		t.Fatalf("old choose link: %d %s %+v", w.Code, w.Header().Get("Location"), w.Result().Cookies())
	}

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

	// New floor (the switcher's row, or the page's form): the room
	// checklist opens first, and only its form (a POST) creates the floor,
	// with the ticked rooms on it. No GET makes one.
	n0 := floorCount(t, e)
	if w := e.post("/floors", e.alex, url.Values{"name": {"Workshop"}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/floors/new?name=Workshop" {
		t.Fatalf("the page's form: %d %s", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get("/floors/new?name=Workshop&next=/r/"+home, e.alex), 200, "New floor: Workshop", `action="/floors/new"`,
		`name="rooms" value="`+home+`"`, `name="rooms" value="`+shop+`"`, `name="next" value="/r/`+home+`"`, "Create floor")
	e.get("/floors?new=Sneaky", e.alex)
	if floorCount(t, e) != n0 {
		t.Fatal("a GET made a floor")
	}
	if w := e.post("/floors/new", e.alex, url.Values{"name": {"Workshop"}, "rooms": {shop}, "next": {"/r/" + home}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/"+home {
		t.Fatalf("create from the checklist: %d %s %s", w.Code, w.Header().Get("Location"), clip(w.Body.String()))
	}
	if floorCount(t, e) != n0+1 {
		t.Fatal("the checklist did not make the floor")
	}
	var onWorkshop bool
	if err := e.st.Pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM room_members rm JOIN rooms r ON r.id = rm.room_id
		JOIN room_floors f ON f.id = rm.floor_id WHERE rm.member_id = $1 AND r.slug = $2 AND f.name = 'Workshop')`, e.alex.ID, shop).Scan(&onWorkshop); err != nil || !onWorkshop {
		t.Fatalf("the ticked room is not on the new floor: %v", err)
	}
	if w := e.post("/r/"+shop+"/floor", e.alex, url.Values{"floor": {ground0(t, e)}}); w.Code != http.StatusSeeOther {
		t.Fatalf("move back: %d", w.Code)
	}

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
	// Restore comes back naming the room, for the raise animation.
	w = e.post("/floors/basement/"+garage+"/restore", e.alex, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/floors?restored="+garage {
		t.Fatalf("restore: %d %s %s", w.Code, w.Header().Get("Location"), clip(w.Body.String()))
	}
	body = expect(t, e.get("/floors?restored="+garage, e.alex), 200, "Development", "back from the Basement", `data-slug="`+garage+`"`)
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
	if err := e.st.Pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM room_members rm JOIN rooms r ON r.id = rm.room_id
		JOIN members m ON m.id = rm.member_id WHERE m.handle = 'alex' AND r.slug = 'attic' AND rm.floor_id = $1)`, ground).Scan(&on); err != nil {
		t.Fatal(err)
	}
	if !on {
		t.Fatal("a room created from All rooms did not land on Ground floor")
	}
}

// floorCount is how many floors alex has.
func floorCount(t *testing.T, e *env) int {
	t.Helper()
	var n int
	if err := e.st.Pool.QueryRow(context.Background(), `SELECT count(*) FROM room_floors WHERE member_id = $1`, e.alex.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ground0 is alex's Ground floor.
func ground0(t *testing.T, e *env) string {
	t.Helper()
	var id string
	if err := e.st.Pool.QueryRow(context.Background(), `SELECT id FROM room_floors WHERE member_id = $1 AND ground`, e.alex.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
