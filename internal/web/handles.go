package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/Kolonnade/Agora/internal/store"
)

// A person's name and handle (issue 0046): the Welcome step the first time
// someone signs in, the live handle check, the profile's Name and handle
// form, and the admin's rename.

// onboardingPaths are the pages a person who has not finished Welcome may
// reach; every other signed-in page sends them to Welcome first.
var onboardingPaths = map[string]bool{"/welcome": true, "/settings/profile/handle-check": true}

// needsWelcome reports whether m must finish Welcome before r's page.
func needsWelcome(m store.Member, r *http.Request) bool {
	return !m.Onboarded && m.Kind == "person" && !onboardingPaths[r.URL.Path]
}

// welcomeURL is Welcome, coming back to r's page afterwards (a GET's own
// address; after a form post, the home page).
func welcomeURL(r *http.Request) string {
	if r.Method != http.MethodGet || r.URL.Path == "/" {
		return "/welcome"
	}
	return "/welcome?return_to=" + url.QueryEscape(r.URL.RequestURI())
}

type welcomeData struct {
	Name, Handle, Current, Email string
	ReturnTo                     string
	Rules                        string
	NameError, HandleError       string
}

func (u *UI) welcomePage(w http.ResponseWriter, r *http.Request, v *viewer) {
	next := localNext(r.URL.Query().Get("return_to"), "/")
	if v.M.Onboarded {
		http.Redirect(w, r, next, http.StatusFound)
		return
	}
	u.renderWelcome(w, r, v, http.StatusOK, welcomeData{Name: v.M.Name, Handle: v.M.Handle, ReturnTo: next})
}

func (u *UI) renderWelcome(w http.ResponseWriter, r *http.Request, v *viewer, status int, d welcomeData) {
	d.Current, d.Email, d.Rules = v.M.Handle, v.M.Email, upperFirst(store.HandleRules)
	if d.ReturnTo == "/" {
		d.ReturnTo = ""
	}
	u.render(w, r, status, "welcome", &page{Title: "Welcome · Agora", Frame: "site", Narrow: true, Me: &v.M, Data: d})
}

// welcomeSubmit saves the chosen name and handle and goes on to where the
// person was heading: the page they asked for, or an invite.
func (u *UI) welcomeSubmit(w http.ResponseWriter, r *http.Request, v *viewer) {
	next := localNext(r.PostFormValue("return_to"), "/")
	if v.M.Onboarded {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	d := welcomeData{Name: r.PostFormValue("name"), Handle: r.PostFormValue("handle"), ReturnTo: next}
	_, err := u.st.CompleteOnboarding(r.Context(), v.M.ID, d.Name, d.Handle)
	var pe *store.ProfileError
	switch {
	case err == nil:
		// A new person gets a starter room with the first steps (0106).
		u.makeStarterRoom(r, v)
		http.Redirect(w, r, next, http.StatusSeeOther)
	case errors.Is(err, store.ErrConflict):
		http.Redirect(w, r, next, http.StatusSeeOther)
	case errors.As(err, &pe):
		if pe.Code == "invalid_name" {
			d.NameError = upperFirst(pe.Message) + "."
		} else {
			d.HandleError = upperFirst(pe.Message) + "."
		}
		u.renderWelcome(w, r, v, http.StatusUnprocessableEntity, d)
	default:
		u.serverError(w, r, err)
	}
}

// handleCheck answers the live availability check on the Welcome and
// profile forms: ?handle= → {handle, available, code, message}.
func (u *UI) handleCheck(w http.ResponseWriter, r *http.Request, v *viewer) {
	c, err := u.st.CheckHandleFor(r.Context(), v.M.ID, r.URL.Query().Get("handle"))
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(c)
}

// profileDetails saves the profile's Name and handle form, through the API
// (PATCH /api/v1/me) like every other change. A refusal is shown on the
// form, with what the person typed.
func (u *UI) profileDetails(w http.ResponseWriter, r *http.Request, v *viewer) {
	name, handle, desc := r.PostFormValue("name"), r.PostFormValue("handle"), r.PostFormValue("description")
	res := u.apiCall(r, "PATCH", "/api/v1/me", map[string]string{"name": name, "handle": handle, "description": desc})
	if res.OK() {
		http.Redirect(w, r, "/settings/profile?done=details#p-details", http.StatusSeeOther)
		return
	}
	if res.Status >= 500 {
		u.apiFailure(w, r, res)
		return
	}
	u.renderProfileWith(w, r, v, http.StatusUnprocessableEntity, "", &detailsForm{Name: name, Handle: handle, Description: desc, Error: res.Message() + "."})
}

// adminRename changes a person's handle from the admin's Members page.
func (u *UI) adminRename(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.M.IsAdmin {
		u.notFound(w, r)
		return
	}
	res := u.apiCall(r, "POST", "/api/v1/admin/members/"+url.PathEscape(r.PathValue("id"))+"/handle", map[string]string{"handle": r.PostFormValue("handle")})
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/admin/members?done=renamed", http.StatusSeeOther)
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
