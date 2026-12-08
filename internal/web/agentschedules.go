package web

import (
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Schedules on an agent's page (0126): listed with their next run and last
// result, paused and resumed here; made and changed with kolo schedule.

type apiSchedule struct {
	ID      string   `json:"id"`
	Room    string   `json:"room"`
	Name    string   `json:"name"`
	Times   []string `json:"times"`
	Days    string   `json:"days"`
	TZ      string   `json:"tz"`
	Enabled bool     `json:"enabled"`
	// Restricted (0162): made after reading mail; its runs are limited.
	Restricted bool       `json:"restricted"`
	NextAt     *time.Time `json:"next_at"`
	LastFire   *struct {
		SlotAt time.Time `json:"slot_at"`
		Status string    `json:"status"`
		Error  string    `json:"error"`
		Runner string    `json:"runner"`
	} `json:"last_fire"`
}

type scheduleRow struct {
	ID, Name, Room, RoomURL, When, Next, Last, LastError, Action string
	Failed, Enabled, Restricted                                  bool
}

func scheduleRows(xs []apiSchedule, base string, loc *time.Location) []scheduleRow {
	var out []scheduleRow
	for _, x := range xs {
		row := scheduleRow{ID: x.ID, Name: x.Name, Room: x.Room, RoomURL: roomURL(x.Room), Enabled: x.Enabled, Restricted: x.Restricted,
			When:   strings.Join(x.Times, ", ") + " " + x.Days + " (" + x.TZ + ")",
			Action: base + "/schedules/" + url.PathEscape(x.ID) + "/toggle"}
		switch {
		case !x.Enabled:
			row.Next = "paused"
		case x.NextAt != nil:
			row.Next = x.NextAt.In(loc).Format("Mon 2 Jan 15:04")
		}
		if f := x.LastFire; f != nil {
			row.Last = f.SlotAt.In(loc).Format("Mon 2 Jan 15:04") + " · " + strings.ReplaceAll(f.Status, "_", " ")
			if f.Runner != "" {
				row.Last += " on " + f.Runner
			}
			row.LastError = f.Error
			row.Failed = f.Status == "failed" || f.Status == "error" || f.Status == "refused" || f.Status == "missed"
		}
		out = append(out, row)
	}
	return out
}

// agentScheduleToggle pauses or resumes a schedule, or lifts a restricted
// schedule's limits (0162).
func (u *UI) agentScheduleToggle(w http.ResponseWriter, r *http.Request, v *viewer) {
	ref, id := r.PathValue("agent"), r.PathValue("id")
	body := map[string]bool{"enabled": r.PostFormValue("enabled") == "true"}
	if r.PostFormValue("restricted") == "false" {
		body = map[string]bool{"restricted": false}
	}
	res := u.apiCall(r, "PATCH", "/api/v1/schedules/"+url.PathEscape(id), body)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(ref)+"#schedules", http.StatusSeeOther)
}
