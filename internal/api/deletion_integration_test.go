package api_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type deleteOut struct {
	Room     string     `json:"room"`
	Status   string     `json:"status"`
	DeleteAt *time.Time `json:"delete_at"`
}

type pendingOut struct {
	Rooms []store.PendingRoom `json:"rooms"`
}

// TestRoomDeletionScheduled: deleting a room schedules it (0032). The room
// is hidden from every member at once, refuses reads and writes, cancels
// its queued runs and drops out of lull checks, keeps its slug, and is
// listed for its owner, who can cancel: it comes back exactly as it was.
func TestRoomDeletionScheduled(t *testing.T) {
	e, brennan, _, team, tasks, pm, _ := workRoomSetup(t)
	ctx := context.Background()
	blake := e.Member("blake")
	b, bl := e.As(brennan), e.As(blake)

	// A work room with a task, a message, a file, a pin and a queued run.
	var wr workRoomOut
	pm.Do("POST", "/api/v1/teams/"+team.Slug+"/rooms", map[string]any{"name": "Batch", "members": []string{"elliot", "blake"},
		"tasks": []string{tasks[0].ID}}).Expect(t, http.StatusCreated).JSON(t, &wr)
	slug := wr.Room.Slug
	base := "/api/v1/rooms/" + slug
	msg := b.Post(slug, "Plan for the batch")
	file := b.Upload(slug, "notes.txt", "text/plain", []byte("keep me"))
	b.Do("POST", base+"/pins", map[string]any{"body": "Ship by Friday"}).Expect(t, http.StatusCreated)
	e.Pool.Exec(ctx, `UPDATE agent_runs SET status = 'done', finished_at = now()`)
	b.Post(slug, "@elliot start on the task")
	var runs struct {
		Runs []store.RoomRun `json:"runs"`
	}
	b.Do("GET", base+"/runs?active=1", nil).Expect(t, http.StatusOK).JSON(t, &runs)
	if len(runs.Runs) != 1 {
		t.Fatalf("queued runs %+v", runs.Runs)
	}
	var members struct {
		Members []store.RoomMember `json:"members"`
	}
	b.Do("GET", base+"/members", nil).Expect(t, http.StatusOK).JSON(t, &members)
	nMembers := len(members.Members)
	// Quiet, so the team has a lull check due for the room's task.
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"lull_minutes": 1}).Expect(t, http.StatusOK)
	for _, k := range tasks[1:] {
		b.Do("PATCH", "/api/v1/tasks/"+k.ID, map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	}
	quiet := func() {
		e.Pool.Exec(ctx, `UPDATE messages SET created_at = created_at - interval '1 hour'`)
		e.Pool.Exec(ctx, `UPDATE agent_runs SET created_at = created_at - interval '1 hour', started_at = started_at - interval '1 hour', finished_at = finished_at - interval '1 hour'`)
		e.Pool.Exec(ctx, `UPDATE tasks SET claimed_at = claimed_at - interval '1 hour', status_note_at = status_note_at - interval '1 hour'`)
		e.Pool.Exec(ctx, `UPDATE teams SET lull_checked_at = NULL`)
	}

	// Only the owner may delete; a member gets 403, the lead too.
	if r := bl.Do("DELETE", base+"?confirm="+slug, nil); r.Status != http.StatusForbidden || r.ErrCode() != "owner_only" {
		t.Fatalf("member deletes: %d %s", r.Status, r.Body)
	}
	pm.Do("DELETE", base+"?confirm="+slug, nil).Expect(t, http.StatusForbidden)

	// Scheduling: 202 with delete_at, the grace period from now.
	var out deleteOut
	before := time.Now()
	b.Do("DELETE", base+"?confirm="+slug, nil).Expect(t, http.StatusAccepted).JSON(t, &out)
	if out.Room != slug || out.Status != "pending_delete" || out.DeleteAt == nil ||
		out.DeleteAt.Before(before.Add(api.DefaultRoomDeleteAfter)) || out.DeleteAt.After(time.Now().Add(api.DefaultRoomDeleteAfter)) {
		t.Fatalf("delete answer %+v", out)
	}
	if e.RoomDeletions.Load() != 0 {
		t.Fatal("scheduling woke the deletion worker")
	}
	var status string
	var by *string
	var requested *time.Time
	e.Pool.QueryRow(ctx, `SELECT status, deleted_by::text, deletion_requested_at FROM rooms WHERE id = $1`, wr.Room.ID).Scan(&status, &by, &requested)
	if status != "pending_delete" || by == nil || *by != brennan.ID || requested == nil {
		t.Fatalf("room row %s %v %v", status, by, requested)
	}
	// Asking again says it is already pending.
	if r := b.Do("DELETE", base+"?confirm="+slug, nil); r.Status != http.StatusConflict || r.ErrCode() != "pending_deletion" {
		t.Fatalf("delete again: %d %s", r.Status, r.Body)
	}

	// Hidden from every member, the owner included: no reads.
	pm.Do("GET", base, nil).Expect(t, http.StatusNotFound)
	for _, c := range []*tu.Client{b, bl} {
		c.Do("GET", base, nil).Expect(t, http.StatusNotFound)
		c.Do("GET", base+"/messages", nil).Expect(t, http.StatusNotFound)
		c.Do("GET", base+"/pins", nil).Expect(t, http.StatusNotFound)
		c.Do("GET", "/api/v1/assets/"+file.ID+"/content", nil).Expect(t, http.StatusNotFound)
		c.Do("GET", "/api/v1/messages/"+msg.ID, nil).Expect(t, http.StatusNotFound)
		var list struct {
			Rooms []store.Room `json:"rooms"`
		}
		c.Do("GET", "/api/v1/rooms", nil).Expect(t, http.StatusOK).JSON(t, &list)
		for _, rm := range list.Rooms {
			if rm.Slug == slug {
				t.Fatalf("pending room still listed")
			}
		}
	}
	if r := b.Do("GET", "/api/v1/search?q=batch", nil).Expect(t, http.StatusOK); strings.Contains(string(r.Body), msg.ID) {
		t.Fatalf("search finds the pending room: %s", r.Body)
	}
	if r := b.Do("GET", "/api/v1/tasks/"+tasks[0].ID, nil); r.Status != http.StatusNotFound {
		t.Fatalf("task in a pending room: %d", r.Status)
	}
	// No writes.
	b.Do("POST", base+"/messages", map[string]any{"body": "hello?"}).Expect(t, http.StatusNotFound)
	b.Do("POST", base+"/assets", map[string]any{"filename": "x.txt", "content_type": "text/plain", "size": 1}).Expect(t, http.StatusNotFound)
	b.Do("PATCH", base, map[string]any{"name": "Renamed"}).Expect(t, http.StatusNotFound)
	b.Do("POST", base+"/retire", nil).Expect(t, http.StatusNotFound)
	if _, err := e.Store.PostMessage(ctx, store.Post{RoomID: wr.Room.ID, AuthorID: brennan.ID, Body: "direct"}, store.DefaultLimits); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("direct post in a pending room: %v", err)
	}
	// No agent runs: the queued one was cancelled, and none is claimable.
	var n int
	e.Pool.QueryRow(ctx, `SELECT count(*) FROM agent_runs WHERE room_id = $1 AND status = 'queued'`, wr.Room.ID).Scan(&n)
	if n != 0 {
		t.Fatalf("%d runs still queued", n)
	}
	// No lull checks for its task.
	quiet()
	if lulls, err := e.Store.LullTeams(ctx, time.Now()); err != nil || len(lulls) != 0 {
		t.Fatalf("lull check for a pending room: %v %+v", err, lulls)
	}

	// The slug stays reserved: a new room of the same name gets another.
	var created roomOut
	b.Do("POST", "/api/v1/rooms", map[string]string{"name": "Batch"}).Expect(t, http.StatusCreated).JSON(t, &created)
	if created.Room.Slug == slug {
		t.Fatal("pending room's slug reused")
	}

	// The owner's pending list; nobody else's.
	var pend pendingOut
	b.Do("GET", "/api/v1/me/rooms/pending-deletion", nil).Expect(t, http.StatusOK).JSON(t, &pend)
	if len(pend.Rooms) != 1 || pend.Rooms[0].Slug != slug || !pend.Rooms[0].DeleteAt.Equal(*out.DeleteAt) ||
		pend.Rooms[0].DeletedBy == nil || *pend.Rooms[0].DeletedBy != "brennan" {
		t.Fatalf("pending %+v", pend.Rooms)
	}
	bl.Do("GET", "/api/v1/me/rooms/pending-deletion", nil).Expect(t, http.StatusOK).JSON(t, &pend)
	if len(pend.Rooms) != 0 {
		t.Fatalf("member sees pending %+v", pend.Rooms)
	}

	// Cancelling: only the owner (a member is told nothing about it).
	bl.Do("POST", base+"/restore", nil).Expect(t, http.StatusNotFound)
	pm.Do("POST", base+"/restore", nil).Expect(t, http.StatusForbidden) // its key lacks rooms:delete
	var back roomOut
	b.Do("POST", base+"/restore", nil).Expect(t, http.StatusOK).JSON(t, &back)
	if back.Room.Slug != slug || back.Room.Role != "owner" {
		t.Fatalf("restored %+v", back.Room)
	}
	if r := b.Do("POST", base+"/restore", nil); r.Status != http.StatusConflict || r.ErrCode() != "not_pending" {
		t.Fatalf("restore again: %d %s", r.Status, r.Body)
	}
	// Back exactly as it was: members, messages, files, pins, task.
	bl.Do("GET", base, nil).Expect(t, http.StatusOK)
	if r := bl.Do("GET", "/api/v1/assets/"+file.ID+"/content", nil).Expect(t, http.StatusOK); string(r.Body) != "keep me" {
		t.Fatalf("file after restore %q", r.Body)
	}
	b.Do("GET", "/api/v1/tasks/"+tasks[0].ID, nil).Expect(t, http.StatusOK)
	b.Do("GET", base+"/members", nil).Expect(t, http.StatusOK).JSON(t, &members)
	if len(members.Members) != nMembers || nMembers < 3 {
		t.Fatalf("members after restore %+v", members.Members)
	}
	var list struct {
		Messages []store.Message `json:"messages"`
	}
	bl.Do("GET", base+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &list)
	last := list.Messages[len(list.Messages)-1]
	if !strings.Contains(last.Body, "Deletion cancelled by @brennan") {
		t.Fatalf("restore notice %+v", last)
	}
	found := false
	for _, m := range list.Messages {
		found = found || m.ID == msg.ID
	}
	if !found {
		t.Fatal("message lost by restoring")
	}
	bl.Post(slug, "back to work")
	b.Do("GET", "/api/v1/me/rooms/pending-deletion", nil).Expect(t, http.StatusOK).JSON(t, &pend)
	if len(pend.Rooms) != 0 {
		t.Fatalf("still pending %+v", pend.Rooms)
	}
	e.Pool.QueryRow(ctx, `SELECT count(*) FROM rooms WHERE id = $1 AND delete_at IS NULL AND deleted_by IS NULL AND status = 'active'`, wr.Room.ID).Scan(&n)
	if n != 1 {
		t.Fatal("deletion columns not cleared")
	}

	// Events: room.deleted (with delete_at) when scheduled, room.restored.
	rows, _ := e.Pool.Query(ctx, `SELECT type, data->>'delete_at' FROM events WHERE room_id = $1 AND type IN ('room.deleted', 'room.restored') ORDER BY id`, wr.Room.ID)
	var evs []string
	for rows.Next() {
		var typ string
		var at *string
		rows.Scan(&typ, &at)
		if at != nil {
			typ += "+delete_at"
		}
		evs = append(evs, typ)
	}
	rows.Close()
	if strings.Join(evs, ",") != "room.deleted+delete_at,room.restored" {
		t.Fatalf("events %v", evs)
	}
	// Audit: scheduled and cancelled.
	var acts []string
	rows, _ = e.Pool.Query(ctx, `SELECT action FROM audit_log WHERE member_id = $1 AND room_id = $2 AND action LIKE 'room.delete%' ORDER BY id`, brennan.ID, wr.Room.ID)
	for rows.Next() {
		var a string
		rows.Scan(&a)
		acts = append(acts, a)
	}
	rows.Close()
	if strings.Join(acts, ",") != "room.delete_scheduled,room.delete_cancelled" {
		t.Fatalf("audit %v", acts)
	}
}

