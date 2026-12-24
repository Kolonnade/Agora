package web

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Portiko/rp/session"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
)

// approvalTTL is how long an address typed on an invite page may take to
// create its account.
const approvalTTL = 24 * time.Hour

// registerInvites mounts the sign-up invite pages (docs/invites.md).
func (u *UI) registerInvites(mux *http.ServeMux) {
	mux.Handle("GET /join/{code}", u.maybeSignedIn(u.joinSignedIn, u.joinPage))
	mux.Handle("POST /join/{code}", u.maybeSignedIn(u.sameOriginOnly(u.acceptJoin), u.joinApprove))
	mux.HandleFunc("GET /setup/{code}", u.setupPage)
	mux.HandleFunc("POST /setup/{code}", u.setupApprove)
	mux.Handle("GET /invite/{token}", u.maybeSignedIn(u.invitePage, u.roomInviteSignup))
	mux.HandleFunc("POST /invite/{token}/signup", u.roomInviteApprove)
	mux.Handle("GET /settings/invites", u.signedIn(u.invitesPage))
	mux.Handle("POST /settings/invites", u.signedIn(u.sameOriginOnly(u.createSignupInvite)))
	mux.Handle("POST /settings/invites/{id}/revoke", u.signedIn(u.sameOriginOnly(u.revokeSignupInvite)))
	mux.Handle("GET /admin/invites", u.signedIn(u.adminInvites))
}

// maybeSignedIn runs in for a browser with a session and out for one without.
func (u *UI) maybeSignedIn(in viewerHandler, out http.HandlerFunc) http.Handler {
	signed := u.signedIn(in)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		has := false
		if u.member != nil {
			_, has = u.member(r)
		} else if _, err := r.Cookie(session.CookieName); err == nil && u.cfg.RP != nil {
			has = true
		}
		if has {
			signed.ServeHTTP(w, r)
			return
		}
		out(w, r)
	})
}

// --- the page a new person opens ---

type joinData struct {
	Inviter, Room, Note string
	Action, SignIn      string
	Email, Error        string
	RoomOnly            bool // a room invite link rather than a sign-up invite
	NoMail              bool // no code is emailed
}

func (u *UI) invalidInvite(w http.ResponseWriter, r *http.Request) {
	u.renderError(w, r, http.StatusNotFound, errPage{Status: "[FAIL] invite not valid", Title: "This invite link does not work.",
		Lede: "It may have expired, been used up or been revoked. Ask whoever sent it for a new one."})
}

func (u *UI) liveSignupInvite(ctx context.Context, code string) (store.SignupInvite, bool) {
	inv, err := u.st.SignupInviteByHash(ctx, api.SignupHash(code))
	return inv, err == nil
}

func (u *UI) joinPage(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	inv, ok := u.liveSignupInvite(r.Context(), code)
	if !ok {
		u.invalidInvite(w, r)
		return
	}
	u.renderJoin(w, r, http.StatusOK, joinData{Inviter: displayName(inv.CreatorN, inv.Creator), Room: inv.RoomName, Note: inv.Note,
		Action: "/join/" + url.PathEscape(code), SignIn: "/auth/login?return_to=" + url.QueryEscape("/join/"+code)})
}

