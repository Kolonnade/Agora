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
	res := u.apiCall(r, "POST", "/api/v1/rooms/"+url.PathEscape(rm.ID)+"/"+action, nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, roomURL(rm.Slug), http.StatusSeeOther)
}
