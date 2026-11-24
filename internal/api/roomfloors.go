package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/Kolonnade/Agora/internal/store"
)

// Room floors (issue 0099): each person's own arrangement of the rooms
// they belong to. Everything here is the caller's own: their floors, and
// rooms they belong to. A hosted agent's floors are its own, never its
// owner's — a floor changes only its owner's sidebar.

// floorsOut is the caller's floors, with which one the sidebar shows.
func (a *API) floorsOut(ctx context.Context, memberID string) (map[string]any, error) {
	fs, err := a.st.ListFloors(ctx, memberID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"floors": fs}, nil
}

func (a *API) listFloors(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	out, err := a.floorsOut(r.Context(), p.MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// floorFail maps the floor errors.
func (a *API) floorFail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrFloorName):
		bad(w, "a floor name is 1 to 64 characters, trimmed")
	case errors.Is(err, store.ErrFloorNotRemovable):
		writeErr(w, http.StatusConflict, "floor_not_removable", "the Ground floor is permanent; rename it instead")
	case errors.Is(err, store.ErrFloorNotEmpty):
		writeErr(w, http.StatusConflict, "floor_not_empty", "this floor still holds rooms: move or delete them first")
	default:
		a.fail(w, r, err)
	}
}

func (a *API) createFloor(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var in struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	f, err := a.st.CreateFloor(r.Context(), p.MemberID, in.Name)
	if err != nil {
		a.floorFail(w, r, err)
		return
	}
	a.audit(r, "floor.create", "", f.Name)
	writeJSON(w, http.StatusCreated, map[string]any{"floor": f})
}

// floor is one of the caller's, or not found: a floor is only ever its
// owner's, so any other id is a 404, the same answer as no such floor.
func (a *API) floor(w http.ResponseWriter, r *http.Request) (string, bool) {
	p := principal(r)
	id := r.PathValue("floor")
	var owner string
	if err := a.st.Pool.QueryRow(r.Context(), `SELECT member_id FROM room_floors WHERE id = $1 AND member_id = $2`, id, p.MemberID).Scan(&owner); err != nil {
		notFound(w)
		return "", false
	}
	return id, true
}

func (a *API) updateFloor(w http.ResponseWriter, r *http.Request) {
	id, ok := a.floor(w, r)
	if !ok {
		return
	}
	p := principal(r)
	var in struct {
		Name *string `json:"name"`
		To   *int    `json:"to"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Name == nil && in.To == nil {
		bad(w, "give name (rename) and/or to (position, 0 first)")
		return
	}
	f, err := a.st.UpdateFloor(r.Context(), p.MemberID, id, in.Name, in.To)
	if err != nil {
		a.floorFail(w, r, err)
		return
	}
	if in.Name != nil {
		a.audit(r, "floor.rename", "", f.Name)
	}
	if in.To != nil {
		a.audit(r, "floor.reorder", "", f.Name)
	}
	writeJSON(w, http.StatusOK, map[string]any{"floor": f})
}

func (a *API) removeFloor(w http.ResponseWriter, r *http.Request) {
	id, ok := a.floor(w, r)
	if !ok {
		return
	}
	p := principal(r)
	if err := a.st.RemoveFloor(r.Context(), p.MemberID, id); err != nil {
		a.floorFail(w, r, err)
		return
	}
	a.audit(r, "floor.remove", "", id)
	writeJSON(w, http.StatusOK, map[string]any{"removed": id})
}

func (a *API) moveRoomToFloor(w http.ResponseWriter, r *http.Request) {
	id, ok := a.floor(w, r)
	if !ok {
		return
	}
	p := principal(r)
	// The room is in the path; the body may repeat it (an empty body is
	// fine, as the web forms send).
	var in struct {
		Room string `json:"room"`
	}
	if r.ContentLength != 0 {
		if !decode(w, r, &in) {
			return
		}
	}
	roomRef := r.PathValue("room")
	if strings.TrimSpace(in.Room) != "" && in.Room != roomRef {
		bad(w, "room in the path and the body disagree")
		return
	}
	rm, err := a.st.MoveRoomToFloor(r.Context(), p.MemberID, roomRef, id)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "floor.room.move", "", rm.Slug)
	writeJSON(w, http.StatusOK, map[string]any{"floor": id, "room": map[string]string{"id": rm.ID, "slug": rm.Slug, "name": rm.Name}})
}
