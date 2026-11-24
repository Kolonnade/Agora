package web

import (
	"net/http"
	"time"
)

// The pinned Account section (issue 0100). When the room list plus the
// full Account list would not fit, the section pins to the bottom of the
// sidebar's scroller (sticky, so nothing changes when everything fits):
// the rooms scroll behind it, and the links stay reachable without
// scrolling past every room.

// accountCookie remembers the section's state per device, like the sidebar
// toggle's cookie (0092): "open" shows every link; anything else (or no
// cookie) shows the essentials and the label row's "N more" toggle.
const accountCookie = "agora_account"

// settingsSidebar is the label row's toggle (0100): a plain GET link,
// /settings/sidebar?account=open|collapsed&next=<this page>, which sets the
// cookie and comes back. Per device, deliberately not a pref.
func (u *UI) settingsSidebar(w http.ResponseWriter, r *http.Request, v *viewer) {
	if val := r.URL.Query().Get("account"); val == "open" || val == "collapsed" {
		http.SetCookie(w, &http.Cookie{Name: accountCookie, Value: val, Path: "/",
			MaxAge: int((365 * 24 * time.Hour) / time.Second), SameSite: http.SameSiteLaxMode})
	}
	http.Redirect(w, r, localNext(r.URL.Query().Get("next"), "/"), http.StatusSeeOther)
}
