package web

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// Room floors (issue 0099): each person's own arrangement of the rooms
// they belong to. /floors is a plain page (every control a form or link,
// so it works without JavaScript) to make, rename, reorder and remove
// floors and move rooms between them. The sidebar shows one floor's rooms
// at a time: the floor of the room you open (0122) -- you always choose a
// room, and the floor follows. It is remembered per device, in the
// agora_floor cookie — like the sidebar toggle's (0092), not a pref.

// floorCookieName is the per-device chosen floor: a floor id, or "" for
// all rooms.
const floorCookieName = "agora_floor"

// floorCookie reads the chosen floor from the request's cookie. The id is
// validated against the viewer's own floors in sidebar(); a stale or
// forged value falls back to all rooms.
func floorCookie(r *http.Request) string {
	c, err := r.Cookie(floorCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// rememberFloor remembers the floor the sidebar shows on this device.
func rememberFloor(w http.ResponseWriter, floor string) {
	http.SetCookie(w, &http.Cookie{Name: floorCookieName, Value: floor, Path: "/",
		MaxAge: int((365 * 24 * time.Hour) / time.Second), SameSite: http.SameSiteLaxMode})
}

// setFloorCookie remembers the chosen floor on this device and redirects
// back. Nothing in the app links to it any more (0122: opening a room
// moves the sidebar to its floor); it stays for old bookmarks.
func setFloorCookie(w http.ResponseWriter, r *http.Request, floor, next string) {
	rememberFloor(w, floor)
	http.Redirect(w, r, localNext(next, "/"), http.StatusSeeOther)
}

// floorRoom is one room on a floor card: which floors it could move to.
type floorRoom struct {
	Slug, Name string
	To         []store.Floor // the viewer's other floors
	Unread     int64
	Mentions   int64
}

// floorCard is one floor on the /floors page.
type floorCard struct {
	ID               string
	Name             string
	Ground           bool
	Rooms            int         // how many of the viewer's rooms are on it
	Unread, Mentions int64       // what waits in them
	Rows             []floorRoom // the rooms, by name
	NotHere          []floorRoom // the viewer's rooms on other floors, to move here
	Up, Down         string      // reorder links, when they exist
}

// basementRoom is one of the viewer's rooms pending deletion (the
// Basement, 0099): demolished in a countdown, with Restore.
type basementRoom struct {
	Slug, Name string
	DeleteOn   string
	Days       int
}

type floorsData struct {
	Floors      []floorCard
	Basement    []basementRoom
	Teams       []teamFloorOffer // "Make a floor for each team"
	HasBasement bool
}

// teamFloorOffer is a team with rooms the viewer could put on one floor.
type teamFloorOffer struct {
	Slug, Name string
	Rooms      int
}

// floorsPage lists the viewer's floors and manages them: create, rename,
// reorder and remove floors, move rooms between floors, and restore
// Basement rooms. ?floor= (old links) still chooses the sidebar's floor.
func (u *UI) floorsPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	ctx := r.Context()
	// ?floor= chooses (old links; 0122 removed choosing a floor on its
	// own): set the per-device cookie and come back.
	if r.URL.Query().Has("floor") {
		setFloorCookie(w, r, r.URL.Query().Get("floor"), r.URL.Query().Get("next"))
		return
	}
	d := &floorsData{}
	fs, err := u.st.ListFloors(ctx, v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	allRooms, err := u.st.RoomsFor(ctx, v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	// Which of the viewer's rooms are on each floor, and what each room
	// could move to. Retired rooms stay listed apart; pending ones are in
	// the Basement.
	for _, f := range fs {
		card := floorCard{ID: f.ID, Name: f.Name, Ground: f.Ground, Rooms: f.Rooms, Unread: f.Unread, Mentions: f.Mentions}
		rs, err := u.st.RoomsOnFloor(ctx, v.M.ID, f.ID)
		if err != nil {
			u.serverError(w, r, err)
			return
		}
		var to []store.Floor
		for _, o := range fs {
			if o.ID != f.ID {
				to = append(to, o)
			}
		}
		for _, rm := range rs {
			card.Rows = append(card.Rows, floorRoom{Slug: rm.Slug, Name: rm.Name, To: to, Unread: rm.Unread, Mentions: rm.Mentions})
		}
		onFloor := map[string]bool{}
		for _, rm := range rs {
			onFloor[rm.ID] = true
		}
		for _, rm := range allRooms {
			if !rm.Retired() && !onFloor[rm.ID] {
				// The floor's room checklist (0099): move a room here.
				card.NotHere = append(card.NotHere, floorRoom{Slug: rm.Slug, Name: rm.Name})
			}
		}
		d.Floors = append(d.Floors, card)
	}
	for i := range d.Floors {
		if i > 0 {
			d.Floors[i].Up = "/floors/" + url.PathEscape(d.Floors[i].ID) + "/up"
		}
		if i < len(d.Floors)-1 {
			d.Floors[i].Down = "/floors/" + url.PathEscape(d.Floors[i].ID) + "/down"
		}
	}
	// The Basement (0099): the viewer's own rooms pending deletion.
	pending, err := u.st.PendingDeletions(ctx, v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	for _, rm := range pending {
		days := int(time.Until(rm.DeleteAt).Hours() / 24)
		if days < 0 {
			days = 0
		}
		d.Basement = append(d.Basement, basementRoom{Slug: rm.Slug, Name: rm.Name,
			DeleteOn: rm.DeleteAt.In(v.Loc).Format("Mon 2 Jan 2006"), Days: days})
	}
	d.HasBasement = len(d.Basement) > 0
	// "Make a floor for each team": one offer per team with rooms.
	d.Teams = u.teamFloors(ctx, v, allRooms)
	p := &page{Title: "Floors · Agora", Me: &v.M, Heading: "Floors", Data: d}
	side, _, err := u.sidebar(ctx, v, "", "floors")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	p.Side = side
	if r.URL.Query().Get("done") == "floor" {
		p.Notice = &notice{Kind: "success", Text: "The floor is removed. Its Basement rooms went to your Ground floor."}
	}
	if slug := r.URL.Query().Get("restored"); slug != "" {
		p.Notice = &notice{Kind: "success", Text: "#" + slug + " is back from the Basement, on the floor it came from."}
	}
	u.render(w, r, http.StatusOK, "floors", p)
}

// teamFloors offers one floor per team the viewer's rooms are linked to
// ("Make a floor for each team"): each with how many of the viewer's
// rooms are in it.
func (u *UI) teamFloors(ctx context.Context, v *viewer, all []store.Room) []teamFloorOffer {
	teams, err := u.st.TeamsFor(ctx, v.M.ID)
	if err != nil {
		return nil
	}
	rooms := map[string]int{}
	for _, rm := range all {
		if rm.Team != nil && !rm.Retired() {
			rooms[*rm.Team]++
		}
	}
	var offers []teamFloorOffer
	for _, t := range teams {
		if rooms[t.Slug] > 0 {
			offers = append(offers, teamFloorOffer{Slug: t.Slug, Name: t.Name, Rooms: rooms[t.Slug]})
		}
	}
	sort.Slice(offers, func(i, j int) bool { return offers[i].Name < offers[j].Name })
	return offers
}

// floorsNewPage is the new-floor room checklist (0099): the name comes from
// the switcher (typing offers "New floor") or the Floors page's form; the
// rooms are ticked here, and the form creates the floor — no GET ever
// makes one.
func (u *UI) floorsNewPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		http.Redirect(w, r, "/floors", http.StatusSeeOther)
		return
	}
	d := struct {
		Name, Next string
		Rooms      []floorRoom
	}{Name: name, Next: localNext(r.URL.Query().Get("next"), "/floors")}
	rooms, err := u.st.RoomsFor(r.Context(), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	for _, rm := range rooms {
		if !rm.Retired() {
			d.Rooms = append(d.Rooms, floorRoom{Slug: rm.Slug, Name: rm.Name})
		}
	}
	p := &page{Title: "New floor · Agora", Me: &v.M, Heading: "New floor", Data: d}
	if p.Side, _, err = u.sidebar(r.Context(), v, "", "floors"); err != nil {
		u.serverError(w, r, err)
		return
	}
	u.render(w, r, http.StatusOK, "floors_new", p)
}

// createFloorForm handles the new-floor checklist's form (0099): create
// the floor, then move each ticked room onto it.
func (u *UI) createFloorForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	_ = r.ParseForm()
	res := u.apiCall(r, "POST", "/api/v1/me/floors", map[string]string{"name": r.PostFormValue("name")})
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	var out struct {
		Floor struct {
			ID string `json:"id"`
		} `json:"floor"`
	}
	_ = res.Decode(&out)
	for _, room := range r.PostForm["rooms"] {
		if mv := u.apiCall(r, "PUT", "/api/v1/floors/"+url.PathEscape(out.Floor.ID)+"/rooms/"+url.PathEscape(room), nil); !mv.OK() {
			u.apiFailure(w, r, mv)
			return
		}
	}
	http.Redirect(w, r, localNext(r.PostFormValue("next"), "/floors"), http.StatusSeeOther)
}

// createFloorFromPageForm handles the plain new-floor form on /floors (the
// page's own form, not the checklist): it names the floor and opens the
// checklist to pick its rooms.
func (u *UI) createFloorFromPageForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		http.Redirect(w, r, "/floors", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/floors/new?name="+url.QueryEscape(name), http.StatusSeeOther)
}

// renameFloorForm renames one of the viewer's floors.
func (u *UI) renameFloorForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "PATCH", "/api/v1/floors/"+url.PathEscape(r.PathValue("id")), map[string]string{"name": r.PostFormValue("name")})
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/floors", http.StatusSeeOther)
}

