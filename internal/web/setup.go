package web

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/Kolonnade/Portiko/provider"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
)

// setupApprovalTTL is how long the first account may take to finish once its
// address is entered on a setup link.
const setupApprovalTTL = time.Hour

// SignUp is how an Agora that sends no email (docs/invites.md) lets the
// browser holding a link create or recover an account. Nil when the provider
// emails codes.
type SignUp interface {
	ApproveRegistration(w http.ResponseWriter, r *http.Request, email string) error
	ApproveRecovery(w http.ResponseWriter, r *http.Request, subject string) error
}

type setupData struct {
	Recover      bool
	Name, Handle string // the member a recovery is for
	Action       string
	Email, Error string
}

func (u *UI) invalidSetup(w http.ResponseWriter, r *http.Request) {
	u.renderError(w, r, http.StatusNotFound, errPage{Status: "[FAIL] link not valid", Title: "This link does not work.",
		Lede: "It may have expired, been used, or been replaced by a newer one. Whoever runs this Agora can make another with agora setup-link."})
}

func (u *UI) liveSetup(w http.ResponseWriter, r *http.Request) (store.SetupLink, bool) {
	if u.cfg.SignUp != nil {
		l, err := u.st.SetupLinkByHash(r.Context(), api.SetupHash(r.PathValue("code")))
		if err == nil {
			return l, true
		}
		if !errors.Is(err, store.ErrNotFound) {
			u.serverError(w, r, err)
			return l, false
		}
	}
	u.invalidSetup(w, r)
	return store.SetupLink{}, false
}

// setupPage only shows the link's form: messengers and mail scanners open
// links by themselves, so a GET never uses one up.
func (u *UI) setupPage(w http.ResponseWriter, r *http.Request) {
	if l, ok := u.liveSetup(w, r); ok {
		u.renderSetup(w, r, http.StatusOK, l, "", "")
	}
}

func (u *UI) renderSetup(w http.ResponseWriter, r *http.Request, status int, l store.SetupLink, email, msg string) {
	d := setupData{Recover: l.Kind == store.SetupRecover, Action: "/setup/" + url.PathEscape(r.PathValue("code")), Email: email, Error: msg}
	title := "Set up Agora"
	if d.Recover {
		title, d.Handle, d.Name = "Get back into Agora", l.Member.Handle, displayName(l.Member.Name, l.Member.Handle)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer") // the code is in the URL
	u.render(w, r, status, "setup", &page{Title: title, Frame: "site", Narrow: true, Data: d})
}

func (u *UI) setupApprove(w http.ResponseWriter, r *http.Request) {
	if !u.sameOrigin(r) {
		http.Error(w, "cross-origin form post refused", http.StatusForbidden)
		return
	}
	l, ok := u.liveSetup(w, r)
	if !ok {
		return
	}
	if l.Kind == store.SetupRecover {
		if err := u.cfg.SignUp.ApproveRecovery(w, r, l.Member.Subject); err != nil {
			u.serverError(w, r, err)
			return
		}
		signIn(w, r, l.Member.Email, "/")
		return
	}
	email, msg := formEmail(r)
	if msg == "" {
		if err := u.st.ApproveSetup(r.Context(), email, l.ID, setupApprovalTTL); err != nil {
			u.serverError(w, r, err)
			return
		}
		msg = u.createAccount(w, r, email)
	}
	if msg != "" {
		u.renderSetup(w, r, http.StatusBadRequest, l, email, msg)
	}
}

// createAccount sends an approved address to create its account. It returns a
// message for the form when the provider can't use the address, and otherwise
// has answered.
func (u *UI) createAccount(w http.ResponseWriter, r *http.Request, email string) string {
	if u.cfg.SignUp != nil {
		switch err := u.cfg.SignUp.ApproveRegistration(w, r, email); {
		case errors.Is(err, provider.ErrAddressInUse):
			// Someone who made their account and never came back, or a
			// member. Signing in uses the approval if they are new here.
			signIn(w, r, email, "/")
			return ""
		case errors.Is(err, provider.ErrInvalidEmail):
			return badEmail
		case err != nil:
			u.serverError(w, r, err)
			return ""
		}
	}
	signUp(w, r, email, "/")
	return ""
}

// signIn sends the browser to sign in afresh, even if it has a session.
func signIn(w http.ResponseWriter, r *http.Request, email, back string) {
	q := url.Values{"prompt": {"login"}, "login_hint": {email}, "return_to": {back}}
	http.Redirect(w, r, "/auth/login?"+q.Encode(), http.StatusSeeOther)
}