// TestRoomDeletionRetiredAndKeys: a retired room can be deleted, and is
// still retired when restored; a key with rooms:delete deletes, lists and
// restores; one without it cannot.
func TestRoomDeletionRetiredAndKeys(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	e.Member("admin")
	alex := e.Member("alex")
	rm := e.Room(alex, "Old")
	a := e.As(alex)
	a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/retire", nil).Expect(t, http.StatusOK)
	_, ro := e.Key(alex, api.KeyRequest{Label: "ro", Scopes: []string{"rooms:read"}})
	e.Bearer(ro).Do("DELETE", "/api/v1/rooms/"+rm.Slug+"?confirm="+rm.Slug, nil).Expect(t, http.StatusForbidden)
	_, del := e.Key(alex, api.KeyRequest{Label: "deleter", Scopes: []string{"rooms:read", "rooms:delete"}})
	k := e.Bearer(del)
	k.Do("DELETE", "/api/v1/rooms/"+rm.Slug+"?confirm="+rm.Slug, nil).Expect(t, http.StatusAccepted)
	var pend pendingOut
	k.Do("GET", "/api/v1/me/rooms/pending-deletion", nil).Expect(t, http.StatusOK).JSON(t, &pend)
	if len(pend.Rooms) != 1 || !pend.Rooms[0].Retired {
		t.Fatalf("pending %+v", pend.Rooms)
	}
	e.Bearer(ro).Do("POST", "/api/v1/rooms/"+rm.Slug+"/restore", nil).Expect(t, http.StatusForbidden)
	var back roomOut
	k.Do("POST", "/api/v1/rooms/"+rm.Slug+"/restore", nil).Expect(t, http.StatusOK).JSON(t, &back)
	if back.Room.RetiredAt == nil {
		t.Fatalf("restored room no longer retired %+v", back.Room)
	}
	// The restore notice still landed in the read-only room.
	var list struct {
		Messages []store.Message `json:"messages"`
	}
	a.Do("GET", "/api/v1/rooms/"+rm.Slug+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Messages) == 0 || !strings.Contains(list.Messages[len(list.Messages)-1].Body, "Deletion cancelled by @alex") {
		t.Fatalf("messages %+v", list.Messages)
	}
	_ = ctx
}

