package web

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// Deleting rooms (0032). Deleting a room from its settings schedules the
// deletion; the profile page lists the viewer's rooms pending deletion,
// with the date each will be deleted and a Cancel deletion button.

// pendingRow is one room pending deletion on the profile page.
type pendingRow struct {
	Slug, Name, DeleteOn, DeleteISO, Left string
	Retired                               bool
}

func (u *UI) pendingRows(ctx context.Context, v *viewer) ([]pendingRow, error) {
	list, err := u.st.PendingDeletions(ctx, v.M.ID)
	if err != nil {
		return nil, err
	}
	out := make([]pendingRow, 0, len(list))
	for _, p := range list {
		out = append(out, pendingRow{Slug: p.Slug, Name: p.Name, Retired: p.Retired,
			DeleteOn:  p.DeleteAt.In(v.Loc).Format("Mon 2 Jan 2006, 15:04"),
			DeleteISO: p.DeleteAt.UTC().Format(time.RFC3339),
			Left:      timeLeft(p.DeleteAt.Sub(v.Now))})
	}
	return out, nil
}

// timeLeft is how long until a pending room is deleted, roughly.
func timeLeft(d time.Duration) string {
	switch {
	case d <= time.Hour:
		return "within the hour"
	case d < 48*time.Hour:
		return "in " + plural(int64(d/time.Hour), "hour", "hours")
	default:
		return "in " + plural(int64(d/(24*time.Hour)), "day", "days")
	}
}

// deleteAfter says, on the room settings page, when a room deleted now
// would be removed.
func (u *UI) deleteAfter(v *viewer) string {
	d := u.cfg.API.Config().RoomDeleteAfter
	days := int64(d / (24 * time.Hour))
	return plural(days, "day", "days") + ", on " + v.Now.Add(d).In(v.Loc).Format("Mon 2 Jan 2006")
}

// restoreRoom cancels a pending deletion through the API.
func (u *UI) restoreRoom(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "POST", "/api/v1/rooms/"+url.PathEscape(r.PathValue("room"))+"/restore", nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/r/"+url.PathEscape(r.PathValue("room")), http.StatusSeeOther)
}

func deletionNotice(r *http.Request) *notice {
	if r.URL.Query().Get("done") == "room-deleting" {
		return &notice{Kind: "success", Title: "Room scheduled for deletion.",
			Text: "It is hidden from every member now. Until the date below you can cancel the deletion, and it comes back exactly as it was."}
	}
	return nil
}