func (u *UI) renderJoin(w http.ResponseWriter, r *http.Request, status int, d joinData) {
	d.NoMail = u.cfg.SignUp != nil
	title := "Join Agora"
	if d.Room != "" {
		title = "Join " + d.Room + " · Agora"
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer") // the code is in the URL
	u.render(w, r, status, "join", &page{Title: title, Frame: "site", Narrow: true, Data: d})
}

func displayName(name, handle string) string {
	if name != "" {
		return name
	}
	return "@" + handle
}

const badEmail = "Enter an email address, like ada@example.com."

// formEmail reads and checks the address on an invite page.
func formEmail(r *http.Request) (string, string) {
	raw := strings.TrimSpace(r.PostFormValue("email"))
	a, err := mail.ParseAddress(raw)
	if raw == "" || err != nil || a.Address != raw || len(raw) > 254 {
		return raw, badEmail
	}
	return raw, ""
}

// signUp sends the browser to create its account, coming back to back.
func signUp(w http.ResponseWriter, r *http.Request, email, back string) {
	q := url.Values{"prompt": {"create"}, "login_hint": {email}, "return_to": {back}}
	http.Redirect(w, r, "/auth/login?"+q.Encode(), http.StatusSeeOther)
}

func (u *UI) joinApprove(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	if !u.sameOrigin(r) {
		http.Error(w, "cross-origin form post refused", http.StatusForbidden)
		return
	}
	inv, ok := u.liveSignupInvite(r.Context(), code)
	if !ok {
		u.invalidInvite(w, r)
		return
	}
	email, msg := formEmail(r)
	if msg == "" {
		if err := u.st.ApproveSignup(r.Context(), email, inv.ID, "", approvalTTL); err != nil {
			u.serverError(w, r, err)
			return
		}
		msg = u.createAccount(w, r, email)
	}
	if msg != "" {
		u.renderJoin(w, r, http.StatusBadRequest, joinData{Inviter: displayName(inv.CreatorN, inv.Creator), Room: inv.RoomName, Note: inv.Note,
			Action: "/join/" + url.PathEscape(code), SignIn: "/auth/login?return_to=" + url.QueryEscape("/join/"+code), Email: email, Error: msg})
	}
}

// joinSignedIn is an invite opened by someone who already has an account: it
// asks whether to join the invite's room, if it has one. Opening the link
// changes nothing, because a link can be opened by accident or by another
// site (0246).
func (u *UI) joinSignedIn(w http.ResponseWriter, r *http.Request, v *viewer) {
	code := r.PathValue("code")
	inv, ok := u.liveSignupInvite(r.Context(), code)
	if !ok {
		u.invalidInvite(w, r)
		return
	}
	if inv.RoomID == "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	u.renderInvite(w, r, v, "/join/"+url.PathEscape(code), inv.RoomID, inv.RoomName)
}

// acceptJoin adds someone who already has an account to the invite's room,
// without using the invite.
func (u *UI) acceptJoin(w http.ResponseWriter, r *http.Request, v *viewer) {
	inv, ok := u.liveSignupInvite(r.Context(), r.PathValue("code"))
	if !ok {
		u.invalidInvite(w, r)
		return
	}
	if inv.RoomID == "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	member, err := u.st.IsRoomMember(r.Context(), inv.RoomID, v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	if !member {
		switch err := u.st.AddRoomMember(r.Context(), inv.RoomID, v.M.ID); {
		case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrRetired):
			u.invalidInvite(w, r)
			return
		case err != nil:
			u.serverError(w, r, err)
			return
		}
		u.st.Audit(r.Context(), v.M.ID, "", "", "room.join", inv.RoomID, inv.Room)
	}
	http.Redirect(w, r, "/r/"+url.PathEscape(inv.Room), http.StatusSeeOther)
}

// roomInviteSignup is a room invite link opened without a session: the room
// invite works as a sign-up invite too.
func (u *UI) roomInviteSignup(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	_, name, err := u.st.InviteRoom(r.Context(), api.InviteHash(tok))
	if err != nil {
		u.invalidInvite(w, r)
		return
	}
	u.renderJoin(w, r, http.StatusOK, joinData{Room: name, RoomOnly: true,
		Action: "/invite/" + url.PathEscape(tok) + "/signup", SignIn: "/auth/login?return_to=" + url.QueryEscape("/invite/"+tok)})
}

func (u *UI) roomInviteApprove(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	if !u.sameOrigin(r) {
		http.Error(w, "cross-origin form post refused", http.StatusForbidden)
		return
	}
	ctx := r.Context()
	id, err := u.st.RoomInviteID(ctx, api.InviteHash(tok))
	if err != nil {
		u.invalidInvite(w, r)
		return
	}
	email, msg := formEmail(r)
	if msg == "" {
		if err := u.st.ApproveSignup(ctx, email, "", id, approvalTTL); err != nil {
			u.serverError(w, r, err)
			return
		}
		msg = u.createAccount(w, r, email)
	}
	if msg != "" {
		_, name, _ := u.st.InviteRoom(ctx, api.InviteHash(tok))
		u.renderJoin(w, r, http.StatusBadRequest, joinData{Room: name, RoomOnly: true, Email: email, Error: msg,
			Action: "/invite/" + url.PathEscape(tok) + "/signup", SignIn: "/auth/login?return_to=" + url.QueryEscape("/invite/"+tok)})
	}
}

// --- the invites a member made ---

