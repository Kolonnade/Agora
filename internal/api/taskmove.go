package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// --- moving tasks between teams (0021) ---
//
// A task moves when the caller is on both teams (the key's room allowlist
// narrows teams as usual) and owns the source team or created the task.
// Agents follow the same rule with their own memberships: an agent is never
// a team's owner, so it moves only tasks it created, to teams it is on.
// When the task's room is linked to the destination team it stays there;
// otherwise it is announced again in a destination room the caller is in.

// refusal is why one task could not be moved.
type refusal struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (f *refusal) write(w http.ResponseWriter) { writeErr(w, f.Status, f.Code, f.Message) }

// moveDest is the destination of a move: the team, and the room a task is
// announced in again when its own room is not linked to the team ("" when
// the caller has none there).
type moveDest struct {
	team store.Team
	room store.Room
}

// moveDestination resolves the destination team and, from roomRef or the
// first of its rooms the caller is in, the room for new announcements.
func (a *API) moveDestination(w http.ResponseWriter, r *http.Request, teamRef, roomRef string) (moveDest, bool) {
	var d moveDest
	var ok bool
	if d.team, ok = a.team(w, r, teamRef); !ok {
		return d, false
	}
	p := principal(r)
	if roomRef != "" {
		if d.room, ok = a.roomByID(w, r, roomRef); !ok {
			return d, false
		}
		if d.room.TeamID == nil || *d.room.TeamID != d.team.ID {
			bad(w, "room "+d.room.Slug+" is not linked to team "+d.team.Slug)
			return d, false
		}
		if refuseRetired(w, d.room) {
			return d, false
		}
		return d, true
	}
	for _, tr := range d.team.Rooms {
		if x, err := a.st.RoomFor(r.Context(), tr.ID, p.MemberID); err == nil && p.AllowsRoom(x.ID) && !x.Retired() {
			d.room = x
			break
		}
	}
	return d, true
}

// mayMove reports whether the caller may move t out of its team: they own
// that team or created the task. The caller is already known to be on it.
func mayMove(p *authz.Principal, t store.Task, srcOwner bool) *refusal {
	if srcOwner || t.CreatedBy == p.Handle {
		return nil
	}
	return &refusal{http.StatusForbidden, "not_allowed", "only the task's creator or the owner of team " + t.Team + " can move it to another team"}
}

// moveOne moves t to d, posting the notices and the audit entry.
func (a *API) moveOne(r *http.Request, t store.Task, d moveDest) (store.TaskMoved, *refusal) {
	p := principal(r)
	ctx := r.Context()
	if t.TeamID == d.team.ID {
		return store.TaskMoved{Task: t, From: t}, nil
	}
	room := t.RoomID
	linked := false
	for _, tr := range d.team.Rooms {
		linked = linked || tr.ID == t.RoomID
	}
	if !linked {
		if d.room.ID == "" {
			return store.TaskMoved{}, &refusal{http.StatusBadRequest, "no_room", "task " + t.ID + " is announced in #" + t.Room +
				", which is not linked to team " + d.team.Slug + ", so it must be announced again in one of that team's rooms, and team " +
				d.team.Slug + " has none you are in; link a room to it, or pass room"}
		}
		if !p.Has(authz.MessagesWrite) {
			return store.TaskMoved{}, &refusal{http.StatusForbidden, "missing_scope", "moving this task announces it again in #" + d.room.Slug + ", which needs the messages:write scope"}
		}
		room = d.room.ID
	}
	mv, err := a.st.MoveTask(ctx, store.TaskMove{TaskID: t.ID, Seen: &t, ToTeamID: d.team.ID, RoomID: room, FromTeam: t.Team,
		Announce: a.post(r, p, room, postIn{})}, a.cfg.Limits)
	if errors.Is(err, store.ErrMovedMeanwhile) {
		return mv, &refusal{http.StatusConflict, "conflict", "task " + t.ID + " was moved or changed by someone else meanwhile; look again"}
	}
	if err != nil {
		a.log.Error("move task", "task", t.ID, "err", err)
		return mv, &refusal{http.StatusInternalServerError, "internal", "moving the task failed"}
	}
	a.moveNotices(r, mv)
	a.audit(r, "task.move", mv.Task.RoomID, t.ID+" "+mv.From.Team+" → "+mv.Task.Team)
	return mv, nil
}