// TestRoomDeletionImmediate: ?now=1 deletes at once, for the owner and for
// an admin on any room (one they are not in, or one already pending); an
// admin key cannot.
func TestRoomDeletionImmediate(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	admin := e.Member("admin")
	alex, blake := e.Member("alex"), e.Member("blake")
	statusOf := func(id string) string {
		var s string
		if err := e.Pool.QueryRow(ctx, `SELECT status FROM rooms WHERE id = $1`, id).Scan(&s); err != nil {
			return "gone"
		}
		return s
	}

	// The owner, at once.
	one := e.Room(alex, "One", blake)
	var out deleteOut
	e.As(alex).Do("DELETE", "/api/v1/rooms/"+one.Slug+"?confirm="+one.Slug+"&now=1", nil).Expect(t, http.StatusAccepted).JSON(t, &out)
	if out.Status != "deleting" || out.DeleteAt != nil || statusOf(one.ID) != "deleting" || e.RoomDeletions.Load() != 1 {
		t.Fatalf("owner now: %+v %s", out, statusOf(one.ID))
	}
	e.As(blake).Do("GET", "/api/v1/rooms/"+one.Slug, nil).Expect(t, http.StatusNotFound)
	// A member who isn't the owner cannot, even with now=1.
	two := e.Room(alex, "Two", blake)
	e.As(blake).Do("DELETE", "/api/v1/rooms/"+two.Slug+"?confirm="+two.Slug+"&now=1", nil).Expect(t, http.StatusForbidden)
	// The admin, in a room they are not in: still needs the confirmation.
	e.As(admin).Do("DELETE", "/api/v1/rooms/"+two.Slug+"?now=1", nil).Expect(t, http.StatusBadRequest)
	_, ak := e.Key(admin, api.KeyRequest{Label: "admin-key", Scopes: []string{"rooms:read", "rooms:delete"}})
	e.Bearer(ak).Do("DELETE", "/api/v1/rooms/"+two.Slug+"?confirm="+two.Slug+"&now=1", nil).Expect(t, http.StatusNotFound)
	e.As(admin).Do("DELETE", "/api/v1/rooms/"+two.Slug+"?confirm="+two.Slug+"&now=1", nil).Expect(t, http.StatusAccepted)
	if statusOf(two.ID) != "deleting" || e.RoomDeletions.Load() != 2 {
		t.Fatalf("admin now: %s", statusOf(two.ID))
	}
	var target string
	e.Pool.QueryRow(ctx, `SELECT target FROM audit_log WHERE member_id = $1 AND room_id = $2 AND action = 'room.delete'`, alex.ID, two.ID).Scan(&target)
	if !strings.Contains(target, "by admin @admin") {
		t.Fatalf("owner's audit %q", target)
	}
	// A room already pending: the owner (or an admin) can make it go now.
	three := e.Room(alex, "Three")
	e.As(alex).Do("DELETE", "/api/v1/rooms/"+three.Slug+"?confirm="+three.Slug, nil).Expect(t, http.StatusAccepted)
	if statusOf(three.ID) != "pending_delete" {
		t.Fatalf("three %s", statusOf(three.ID))
	}
	e.As(alex).Do("DELETE", "/api/v1/rooms/"+three.Slug+"?confirm="+three.Slug+"&now=1", nil).Expect(t, http.StatusAccepted)
	if statusOf(three.ID) != "deleting" {
		t.Fatalf("three now %s", statusOf(three.ID))
	}
	// A deleting room is gone for the deletion endpoints too.
	e.As(alex).Do("POST", "/api/v1/rooms/"+three.Slug+"/restore", nil).Expect(t, http.StatusNotFound)
	e.As(admin).Do("DELETE", "/api/v1/rooms/"+three.Slug+"?confirm="+three.Slug+"&now=1", nil).Expect(t, http.StatusNotFound)
}