type invitesData struct {
	All        bool // the admin's list of everyone's invites
	Rows       []inviteRow
	Live       int
	Limit      int // live invites this member may hold; 0 with Unlimited
	Unlimited  bool
	CanInvite  bool
	InviteOnly bool
	Rooms      []store.Room // rooms the member owns, to attach
	Created    string       // the new invite's URL, shown once
	Error      string
	Admin      bool
}

type inviteRow struct {
	ID, Creator, Room, Note, Uses, Expires, State, Action string
	Live                                                  bool
}

func (u *UI) invitesPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.renderInvites(w, r, v, false, "", "")
}

func (u *UI) adminInvites(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.M.IsAdmin {
		u.notFound(w, r)
		return
	}
	u.renderInvites(w, r, v, true, "", "")
}

func (u *UI) renderInvites(w http.ResponseWriter, r *http.Request, v *viewer, all bool, created, errMsg string) {
	ctx := r.Context()
	section := "invites"
	if all {
		section = "admin-invites"
	}
	side, rooms, err := u.sidebar(ctx, v, "", section)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	by := v.M.ID
	if all {
		by = ""
	}
	list, err := u.st.ListSignupInvites(ctx, by)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	now := v.Now.In(v.Loc)
	d := &invitesData{All: all, Created: created, Error: errMsg, Admin: v.M.IsAdmin, InviteOnly: u.cfg.InviteOnly,
		CanInvite: v.M.IsAdmin || u.cfg.Invites.MembersCanInvite, Unlimited: v.M.IsAdmin, Limit: u.cfg.Invites.PerMember}
	for _, rm := range rooms {
		if rm.Role == "owner" {
			d.Rooms = append(d.Rooms, rm)
		}
	}
	for _, inv := range list {
		row := inviteRow{ID: inv.ID, Creator: "@" + inv.Creator, Room: inv.Room, Note: inv.Note,
			Uses: strconv.Itoa(inv.Uses) + " of " + strconv.Itoa(inv.MaxUses), Live: inv.Live(time.Now()),
			Action: "/settings/invites/" + url.PathEscape(inv.ID) + "/revoke"}
		switch {
		case inv.RevokedAt != nil:
			row.State = "Revoked " + shortDate(inv.RevokedAt.In(v.Loc), now)
		case inv.Uses >= inv.MaxUses:
			row.State = "Used"
		case !inv.ExpiresAt.After(time.Now()):
			row.State = "Expired " + shortDate(inv.ExpiresAt.In(v.Loc), now)
		}
		row.Expires = shortDate(inv.ExpiresAt.In(v.Loc), now)
		if row.Live && inv.CreatedBy == v.M.ID {
			d.Live++
		}
		d.Rows = append(d.Rows, row)
	}
	title, heading := "Invites · Agora", "Settings"
	if all {
		title, heading = "All invites · Agora", "Admin"
	}
	u.render(w, r, http.StatusOK, "invites", &page{Title: title, Me: &v.M, Side: side, Heading: heading, Data: d})
}

func (u *UI) createSignupInvite(w http.ResponseWriter, r *http.Request, v *viewer) {
	if err := r.ParseForm(); err != nil {
		u.invitesPage(w, r, v)
		return
	}
	in := map[string]any{"note": r.PostFormValue("note"), "room": r.PostFormValue("room")}
	for _, f := range []string{"max_uses", "days"} {
		if s := strings.TrimSpace(r.PostFormValue(f)); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil {
				u.renderInvites(w, r, v, false, "", "Uses and days must be whole numbers.")
				return
			}
			in[f] = n
		}
	}
	res := u.apiCall(r, "POST", "/api/v1/signup-invites", in)
	if !res.OK() {
		u.renderInvites(w, r, v, false, "", res.Message())
		return
	}
	var out struct {
		URL string `json:"url"`
	}
	_ = res.Decode(&out)
	u.renderInvites(w, r, v, false, out.URL, "")
}

func (u *UI) revokeSignupInvite(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "DELETE", "/api/v1/signup-invites/"+url.PathEscape(r.PathValue("id")), nil)
	if !res.OK() {
		u.renderInvites(w, r, v, false, "", res.Message())
		return
	}
	back := "/settings/invites"
	if v.M.IsAdmin && strings.HasPrefix(r.Referer(), u.cfg.BaseURL+"/admin/invites") {
		back = "/admin/invites"
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}