// moveNotices records a move in the task's old thread and, when it stayed
// in its room, says so there. A re-announcement is the new room's notice.
// They are bookkeeping by the mover (Notice: they wake nobody); a failed
// notice does not undo the move.
func (a *API) moveNotices(r *http.Request, mv store.TaskMoved) {
	p := principal(r)
	var cleared []string
	if mv.ClearedClaim != nil {
		line := "@" + *mv.ClearedClaim + "'s claim was cleared (not on team " + mv.Task.Team + ")"
		if mv.From.Status == "claimed" {
			line += ", so it is open again"
		}
		cleared = append(cleared, line+".")
	}
	if mv.ClearedAssignee != nil {
		cleared = append(cleared, "Its assignee @"+*mv.ClearedAssignee+" was cleared (not on team "+mv.Task.Team+" and in #"+mv.Task.Room+").")
	}
	body := "**Moved from team " + mv.From.Team + " to team " + mv.Task.Team + ".**"
	switch {
	case mv.Reannounced && mv.From.TeamID == mv.Task.TeamID:
		body = "**Moved to #" + mv.Task.Room + ".** [Continue there](/r/" + mv.Task.Room + "/t/" + mv.Task.MessageID + "). This thread stays as its history."
	case mv.Reannounced:
		body = "**Moved to team " + mv.Task.Team + ".** It is now announced in #" + mv.Task.Room +
			": [continue there](/r/" + mv.Task.Room + "/t/" + mv.Task.MessageID + "). This thread stays as its history."
	}
	if len(cleared) > 0 {
		body += "\n\n" + strings.Join(cleared, " ")
	}
	if a.st.RoomWritable(r.Context(), mv.From.RoomID) != nil {
		return // the old room is retired (read-only) or gone
	}
	post := store.Post{RoomID: mv.From.RoomID, AuthorID: p.MemberID, KeyID: p.KeyID, KeyLabel: p.KeyLabel,
		Body: body, ThreadID: a.st.TaskThreadRoot(r.Context(), mv.From.MessageID), Notice: true}
	if _, err := a.st.PostMessage(r.Context(), post, a.cfg.Limits); err != nil {
		a.log.Warn("task move notice", "task", mv.Task.ID, "err", err)
	}
}

// mayMoveInTeam reports whether the caller may move t to another of its
// team's rooms: the team's owner, its lead (who opens work rooms, 0023), or
// the task's creator.
func mayMoveInTeam(p *authz.Principal, t store.Task, team store.Team) *refusal {
	if team.Role == "owner" || (team.LeadID != nil && *team.LeadID == p.MemberID) || t.CreatedBy == p.Handle {
		return nil
	}
	return &refusal{http.StatusForbidden, "not_allowed", "only the task's creator, the owner of team " + t.Team + " or its lead can move it to another of the team's rooms"}
}

// moveInTeam announces t again in rm, another room of its own team, and
// records it on rm when rm is a work room. Its claim, assignee (when in
// rm), status and review rounds are kept.
func (a *API) moveInTeam(r *http.Request, t store.Task, rm store.Room) (store.Task, *refusal) {
	p := principal(r)
	if rm.TeamID == nil || *rm.TeamID != t.TeamID {
		return t, &refusal{http.StatusBadRequest, "bad_request", "room " + rm.Slug + " is not linked to team " + t.Team}
	}
	if rm.ID != t.RoomID {
		if rm.Retired() {
			return t, &refusal{http.StatusConflict, "room_retired", retiredMessage(rm)}
		}
		if !p.Has(authz.MessagesWrite) {
			return t, &refusal{http.StatusForbidden, "missing_scope", "moving this task announces it again in #" + rm.Slug + ", which needs the messages:write scope"}
		}
		mv, err := a.st.MoveTask(r.Context(), store.TaskMove{TaskID: t.ID, Seen: &t, ToTeamID: t.TeamID, RoomID: rm.ID, FromTeam: t.Team,
			Announce: a.post(r, p, rm.ID, postIn{})}, a.cfg.Limits)
		if errors.Is(err, store.ErrMovedMeanwhile) {
			return t, &refusal{http.StatusConflict, "conflict", "task " + t.ID + " was moved or changed by someone else meanwhile; look again"}
		}
		if err != nil {
			a.log.Error("move task", "task", t.ID, "err", err)
			return t, &refusal{http.StatusInternalServerError, "internal", "moving the task failed"}
		}
		a.moveNotices(r, mv)
		a.audit(r, "task.move", rm.ID, t.ID+" #"+mv.From.Room+" → #"+rm.Slug)
		t = mv.Task
	}
	if err := a.st.AddWorkRoomTask(r.Context(), rm.ID, t.ID); err != nil {
		a.log.Warn("work room task", "room", rm.Slug, "task", t.ID, "err", err)
	}
	return t, nil
}

