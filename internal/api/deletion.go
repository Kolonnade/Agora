package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// --- deleting rooms (0032) ---
//
// Deleting a room schedules it: the room is hidden from every member at
// once, takes no reads, writes, agent wakes or checks, and is removed (its
// files, bucket and rows) RoomDeleteAfter later by the server's deletion
// worker. Until then its owner can cancel (POST …/restore), which puts it
// back exactly as it was. ?now=1 deletes at once, for content that must go
// immediately: the owner may ask for it, and so may an admin (signed in,
// not through a key) for any room, including one already pending.

// DefaultRoomDeleteAfter is how long a deleted room waits by default.
const DefaultRoomDeleteAfter = 14 * 24 * time.Hour

// deletableRoom finds the room a deletion endpoint acts on, active or
// pending deletion, and whether the caller is its owner or an admin. A
// member of an active room who is neither gets 403; anyone else 404.
func (a *API) deletableRoom(w http.ResponseWriter, r *http.Request) (rm store.RoomRef, admin, ok bool) {
	p := principal(r)
	rm, err := a.st.RoomToDelete(r.Context(), r.PathValue("room"))
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			a.fail(w, r, err)
			return rm, false, false
		}
		notFound(w)
		return rm, false, false
	}
	owner := rm.OwnerID == p.MemberID && p.AllowsRoom(rm.ID)
	admin = p.IsAdmin && !p.IsKey()
	if owner || admin {
		return rm, admin && !owner, true
	}
	if rm.Status == "active" && p.AllowsRoom(rm.ID) {
		if _, err := a.st.RoomFor(r.Context(), rm.ID, p.MemberID); err == nil {
			writeErr(w, http.StatusForbidden, "owner_only", "only the room's owner can do this")
			return rm, false, false
		}
	}
	notFound(w)
	return rm, false, false
}

// deleteRoom: DELETE /api/v1/rooms/{room}?confirm=<slug>[&now=1].
func (a *API) deleteRoom(w http.ResponseWriter, r *http.Request) {
	rm, admin, ok := a.deletableRoom(w, r)
	if !ok {
		return
	}
	// The web UI asks for the room's name to be typed; the API takes it as
	// ?confirm= so a stray DELETE cannot remove a room.
	if r.URL.Query().Get("confirm") != rm.Slug {
		bad(w, "add ?confirm=<room slug> to delete this room and every file in it")
		return
	}
	p := principal(r)
	now := r.URL.Query().Get("now")
	if now == "1" || now == "true" {
		if err := a.st.BeginRoomDeletion(r.Context(), rm.ID); err != nil {
			a.fail(w, r, err)
			return
		}
		a.audit(r, "room.delete", rm.ID, rm.Slug+" (immediately)")
		if admin {
			a.st.Audit(r.Context(), rm.OwnerID, "", "", "room.delete", rm.ID, "by admin @"+p.Handle+", immediately: "+rm.Slug)
		}
		if a.cfg.OnRoomDeleted != nil {
			a.cfg.OnRoomDeleted()
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"room": rm.Slug, "status": "deleting", "deleting": rm.Slug})
		return
	}
	if rm.Status != "active" {
		writeErr(w, http.StatusConflict, "pending_deletion", "room #"+rm.Slug+" is already pending deletion on "+rm.DeleteAt.UTC().Format(time.DateOnly)+
			"; its owner can cancel it (POST /api/v1/rooms/"+rm.Slug+"/restore), or add &now=1 to delete it at once")
		return
	}
	out, err := a.st.ScheduleRoomDeletion(r.Context(), rm.ID, p.MemberID, time.Now().Add(a.cfg.RoomDeleteAfter))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	on := out.DeleteAt.UTC().Format(time.DateOnly)
	a.audit(r, "room.delete_scheduled", rm.ID, rm.Slug+" (deleted on "+on+")")
	if admin || p.IsAgent() {
		a.st.Audit(r.Context(), rm.OwnerID, "", "", "room.delete_scheduled", rm.ID, "by @"+p.Handle+": "+rm.Slug+" (deleted on "+on+")")
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"room": rm.Slug, "status": out.Status, "delete_at": out.DeleteAt,
		"note": "hidden from every member now; its owner can cancel until then (POST /api/v1/rooms/" + rm.Slug + "/restore)"})
}

// restoreRoom: POST /api/v1/rooms/{room}/restore cancels a pending deletion
// (the owner, or an admin).
func (a *API) restoreRoom(w http.ResponseWriter, r *http.Request) {
	rm, admin, ok := a.deletableRoom(w, r)
	if !ok {
		return
	}
	p := principal(r)
	by := "@" + p.Handle
	if admin {
		by = "admin @" + p.Handle
	}
	notice := store.Post{AuthorID: p.MemberID, KeyID: p.KeyID, KeyLabel: p.KeyLabel,
		Body: "**Deletion cancelled by " + by + ".** This room was going to be deleted; it is back as it was, with its members, messages, tasks and files."}
	out, err := a.st.RestoreRoom(r.Context(), rm.ID, notice)
	if errors.Is(err, store.ErrNotPending) {
		writeErr(w, http.StatusConflict, "not_pending", "room #"+rm.Slug+" is not pending deletion")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "room.delete_cancelled", rm.ID, rm.Slug)
	if admin {
		a.st.Audit(r.Context(), rm.OwnerID, "", "", "room.delete_cancelled", rm.ID, "by "+by+": "+rm.Slug)
	}
	if full, err := a.st.RoomFor(r.Context(), rm.ID, p.MemberID); err == nil {
		out = full
	}
	writeJSON(w, http.StatusOK, map[string]any{"room": out})
}

// pendingDeletions: GET /api/v1/me/rooms/pending-deletion lists the rooms the
// caller owns that are pending deletion.
func (a *API) pendingDeletions(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	list, err := a.st.PendingDeletions(r.Context(), p.MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := make([]store.PendingRoom, 0, len(list))
	for _, rm := range list {
		if p.AllowsRoom(rm.ID) {
			out = append(out, rm)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"rooms": out})
}
