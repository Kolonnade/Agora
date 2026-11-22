package api

import (
	"errors"
	"net/http"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// --- retiring rooms (0024) ---
//
// Retiring archives a room: it is read-only and kept for good, still
// readable, searchable and downloadable. Nothing is deleted (deleting a
// room is DELETE /api/v1/rooms/{room}). The room's owner may retire it,
// and so may the team's lead for a work room it opened (0023; with
// rooms:create, which it opened it with). Only the owner may un-retire it.

// mayRetire reports whether the caller may retire rm: its owner, or the
// Lead of its team that opened it as a work room.
func (a *API) mayRetire(w http.ResponseWriter, r *http.Request, rm store.Room) bool {
	p := principal(r)
	if rm.Role == "owner" {
		if !p.Has(authz.RoomsManage) {
			missingScope(w, authz.RoomsManage)
			return false
		}
		return true
	}
	opener := rm.OpenedBy != nil && *rm.OpenedBy == p.Handle && rm.TeamID != nil
	if opener {
		t, err := a.st.TeamFor(r.Context(), *rm.TeamID, p.MemberID)
		opener = err == nil && t.LeadID != nil && *t.LeadID == p.MemberID
	}
	if opener {
		if !p.Has(authz.RoomsCreate) {
			missingScope(w, authz.RoomsCreate)
			return false
		}
		return true
	}
	if p.IsAgent() {
		return a.refuseAgent(w, r, p.Handle, "retire #"+rm.Slug, "an agent can retire only a work room it opened as its team's lead")
	}
	writeErr(w, http.StatusForbidden, "owner_only", "only the room's owner (or the team's lead, for a work room it opened) can retire it")
	return false
}

// retireRoom: POST /api/v1/rooms/{room}/retire.
func (a *API) retireRoom(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	if rm.Retired() {
		writeErr(w, http.StatusConflict, "already_retired", retiredMessage(rm))
		return
	}
	// {"archive": true} also asks for a zip archive of the room (0033).
	var in struct {
		Archive bool `json:"archive"`
	}
	if !decodeOptional(w, r, &in) {
		return
	}
	if !a.mayRetire(w, r, rm) {
		return
	}
	p := principal(r)
	notice := store.Post{AuthorID: p.MemberID, KeyID: p.KeyID, KeyLabel: p.KeyLabel, Body: store.RetireNotice(p.Handle)}
	out, err := a.st.RetireRoom(r.Context(), rm.ID, p.MemberID, notice)
	if err != nil {
		if errors.Is(err, store.ErrRetired) {
			writeErr(w, http.StatusConflict, "already_retired", "room #"+rm.Slug+" is already retired")
			return
		}
		a.fail(w, r, err)
		return
	}
	a.audit(r, "room.retire", rm.ID, rm.Slug)
	if p.IsAgent() || rm.Role != "owner" {
		// Also in the owner's activity: it is their room.
		a.st.Audit(r.Context(), rm.OwnerID, "", "", "room.retire", rm.ID, "by @"+p.Handle+": "+rm.Slug)
	}
	out.Role, out.LastReadSeq = rm.Role, rm.LastReadSeq
	res := map[string]any{"room": out}
	if in.Archive {
		x, _, ok := a.requestArchive(w, r, rm)
		if !ok {
			return
		}
		res["archive"] = x
	}
	writeJSON(w, http.StatusOK, res)
}

// unretireRoom: POST /api/v1/rooms/{room}/unretire (owner only).
func (a *API) unretireRoom(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok || !ownerOnly(w, rm) {
		return
	}
	p := principal(r)
	notice := store.Post{AuthorID: p.MemberID, KeyID: p.KeyID, KeyLabel: p.KeyLabel,
		Body: "**Un-retired by @" + p.Handle + ".** This room is open again."}
	out, err := a.st.UnretireRoom(r.Context(), rm.ID, notice)
	if errors.Is(err, store.ErrNotRetired) {
		writeErr(w, http.StatusConflict, "not_retired", "room #"+rm.Slug+" is not retired")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "room.unretire", rm.ID, rm.Slug)
	out.Role, out.LastReadSeq = rm.Role, rm.LastReadSeq
	writeJSON(w, http.StatusOK, map[string]any{"room": out})
}
