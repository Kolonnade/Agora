package web

import (
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Warm terminals on an agent's page (0180): where the agent has a live
// runtime process kept warm by one of its owner's runners, and a Stop
// for each (the runner stops it at the turn's end, with the session
// saved).

type apiWarm struct {
	RoomID   string    `json:"room_id"`
	Scope    string    `json:"scope"`
	Runtime  string    `json:"runtime"`
	Since    time.Time `json:"since"`
	LastUsed time.Time `json:"last_used"`
	Busy     bool      `json:"busy"`
	Terminal string    `json:"terminal"`
	WatchURL string    `json:"watch_url"`
	Runner   string    `json:"runner"`
	Room     apiRef    `json:"room"`
}

type warmRow struct {
	Room, RoomURL, RoomID, What, Runner, Watch, Action string
	Busy                                               bool
}

func warmRows(xs []apiWarm, base string, now time.Time) []warmRow {
	var out []warmRow
	for _, x := range xs {
		role := map[string]string{"queue": "coder", "review": "reviewer"}[x.Scope]
		if role == "" {
			role = x.Scope
		}
		what := x.Runtime + " · " + role
		if x.Busy {
			what += " · working"
		} else {
			what += " · last turn " + strings.ToLower(ago(x.LastUsed, now))
		}
		out = append(out, warmRow{Room: x.Room.Slug, RoomURL: roomURL(x.Room.Slug), RoomID: x.RoomID, What: what, Runner: x.Runner,
			Watch: x.WatchURL, Busy: x.Busy, Action: base + "/warm/stop"})
	}
	return out
}

// agentWarmStop stops the agent's warm process in a room.
func (u *UI) agentWarmStop(w http.ResponseWriter, r *http.Request, v *viewer) {
	ref := r.PathValue("agent")
	res := u.apiCall(r, "POST", "/api/v1/agents/"+url.PathEscape(ref)+"/warm/stop", map[string]string{"room_id": r.PostFormValue("room")})
	if !res.OK() && res.Status != http.StatusNotFound {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(ref)+"#warm", http.StatusSeeOther)
}
