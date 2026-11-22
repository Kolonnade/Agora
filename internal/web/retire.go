package web

import (
	"net/http"
	"net/url"
)

// retireRoom retires (archives) a room through the API (0024).
func (u *UI) retireRoom(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.retireCall(w, r, v, "retire")
}

// unretireRoom opens a retired room again (owner only).
func (u *UI) unretireRoom(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.retireCall(w, r, v, "unretire")
}

func (u *UI) retireCall(w http.ResponseWriter, r *http.Request, v *viewer, action string) {
	rm, err := u.st.RoomFor(r.Context(), r.PathValue("room"), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	// The retire form's Prepare a zip archive checkbox (0033).
	var body any
	archive := action == "retire" && r.PostFormValue("archive") == "1"
	if archive {
		body = map[string]any{"archive": true}
	}
	res := u.apiCall(r, "POST", "/api/v1/rooms/"+url.PathEscape(rm.ID)+"/"+action, body)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	if archive {
		// The settings page shows the notice and lists the archive.
		http.Redirect(w, r, "/r/"+url.PathEscape(rm.Slug)+"/settings?done=archiving#s-archive", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, roomURL(rm.Slug), http.StatusSeeOther)
}
