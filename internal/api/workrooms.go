package api

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// --- work rooms (0023) ---
//
// A team's lead (or its owner) opens a work room for a batch of the team's
// tasks: a room linked to the team, owned by the team's owner, with the
// agents (and people) who will do the work. The batch's tasks are announced
// again there, so their threads, and the work, stay out of the team's main
// room; every room linked to the team still shows their status. The room
// records who opened it and which tasks it was opened for (0024 retires it
// once they are all finished).
//
// Limits (as 0020 has for agents): the room inherits only the team's
// members, and nobody can be added that the opener could not wake (another
// person's agent must let anyone in a room wake it, mention_policy room).

// Caps on one work room.
const (
	MaxWorkRoomMembers = 30
	MaxWorkRoomTasks   = 50
)

func (a *API) openWorkRoom(w http.ResponseWriter, r *http.Request) {
	t, ok := a.team(w, r, r.PathValue("team"))
	if !ok {
		return
	}
	p := principal(r)
	if t.Role != "owner" && (t.LeadID == nil || *t.LeadID != p.MemberID) {
		writeErr(w, http.StatusForbidden, "not_allowed", "only the owner of team "+t.Slug+" or its lead can open a work room for it")
		return
	}
	if p.IsKey() && p.RoomIDs != nil {
		writeErr(w, http.StatusForbidden, "forbidden", "a key limited to particular rooms cannot create rooms")
		return
	}
	var in struct {
		Name    string   `json:"name"`
		Topic   string   `json:"topic"`
		Members []string `json:"members"` // handles or emails, on the team
		Tasks   []string `json:"tasks"`   // ids of the team's tasks
	}
	if !decode(w, r, &in) {
		return
	}
	if !validName(in.Name, 80) {
		bad(w, "name is required, up to 80 characters, one line")
		return
	}
	if utf8.RuneCountInString(in.Topic) > 300 {
		bad(w, "topic is at most 300 characters")
		return
	}
	if len(in.Members) > MaxWorkRoomMembers || len(in.Tasks) > MaxWorkRoomTasks {
		bad(w, "a work room takes at most 30 members and 50 tasks")
		return
	}
	if len(in.Tasks) > 0 && !(p.Has(authz.TasksWrite) && p.Has(authz.MessagesWrite)) {
		writeErr(w, http.StatusForbidden, "missing_scope", "moving tasks into the room announces them there, which needs the tasks:write and messages:write scopes")
		return
	}
	ctx := r.Context()

	// Members: the team's owner (who owns the room), the opener and the
	// team's lead always; then the ones asked for.
	members := []string{}
	seen := map[string]bool{t.OwnerID: true}
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			members = append(members, id)
		}
	}
	add(p.MemberID)
	if t.LeadID != nil {
		add(*t.LeadID)
	}
	for _, ref := range in.Members {
		ref = strings.TrimPrefix(strings.TrimSpace(ref), "@")
		if ref == "" {
			continue
		}
		m, err := a.st.MemberByHandleOrEmail(ctx, ref)
		if err != nil {
			writeErr(w, http.StatusNotFound, "not_found", "no member @"+ref)
			return
		}
		if seen[m.ID] {
			continue
		}
		if on, err := a.st.IsTeamMember(ctx, t.ID, m.ID); err != nil {
			a.fail(w, r, err)
			return
		} else if !on {
			writeErr(w, http.StatusBadRequest, "not_on_team", "@"+m.Handle+" is not on team "+t.Slug+"; a work room takes only the team's members, so ask the team's owner to add them first")
			return
		}
		if m.Kind == "agent" {
			ag, err := a.st.AgentByRef(ctx, m.ID)
			if err != nil {
				a.fail(w, r, err)
				return
			}
			// Only agents the opener could wake: its own (or its owner's)
			// agents, or another person's that anyone in a room may wake.
			if ag.Owner.ID != p.Person() && ag.MentionPolicy != "room" {
				msg := "@" + m.Handle + " answers only its owner, so you could not wake it in the work room"
				if p.IsAgent() {
					a.refuseAgent(w, r, m.Handle, "work room in team "+t.Slug, msg)
					return
				}
				writeErr(w, http.StatusForbidden, "cannot_wake", msg+"; its owner can set its mention policy to room")
				return
			}
		}
		add(m.ID)
	}

	// Tasks: the team's own.
	var tasks []store.Task
	taskSeen := map[string]bool{}
	for _, id := range in.Tasks {
		k, err := a.st.Task(ctx, strings.TrimSpace(id))
		if err != nil || k.TeamID != t.ID {
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				a.fail(w, r, err)
				return
			}
			writeErr(w, http.StatusBadRequest, "not_on_team", "task "+id+" is not one of team "+t.Slug+"'s tasks")
			return
		}
		if !taskSeen[k.ID] {
			taskSeen[k.ID] = true
			tasks = append(tasks, k)
		}
	}

	id := store.NewUUID()
	bkt, err := a.cfg.Assets.BucketName(id)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if err := a.cfg.Assets.EnsureBucket(ctx, bkt); err != nil {
		a.log.Error("create bucket", "bucket", bkt, "err", err)
		writeErr(w, http.StatusBadGateway, "storage_unavailable", "could not create the room's storage; try again")
		return
	}
	// The tasks are recorded on the room as each one moves in
	// (moveInTeam), so one that fails to move is not counted as the
	// room's (0024 retires the room when all of its tasks are finished).
	rm, err := a.st.CreateWorkRoom(ctx, store.NewWorkRoom{ID: id, Bucket: bkt, Name: strings.TrimSpace(in.Name), Topic: strings.TrimSpace(in.Topic),
		TeamID: t.ID, OwnerID: t.OwnerID, OpenedBy: p.MemberID, Members: members})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "room.create", rm.ID, rm.Slug+" (work room for team "+t.Slug+")")

	type skipped struct {
		Task store.Task `json:"task"`
		refusal
	}
	moved, skip := []store.Task{}, []skipped{}
	for _, k := range tasks {
		out, f := a.moveInTeam(r, k, rm)
		if f != nil {
			skip = append(skip, skipped{k, *f})
			continue
		}
		moved = append(moved, out)
	}
	ms, err := a.st.RoomMembers(ctx, rm.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if p.IsKey() {
		for i := range ms {
			ms[i].Email = ""
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"room": rm, "members": ms, "tasks": moved, "skipped": skip})
}