// moveRoomForm moves a room onto another of the viewer's floors: the
// room's row on /floors is one form with the target floor in a select.
func (u *UI) moveRoomForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "PUT", "/api/v1/floors/"+url.PathEscape(r.PostFormValue("floor"))+"/rooms/"+url.PathEscape(r.PostFormValue("room")), nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/floors", http.StatusSeeOther)
}

// removeFloorForm removes one of the viewer's empty floors.
func (u *UI) removeFloorForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "DELETE", "/api/v1/floors/"+url.PathEscape(r.PathValue("id")), nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/floors?done=floor", http.StatusSeeOther)
}

// reorderFloorForm moves a floor in the order: up or down one place.
func (u *UI) reorderFloorForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	fs, err := u.st.ListFloors(r.Context(), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	id := r.PathValue("id")
	dir := r.PathValue("dir")
	if dir != "up" && dir != "down" {
		http.Redirect(w, r, "/floors", http.StatusSeeOther)
		return
	}
	to := 0
	for i, f := range fs {
		if f.ID != id {
			continue
		}
		to = i
		if dir == "up" && i > 0 {
			to = i - 1
		}
		if dir == "down" && i < len(fs)-1 {
			to = i + 1
		}
	}
	res := u.apiCall(r, "PATCH", "/api/v1/floors/"+url.PathEscape(id), map[string]any{"to": to})
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/floors", http.StatusSeeOther)
}

// roomFloorForm moves the room onto one of the viewer's floors (0099), from
// the room's own menu (Move to floor…): the floor is in the viewer's own
// arrangement, so every member of the room gets the choice, not just its
// owner. It comes back to the room.
func (u *UI) roomFloorForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "PUT", "/api/v1/floors/"+url.PathEscape(r.PostFormValue("floor"))+"/rooms/"+url.PathEscape(r.PathValue("room")), nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, localNext(r.PostFormValue("next"), "/r/"+url.PathEscape(r.PathValue("room"))), http.StatusSeeOther)
}

// restoreBasementForm restores one of the viewer's rooms pending deletion
// (the Basement, 0099): it returns to the floor it came from, or Ground
// floor if that floor is gone (RemoveFloor re-points them).
func (u *UI) restoreBasementForm(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "POST", "/api/v1/rooms/"+url.PathEscape(r.PathValue("room"))+"/restore", nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	// ?restored= names the room for the page's "raise" animation (0099).
	http.Redirect(w, r, "/floors?restored="+url.QueryEscape(r.PathValue("room")), http.StatusSeeOther)
}
