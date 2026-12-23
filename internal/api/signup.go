package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/keys"
	"github.com/Kolonnade/Agora/internal/store"
)

// InviteSettings bounds who may create sign-up invites (docs/invites.md).
type InviteSettings struct {
	// MembersCanInvite lets every member create invites; the admin always may.
	MembersCanInvite bool
	// PerMember is how many usable invites a member other than the admin may
	// hold at once.
	PerMember int
}

// SignupHash is the stored form of a sign-up invite code.
func SignupHash(code string) []byte { return keys.Hash("signup:" + code) }

// SetupHash is the stored form of a setup link's code.
func SetupHash(code string) []byte { return keys.Hash("setup:" + code) }

// SignupURL is where a sign-up invite code is opened.
func (a *API) SignupURL(code string) string {
	return strings.TrimSuffix(a.cfg.BaseURL, "/") + "/join/" + code
}

func (a *API) listSignupInvites(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	by := p.MemberID
	if r.URL.Query().Get("all") == "1" {
		if !p.IsAdmin {
			notFound(w)
			return
		}
		by = ""
	}
	list, err := a.st.ListSignupInvites(r.Context(), by)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if list == nil {
		list = []store.SignupInvite{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"invites": list})
}

func (a *API) createSignupInvite(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if p.IsAgent() { // no agent can hold the scope; this is the second lock
		writeErr(w, http.StatusForbidden, "people_only", "only people can invite people to this Agora")
		return
	}
	var in struct {
		Room    string `json:"room"`
		MaxUses int    `json:"max_uses"`
		Days    int    `json:"days"`
		Note    string `json:"note"`
	}
	if r.ContentLength != 0 && !decode(w, r, &in) {
		return
	}
	ctx := r.Context()
	if !p.IsAdmin {
		if !a.cfg.Invites.MembersCanInvite {
			writeErr(w, http.StatusForbidden, "invites_off", "only the admin can invite people to this Agora")
			return
		}
		n, err := a.st.LiveSignupInvites(ctx, p.MemberID)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		if n >= a.cfg.Invites.PerMember {
			writeErr(w, http.StatusConflict, "invite_limit", "you already have the most invites you can hold at once; revoke one or wait for one to be used or expire")
			return
		}
	}
	maxDays, maxUses := 30, 1
	if p.IsAdmin {
		maxDays, maxUses = 365, 1000
	}
	switch {
	case in.Days == 0:
		in.Days = 7
	case in.Days < 0 || in.Days > maxDays:
		bad(w, "days must be from 1 to "+strconv.Itoa(maxDays))
		return
	}
	switch {
	case in.MaxUses == 0:
		in.MaxUses = 1
	case in.MaxUses < 0 || in.MaxUses > maxUses:
		if p.IsAdmin {
			bad(w, "max_uses must be from 1 to 1000")
		} else {
			bad(w, "only the admin can create an invite for more than one person")
		}
		return
	}
	if in.Note = strings.TrimSpace(in.Note); len(in.Note) > 200 {
		bad(w, "note must be at most 200 characters")
		return
	}
	roomID := ""
	if in.Room != "" {
		rm, err := a.st.RoomFor(ctx, in.Room, p.MemberID)
		if err == nil && !p.AllowsRoom(rm.ID) {
			err = store.ErrNotFound
		}
		if err != nil {
			a.fail(w, r, err)
			return
		}
		if !ownerOnly(w, rm) {
			return
		}
		roomID = rm.ID
	}
	secret, _, _, err := keys.New()
	if err != nil {
		a.fail(w, r, err)
		return
	}
	code := strings.TrimPrefix(secret, keys.Prefix)
	inv, err := a.st.CreateSignupInvite(ctx, p.MemberID, roomID, SignupHash(code), in.Note, time.Duration(in.Days)*24*time.Hour, in.MaxUses)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "signup.invite", roomID, inv.ID)
	writeJSON(w, http.StatusCreated, map[string]any{"invite": inv, "url": a.SignupURL(code)})
}

func (a *API) revokeSignupInvite(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if p.IsAgent() { // no agent can hold the scope; this is the second lock
		writeErr(w, http.StatusForbidden, "people_only", "only people can invite people to this Agora")
		return
	}
	id := r.PathValue("id")
	if err := a.st.RevokeSignupInvite(r.Context(), id, p.MemberID, p.IsAdmin); err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "signup.invite.revoke", "", id)
	w.WriteHeader(http.StatusNoContent)
}