// moveToRoom moves one task to another room of its team: PATCH
// /api/v1/tasks/{id} with {room} and no team.
func (a *API) moveToRoom(w http.ResponseWriter, r *http.Request, t store.Task, roomRef string) (store.Task, bool) {
	p := principal(r)
	team, err := a.st.TeamFor(r.Context(), t.TeamID, p.MemberID)
	if err != nil {
		a.fail(w, r, err)
		return t, false
	}
	if f := mayMoveInTeam(p, t, team); f != nil {
		f.write(w)
		return t, false
	}
	rm, ok := a.roomByID(w, r, roomRef)
	if !ok {
		return t, false
	}
	out, f := a.moveInTeam(r, t, rm)
	if f != nil {
		f.write(w)
		return t, false
	}
	return out, true
}

// moveTask moves one task: PATCH /api/v1/tasks/{id} with {team, room}.
func (a *API) moveTask(w http.ResponseWriter, r *http.Request, t store.Task, teamRef, roomRef string) (store.Task, bool) {
	p := principal(r)
	src, err := a.st.TeamFor(r.Context(), t.TeamID, p.MemberID)
	if err != nil {
		a.fail(w, r, err)
		return t, false
	}
	if f := mayMove(p, t, src.Role == "owner"); f != nil {
		f.write(w)
		return t, false
	}
	d, ok := a.moveDestination(w, r, teamRef, roomRef)
	if !ok {
		return t, false
	}
	mv, f := a.moveOne(r, t, d)
	if f != nil {
		f.write(w)
		return t, false
	}
	return mv.Task, true
}

// moveTasks moves every task (or every task with a status) of one team to
// another: POST /api/v1/tasks/move {from, team, status, room}. Tasks the
// caller may not move, or that can't be, are listed as skipped.
func (a *API) moveTasks(w http.ResponseWriter, r *http.Request) {
	var in struct {
		From   string `json:"from"`
		Team   string `json:"team"`
		Status string `json:"status"`
		Room   string `json:"room"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.From == "" || in.Team == "" {
		bad(w, "from (the team to move tasks out of) and team (the team to move them to) are required")
		return
	}
	if in.Status != "" && !validStatus(in.Status) {
		bad(w, "status must be one of "+strings.Join(store.TaskStatuses, ", "))
		return
	}
	src, ok := a.team(w, r, in.From)
	if !ok {
		return
	}
	d, ok := a.moveDestination(w, r, in.Team, in.Room)
	if !ok {
		return
	}
	if src.ID == d.team.ID {
		bad(w, "from and team are the same team")
		return
	}
	ts, err := a.st.ListTasks(r.Context(), store.TaskFilter{TeamIDs: []string{src.ID}, Status: in.Status})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	type skipped struct {
		Task store.Task `json:"task"`
		refusal
	}
	p := principal(r)
	moved, skip := []store.Task{}, []skipped{}
	// Oldest first, so the new announcements keep their order.
	for i := len(ts) - 1; i >= 0; i-- {
		t := ts[i]
		f := mayMove(p, t, src.Role == "owner")
		if f == nil {
			var mv store.TaskMoved
			if mv, f = a.moveOne(r, t, d); f == nil {
				moved = append(moved, mv.Task)
				continue
			}
		}
		skip = append(skip, skipped{t, *f})
	}
	writeJSON(w, http.StatusOK, map[string]any{"moved": moved, "skipped": skip})
}
