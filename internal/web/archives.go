package web

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// Room zip archives (0033): the room's settings page lists its archives
// for the owner, with a Download archive button that asks for a new one,
// and the Retire form has a Prepare a zip archive checkbox (retire.go).

// archiveRow is one archive on the settings page.
type archiveRow struct {
	Status, StatusText string
	When, WhenISO      string
	By                 string
	Size               string
	Expires, ExpiresAt string
	URL                string
	Error              string
}

// archiveKeep is how long the server keeps an archive, as text.
func (u *UI) archiveKeep() string {
	d := u.cfg.ArchiveKeep
	if d <= 0 {
		d = 48 * time.Hour
	}
	if d%(24*time.Hour) == 0 && d > 48*time.Hour {
		return plural(int64(d/(24*time.Hour)), "day", "days")
	}
	return plural(int64(d/time.Hour), "hour", "hours")
}

// archiveRows lists a room's archives for its owner.
func (u *UI) archiveRows(ctx context.Context, v *viewer, roomID string) ([]archiveRow, error) {
	list, err := u.st.RoomArchives(ctx, roomID, "")
	if err != nil {
		return nil, err
	}
	var out []archiveRow
	for _, x := range list {
		row := archiveRow{Status: x.Status, When: x.CreatedAt.In(v.Loc).Format("Mon 2 Jan 2006, 15:04"), WhenISO: x.CreatedAt.UTC().Format(time.RFC3339),
			By: x.RequestedBy, Error: x.Error}
		switch x.Status {
		case "preparing":
			row.StatusText = "Preparing"
		case "ready":
			row.StatusText = "Ready"
			if x.ExpiresAt != nil && x.ExpiresAt.After(v.Now) {
				row.URL = x.Path
				row.Size = humanSize(x.Size)
				row.Expires = x.ExpiresAt.In(v.Loc).Format("Mon 2 Jan, 15:04")
				row.ExpiresAt = x.ExpiresAt.UTC().Format(time.RFC3339)
			} else {
				row.Status, row.StatusText = "expired", "Expired"
			}
		case "failed":
			row.StatusText = "Failed"
		default:
			row.StatusText = "Expired"
		}
		out = append(out, row)
	}
	return out, nil
}

// createArchive asks the API for a zip archive of the room (owner only).
func (u *UI) createArchive(w http.ResponseWriter, r *http.Request, v *viewer) {
	rm, err := u.st.RoomFor(r.Context(), r.PathValue("room"), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	res := u.apiCall(r, "POST", "/api/v1/rooms/"+url.PathEscape(rm.ID)+"/archives", nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/r/"+url.PathEscape(rm.Slug)+"/settings?done=archiving#s-archive", http.StatusSeeOther)
}

// archivingNotice is the flash after asking for an archive.
var archivingNotice = &notice{Kind: "success", Title: "Preparing a zip archive.",
	Text: "It is built in the background. You get an inbox item when it is ready, and it is listed under Archive in this room's settings."}
