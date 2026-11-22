package web

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// Team instructions (0048): the banner at the top of the team page and of
// each linked room's pages (chat, Tasks), and the team page's card to set,
// edit and clear it.

// instructionView is a team instruction as the banner and history show it.
type instructionView struct {
	TeamURL, Team string
	Text          string
	By, ByName    string
	SetAt, SetISO string
	Expires       string
	ExpiresISO    string
	Pause         string
	PauseISO      string
	Paused        bool
	// CanEdit: the viewer may edit and clear it (the team's owner, or a
	// person they allowed). Back is where Clear returns to.
	CanEdit bool
	Back    string
	// For history: how it ended.
	Ended, EndedBy, EndedAt string
}

// instructionTime is how the banner writes a time.
func instructionTime(t time.Time, v *viewer) string {
	t = t.In(v.Loc)
	if y, m, d := t.Date(); y == v.Now.In(v.Loc).Year() && m == v.Now.In(v.Loc).Month() && d == v.Now.In(v.Loc).Day() {
		return "today " + t.Format("15:04 MST")
	}
	return t.Format("Mon 2 Jan 15:04 MST")
}

func newInstructionView(i *store.TeamInstruction, v *viewer, can bool, back string) *instructionView {
	if i == nil {
		return nil
	}
	iv := &instructionView{TeamURL: teamURL(i.Team), Team: i.Team, Text: i.Text, ByName: i.SetByName, SetAt: instructionTime(i.SetAt, v),
		SetISO: i.SetAt.UTC().Format(time.RFC3339), Paused: i.PausedAt(v.Now), CanEdit: can, Back: back}
	if i.SetBy != nil {
		iv.By = *i.SetBy
	}
	if i.ExpiresAt != nil {
		iv.Expires, iv.ExpiresISO = instructionTime(*i.ExpiresAt, v), i.ExpiresAt.UTC().Format(time.RFC3339)
	}
	if i.PauseNewWorkAt != nil {
		iv.Pause, iv.PauseISO = instructionTime(*i.PauseNewWorkAt, v), i.PauseNewWorkAt.UTC().Format(time.RFC3339)
	}
	if i.ClearedAt != nil {
		iv.Paused = false
		iv.Ended, iv.EndedAt = i.ClearedWhy, instructionTime(*i.ClearedAt, v)
		if i.ClearedBy != nil {
			iv.EndedBy = *i.ClearedBy
		}
	}
	return iv
}

// instructorRow is a person on the team the owner may allow to set the
// instruction.
type instructorRow struct {
	Handle, Name string
	Checked      bool
}

// localInput is a time as a datetime-local input's value.
func localInput(t *time.Time, v *viewer) string {
	if t == nil {
		return ""
	}
	return t.In(v.Loc).Format("2006-01-02T15:04")
}

// parseLocal reads a datetime-local input in the viewer's time zone.
func parseLocal(s string, v *viewer) (*time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, true
	}
	for _, f := range []string{"2006-01-02T15:04", "2006-01-02T15:04:05", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(f, s, v.Loc); err == nil {
			return &t, true
		}
	}
	return nil, false
}

// setInstruction saves the team page's instruction form.
func (u *UI) setInstruction(w http.ResponseWriter, r *http.Request, v *viewer) {
	text := r.PostFormValue("text")
	d := &teamData{InstructionText: text, InstructionExpires: r.PostFormValue("expires_at"), InstructionPause: r.PostFormValue("pause_new_work_at")}
	exp, ok1 := parseLocal(d.InstructionExpires, v)
	pause, ok2 := parseLocal(d.InstructionPause, v)
	if !ok1 || !ok2 {
		d.InstructionError = "Enter times as a date and a time."
		u.renderTeam(w, r, v, http.StatusUnprocessableEntity, d, taskForm{})
		return
	}
	body := map[string]any{"text": text}
	if exp != nil {
		body["expires_at"] = exp.UTC().Format(time.RFC3339)
	}
	if pause != nil {
		body["pause_new_work_at"] = pause.UTC().Format(time.RFC3339)
	}
	res := u.apiCall(r, "PUT", u.teamPath(r)+"/instruction", body)
	if !res.OK() {
		if res.Status == http.StatusNotFound {
			u.apiFailure(w, r, res)
			return
		}
		d.InstructionError = res.Message()
		u.renderTeam(w, r, v, http.StatusUnprocessableEntity, d, taskForm{})
		return
	}
	http.Redirect(w, r, teamURL(r.PathValue("team"))+"?done=instruction-set#s-team-instruction", http.StatusSeeOther)
}

// clearInstruction clears the team's instruction, from the team page or
// a room's banner, and goes back there.
func (u *UI) clearInstruction(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "DELETE", u.teamPath(r)+"/instruction", nil)
	if !res.OK() && res.Status != http.StatusNotFound {
		u.apiFailure(w, r, res)
		return
	}
	back := r.PostFormValue("back")
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") || strings.ContainsAny(back, "\\\r\n") {
		back = teamURL(r.PathValue("team"))
	}
	if pu, err := url.Parse(back); err != nil || pu.Host != "" || pu.Scheme != "" {
		back = teamURL(r.PathValue("team"))
	}
	sep := "?"
	if strings.Contains(back, "?") {
		sep = "&"
	}
	http.Redirect(w, r, back+sep+"done=instruction-cleared", http.StatusSeeOther)
}

// setInstructors saves which people may set the team's instruction.
func (u *UI) setInstructors(w http.ResponseWriter, r *http.Request, v *viewer) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	allow := map[string]bool{}
	for _, h := range r.PostForm["member"] {
		allow[h] = false
	}
	for _, h := range r.PostForm["allow"] {
		allow[h] = true
	}
	if len(allow) > 0 {
		res := u.apiCall(r, "PATCH", u.teamPath(r), map[string]any{"instructors": allow})
		if !res.OK() {
			u.apiFailure(w, r, res)
			return
		}
	}
	http.Redirect(w, r, teamURL(r.PathValue("team"))+"?done=saved#s-team-instruction", http.StatusSeeOther)
}

func nameOr(name, handle string) string {
	if name != "" {
		return name
	}
	return "@" + handle
}
