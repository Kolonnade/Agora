package web

// The evening email's unsubscribe link (issue 0029). The link carries a
// signed token and no sign-in: it can only turn the evening email off.
//
//   - GET shows a page with one button. It never changes anything, because
//     mail scanners open links.
//   - POST turns the email off: the page's button, or a mail client's RFC
//     8058 one-click request (body "List-Unsubscribe=One-Click"), which
//     comes from the mail provider's servers, so there is no same-origin
//     check: the token is the authority.

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/Kolonnade/Agora/internal/digest"
	"github.com/Kolonnade/Agora/internal/store"
)

type unsubscribeData struct {
	Action   string
	Done     bool
	Settings string
}

func (u *UI) unsubscribeMember(w http.ResponseWriter, r *http.Request) (string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer") // the token is in the URL
	id, ok := digest.Verify(u.cfg.DigestKey, r.PathValue("token"))
	if !ok {
		u.renderError(w, r, http.StatusNotFound, errPage{Status: "[FAIL] link not valid", Title: "This unsubscribe link does not work.",
			Lede: "It may have been cut short when it was copied. Sign in and turn the evening email off under Settings, Notifications."})
		return "", false
	}
	return id, true
}

func (u *UI) unsubscribePage(w http.ResponseWriter, r *http.Request) {
	if _, ok := u.unsubscribeMember(w, r); !ok {
		return
	}
	u.render(w, r, http.StatusOK, "unsubscribe", &page{Title: "Turn off the evening email · Agora", Frame: "site", Narrow: true,
		Data: unsubscribeData{Action: "/unsubscribe/" + url.PathEscape(r.PathValue("token")), Settings: "/settings/profile#p-notify"}})
}

func (u *UI) unsubscribe(w http.ResponseWriter, r *http.Request) {
	id, ok := u.unsubscribeMember(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	_ = r.ParseForm()
	if err := u.st.SetEmailDigest(r.Context(), id, false); err != nil && !errors.Is(err, store.ErrNotFound) {
		u.serverError(w, r, err)
		return
	}
	// A member who no longer exists has no email to turn off: the answer is
	// the same, so the link reveals nothing.
	u.log.Info("evening email turned off by unsubscribe link", "member", id)
	if r.PostFormValue("List-Unsubscribe") == "One-Click" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("The evening email is off.\n"))
		return
	}
	u.render(w, r, http.StatusOK, "unsubscribe", &page{Title: "The evening email is off · Agora", Frame: "site", Narrow: true,
		Data: unsubscribeData{Done: true, Settings: "/settings/profile#p-notify"}})
}
