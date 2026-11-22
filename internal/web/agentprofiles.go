package web

import (
	"net/http"
	"net/url"
	"strings"
)

// Agent profiles (0037): named sets of runtime, model and effort. The agent
// page lists them with a radio button for the active one, a form to edit
// each, and one to add another. Every change goes through the API.

// apiProfile is one of an agent's profiles in the API's agent JSON.
type apiProfile struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Runtime   string `json:"runtime"`
	Model     string `json:"model"`
	Effort    string `json:"effort"`
	Active    bool   `json:"active"`
	Available bool   `json:"available"`
}

// profilesCard is the agent page's Profiles card.
type profilesCard struct {
	Rows []profileRow
	// SwitchAction takes the chosen profile; Error says why switching failed.
	SwitchAction string
	Error        string
	New          profileForm
	Full         bool // the agent has the most profiles it may have
}

type profileRow struct {
	apiProfile
	ModelLabel, EffortLabel string
	Form                    profileForm
	DeleteAction            string
}

// profileForm adds or edits a profile. F holds its runtime, model and effort
// and the runtime choices, as the agent form does.
type profileForm struct {
	Prefix string // for element ids
	Action string
	Name   string
	New    bool
	Open   bool // re-shown with an error
	Error  string
	Field  string
	F      agentForm
}

// maxProfiles mirrors store.MaxProfiles, to stop offering the add form.
const maxProfiles = 8

func profilesOf(a apiAgent, rs []runtimeInfo, failed *profileForm, switchErr string) *profilesCard {
	base := "/agents/" + url.PathEscape(a.Handle) + "/profiles"
	c := &profilesCard{SwitchAction: "/agents/" + url.PathEscape(a.Handle) + "/profile", Error: switchErr, Full: len(a.Profiles) >= maxProfiles}
	for _, p := range a.Profiles {
		row := profileRow{apiProfile: p, ModelLabel: orDefault(p.Model), EffortLabel: orDefault(p.Effort)}
		if failed != nil && failed.Prefix == profilePrefix(p.ID) {
			row.Form = *failed
		} else {
			row.Form = profileForm{Prefix: profilePrefix(p.ID), Name: p.Name, F: agentForm{Runtime: p.Runtime, Model: p.Model, Effort: p.Effort}}
		}
		row.Form.Action = base + "/" + url.PathEscape(p.ID) + "/edit"
		row.Form.F.fill(rs)
		if !p.Active {
			row.DeleteAction = base + "/" + url.PathEscape(p.ID) + "/delete"
		}
		c.Rows = append(c.Rows, row)
	}
	if failed != nil && failed.New {
		c.New = *failed
	} else {
		c.New = profileForm{Prefix: "profile-new", New: true, Name: nextProfileName(a.Profiles), F: agentForm{Runtime: a.Runtime}}
	}
	c.New.Action = base
	c.New.F.fill(rs)
	return c
}

func profilePrefix(id string) string {
	if len(id) > 8 {
		id = id[:8]
	}
	return "profile-" + id
}

// nextProfileName suggests B after A, and so on.
func nextProfileName(ps []apiProfile) string {
	taken := map[string]bool{}
	for _, p := range ps {
		taken[strings.ToUpper(p.Name)] = true
	}
	for c := 'A'; c <= 'Z'; c++ {
		if !taken[string(c)] {
			return string(c)
		}
	}
	return ""
}

func readProfileForm(r *http.Request) profileForm {
	_ = r.ParseForm()
	return profileForm{
		Name: strings.TrimSpace(r.PostFormValue("name")),
		F: agentForm{Runtime: r.PostFormValue("runtime"), Model: strings.TrimSpace(r.PostFormValue("model")),
			Effort: r.PostFormValue("effort")},
	}
}

func (f profileForm) body() map[string]any {
	return map[string]any{"name": f.Name, "runtime": f.F.Runtime, "model": f.F.Model, "effort": f.F.Effort}
}

// profileFieldOf guesses which field an API error is about.
func profileFieldOf(msg string) string {
	m := strings.ToLower(msg)
	for _, f := range []string{"runtime", "model", "effort"} {
		if strings.Contains(m, f) {
			return f
		}
	}
	return "name"
}

// agentUseProfile switches the agent's active profile.
func (u *UI) agentUseProfile(w http.ResponseWriter, r *http.Request, v *viewer) {
	ref := r.PathValue("agent")
	p := r.PostFormValue("profile")
	if p == "" {
		u.renderAgentWith(w, r, v, http.StatusUnprocessableEntity, agentRender{ProfileErr: "Choose a profile."})
		return
	}
	res := u.apiCall(r, "PATCH", "/api/v1/agents/"+url.PathEscape(ref), map[string]string{"active_profile": p})
	if !res.OK() {
		if res.Status == http.StatusForbidden {
			u.apiFailure(w, r, res)
			return
		}
		u.renderAgentWith(w, r, v, http.StatusUnprocessableEntity, agentRender{ProfileErr: res.Message()})
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(ref)+"?done=profile#profiles", http.StatusSeeOther)
}

// agentAddProfile adds a profile.
func (u *UI) agentAddProfile(w http.ResponseWriter, r *http.Request, v *viewer) {
	ref := r.PathValue("agent")
	f := readProfileForm(r)
	f.Prefix, f.New = "profile-new", true
	u.saveProfile(w, r, v, f, "POST", "/api/v1/agents/"+url.PathEscape(ref)+"/profiles", "profile-added")
}

// agentEditProfile changes a profile.
func (u *UI) agentEditProfile(w http.ResponseWriter, r *http.Request, v *viewer) {
	ref, id := r.PathValue("agent"), r.PathValue("profile")
	f := readProfileForm(r)
	f.Prefix = profilePrefix(id)
	u.saveProfile(w, r, v, f, "PATCH", "/api/v1/agents/"+url.PathEscape(ref)+"/profiles/"+url.PathEscape(id), "profile-saved")
}

func (u *UI) saveProfile(w http.ResponseWriter, r *http.Request, v *viewer, f profileForm, method, path, done string) {
	ref := r.PathValue("agent")
	if f.Name == "" {
		f.Error, f.Field, f.Open = "Enter a name for the profile.", "name", true
		u.renderAgentWith(w, r, v, http.StatusUnprocessableEntity, agentRender{Profile: &f})
		return
	}
	res := u.apiCall(r, method, path, f.body())
	if !res.OK() {
		if res.Status == http.StatusForbidden {
			u.apiFailure(w, r, res)
			return
		}
		f.Error, f.Open = res.Message(), true
		f.Field = profileFieldOf(f.Error)
		u.renderAgentWith(w, r, v, http.StatusUnprocessableEntity, agentRender{Profile: &f})
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(ref)+"?done="+done+"#profiles", http.StatusSeeOther)
}

// agentDeleteProfile removes a profile that is not the active one.
func (u *UI) agentDeleteProfile(w http.ResponseWriter, r *http.Request, v *viewer) {
	ref, id := r.PathValue("agent"), r.PathValue("profile")
	res := u.apiCall(r, "DELETE", "/api/v1/agents/"+url.PathEscape(ref)+"/profiles/"+url.PathEscape(id), nil)
	if !res.OK() {
		if res.Status == http.StatusForbidden {
			u.apiFailure(w, r, res)
			return
		}
		u.renderAgentWith(w, r, v, http.StatusUnprocessableEntity, agentRender{ProfileErr: res.Message()})
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(ref)+"?done=profile-removed#profiles", http.StatusSeeOther)
}
