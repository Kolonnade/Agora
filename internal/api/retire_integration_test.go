package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type roomOut struct {
	Room store.Room `json:"room"`
}

// TestRetireRoom: who may retire a room, every write a retired room
// refuses, what still works, and un-retiring (0024).
func TestRetireRoom(t *testing.T) {
	e, brennan, core, team, tasks, pm, _ := workRoomSetup(t)
	ctx := context.Background()
	b, bl := e.As(brennan), e.As(e.Member("blake"))

	// The lead opens a work room for two tasks.
	var wr workRoomOut
	pm.Do("POST", "/api/v1/teams/"+team.Slug+"/rooms", map[string]any{"name": "Batch", "members": []string{"elliot"},
		"tasks": []string{tasks[0].ID, tasks[1].ID}}).Expect(t, http.StatusCreated).JSON(t, &wr)
	batch := wr.Room.Slug
	base := "/api/v1/rooms/" + batch

	// Things to change once it is retired: a message, a reply, a file, a
	// pin, an upload left unfinished, and a queued run.
	msg := b.Post(batch, "Plan for the batch")
	b.Post(batch, "First step", map[string]any{"thread_id": msg.ID})
	img := b.Upload(batch, "p.png", "image/png", tu.PNG(t, 16, 16))
	pending := b.StartUpload(batch, "q.png", "image/png", 10)
	var pin struct {
		Pin store.Pin `json:"pin"`
	}
	b.Do("POST", base+"/pins", map[string]any{"body": "Ship by Friday"}).Expect(t, http.StatusCreated).JSON(t, &pin)
	b.Post(batch, "@elliot start on the first task")
	var runs struct {
		Runs []store.RoomRun `json:"runs"`
	}
	b.Do("GET", base+"/runs?active=1", nil).Expect(t, http.StatusOK).JSON(t, &runs)
	if len(runs.Runs) != 1 {
		t.Fatalf("queued runs %+v", runs.Runs)
	}

	// Who may retire it: not a member who isn't the owner, nor the lead for
	// a room it didn't open.
	if r := bl.Do("POST", "/api/v1/rooms/"+core.Slug+"/retire", nil); r.Status != http.StatusForbidden || r.ErrCode() != "owner_only" {
		t.Fatalf("blake retires core: %d %s", r.Status, r.Body)
	}
	if r := pm.Do("POST", "/api/v1/rooms/"+core.Slug+"/retire", nil); r.Status != http.StatusForbidden || !strings.Contains(string(r.Body), "work room it opened") {
		t.Fatalf("pm retires core: %d %s", r.Status, r.Body)
	}

	// The lead retires the work room it opened.
	var out roomOut
	pm.Do("POST", base+"/retire", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Room.RetiredAt == nil || time.Since(*out.Room.RetiredAt) > time.Minute || out.Room.RetiredBy == nil || *out.Room.RetiredBy != "paige" {
		t.Fatalf("retired room %+v", out.Room)
	}
	if r := pm.Do("POST", base+"/retire", nil); r.Status != http.StatusConflict || r.ErrCode() != "already_retired" {
		t.Fatalf("retire again: %d %s", r.Status, r.Body)
	}
	// The queued run was cancelled.
	b.Do("GET", base+"/runs?active=1", nil).Expect(t, http.StatusOK).JSON(t, &runs)
	if len(runs.Runs) != 0 {
		t.Fatalf("runs still queued %+v", runs.Runs)
	}
	// Notice, event and audit.
	var list struct {
		Messages []store.Message `json:"messages"`
	}
	b.Do("GET", base+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &list)
	last := list.Messages[len(list.Messages)-1]
	if !strings.Contains(last.Body, "Retired by @paige") || !strings.Contains(last.Body, "archived and read-only") {
		t.Fatalf("notice %q", last.Body)
	}
	var events int
	e.Pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE room_id = $1 AND type = 'room.retired'`, wr.Room.ID).Scan(&events)
	if events != 1 {
		t.Fatalf("room.retired events: %d", events)
	}
	var audit struct {
		Entries []struct {
			Action string `json:"action"`
			Target string `json:"target"`
		} `json:"entries"`
	}
	b.Do("GET", "/api/v1/audit", nil).Expect(t, http.StatusOK).JSON(t, &audit)
	if audit.Entries[0].Action != "room.retire" || !strings.Contains(audit.Entries[0].Target, "by @paige: "+batch) {
		t.Fatalf("owner's audit %+v", audit.Entries[0])
	}

	// Every write is refused.
	for _, w := range []struct {
		name, method, path string
		body               any
	}{
		{"message", "POST", base + "/messages", map[string]any{"body": "hello?"}},
		{"reply", "POST", base + "/messages", map[string]any{"body": "and?", "thread_id": msg.ID}},
		{"edit", "PATCH", "/api/v1/messages/" + msg.ID, map[string]any{"body": "Changed"}},
		{"delete message", "DELETE", "/api/v1/messages/" + msg.ID, nil},
		{"continue", "POST", "/api/v1/messages/" + msg.ID + "/continue", nil},
		{"upload", "POST", base + "/assets", map[string]any{"filename": "x.txt", "content_type": "text/plain", "size": 3}},
		{"delete file", "DELETE", "/api/v1/assets/" + img.ID, nil},
		{"pin", "POST", base + "/pins", map[string]any{"message_id": msg.ID}},
		{"edit pin", "PATCH", "/api/v1/pins/" + pin.Pin.ID, map[string]any{"body": "Ship Monday"}},
		{"unpin", "DELETE", "/api/v1/pins/" + pin.Pin.ID, nil},
		{"task", "POST", "/api/v1/tasks", map[string]any{"room": batch, "title": "One more"}},
		{"claim", "POST", "/api/v1/tasks/" + tasks[0].ID + "/claim", nil},
		{"claim by status", "PATCH", "/api/v1/tasks/" + tasks[0].ID, map[string]any{"status": "claimed"}},
		{"task note", "PATCH", "/api/v1/tasks/" + tasks[0].ID, map[string]any{"note": "Looking at it"}},
		{"move a task in", "PATCH", "/api/v1/tasks/" + tasks[2].ID, map[string]any{"room": batch}},
		{"invite", "POST", base + "/invites", nil},
		{"add member", "POST", base + "/members", map[string]any{"member": "blake"}},
		{"rename", "PATCH", base, map[string]any{"name": "Renamed"}},
	} {
		if r := b.Do(w.method, w.path, w.body); r.Status != http.StatusConflict || r.ErrCode() != "room_retired" {
			t.Fatalf("%s: %d %s", w.name, r.Status, r.Body)
		}
	}
	if r := b.DoHeader("PUT", "/api/v1/assets/"+pending+"/content", make([]byte, 10), http.Header{"Content-Type": {"image/png"}}); r.Status != http.StatusConflict {
		t.Fatalf("finish upload: %d %s", r.Status, r.Body)
	}
	// The lead's run token is refused too.
	if r := pm.Do("POST", base+"/messages", map[string]any{"body": "done here"}); r.Status != http.StatusConflict {
		t.Fatalf("pm posts: %d %s", r.Status, r.Body)
	}
	// So is a message the store is asked to post directly (an agent's
	// reply, a check).
	if _, err := e.Store.PostMessage(ctx, store.Post{RoomID: wr.Room.ID, AuthorID: brennan.ID, Body: "x"}, store.DefaultLimits); err != store.ErrRetired {
		t.Fatalf("store post: %v", err)
	}
	b.Do("GET", base+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if n := len(list.Messages); list.Messages[n-1].ID != last.ID {
		t.Fatalf("something was posted: %+v", list.Messages[n-1])
	}

	// Reading, searching, downloading and marking read still work.
	b.Do("GET", base, nil).Expect(t, http.StatusOK)
	b.Do("GET", "/api/v1/messages/"+msg.ID+"/thread", nil).Expect(t, http.StatusOK)
	b.Do("GET", "/api/v1/assets/"+img.ID+"/content", nil).Expect(t, http.StatusOK)
	b.Do("POST", base+"/read", map[string]any{"seq": 100}).Expect(t, http.StatusNoContent)
	var hits struct {
		Results []store.SearchResult `json:"results"`
	}
	b.Do("GET", "/api/v1/search?q=batch&room="+batch, nil).Expect(t, http.StatusOK).JSON(t, &hits)
	if len(hits.Results) == 0 {
		t.Fatal("search found nothing in the retired room")
	}
	var rooms struct {
		Rooms []store.Room `json:"rooms"`
	}
	b.Do("GET", "/api/v1/rooms", nil).Expect(t, http.StatusOK).JSON(t, &rooms)
	if n := len(rooms.Rooms); n != 2 || rooms.Rooms[n-1].Slug != batch || rooms.Rooms[n-1].RetiredAt == nil {
		t.Fatalf("room list %+v", rooms.Rooms)
	}
	// A task's status (and its status note) still change from elsewhere;
	// nothing is posted in the read-only thread.
	var to taskOut
	b.Do("PATCH", "/api/v1/tasks/"+tasks[1].ID, map[string]any{"status": "done", "status_note": "Shipped"}).Expect(t, http.StatusOK).JSON(t, &to)
	if to.Task.Status != "done" || to.Task.StatusNote != "Shipped" {
		t.Fatalf("task %+v", to.Task)
	}
	b.Do("GET", base+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if n := len(list.Messages); list.Messages[n-1].ID != last.ID {
		t.Fatalf("a task change posted in the retired room: %+v", list.Messages[n-1])
	}
	// New tasks of the team go to a room that isn't retired.
	nt := newTask(t, b, map[string]any{"team": team.Slug, "title": "Elsewhere"})
	if nt.Room != core.Slug {
		t.Fatalf("new task in %s", nt.Room)
	}
	// A task can be moved out, to go on (no notice in the old thread).
	moved := moveTask(t, b, tasks[0].ID, map[string]any{"room": core.Slug}, http.StatusOK)
	if moved.Room != core.Slug {
		t.Fatalf("moved %+v", moved)
	}
	b.Do("POST", "/api/v1/tasks/"+tasks[0].ID+"/claim", nil).Expect(t, http.StatusOK)

	// Only the owner un-retires it.
	if r := pm.Do("POST", base+"/unretire", nil); r.Status != http.StatusForbidden {
		t.Fatalf("pm unretires: %d %s", r.Status, r.Body)
	}
	out = roomOut{}
	b.Do("POST", base+"/unretire", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Room.Slug != batch || out.Room.RetiredAt != nil || out.Room.RetiredBy != nil {
		t.Fatalf("unretired %+v", out.Room)
	}
	if r := b.Do("POST", base+"/unretire", nil); r.Status != http.StatusConflict || r.ErrCode() != "not_retired" {
		t.Fatalf("unretire again: %d %s", r.Status, r.Body)
	}
	b.Post(batch, "Back to work")
	b.Do("PATCH", "/api/v1/messages/"+msg.ID, map[string]any{"body": "Plan, revised"}).Expect(t, http.StatusOK)
	b.Do("DELETE", "/api/v1/pins/"+pin.Pin.ID, nil).Expect(t, http.StatusOK)
	newTask(t, b, map[string]any{"room": batch, "title": "One more"})
	e.Pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE room_id = $1 AND type = 'room.unretired'`, wr.Room.ID).Scan(&events)
	if events != 1 {
		t.Fatalf("room.unretired events: %d", events)
	}

	// Retiring deletes nothing; the owner can still delete a retired room
	// outright (DELETE), which is its own action.
	b.Do("POST", base+"/retire", nil).Expect(t, http.StatusOK)
	var n int
	e.Pool.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE room_id = $1`, wr.Room.ID).Scan(&n)
	if n == 0 {
		t.Fatal("retiring lost the room's tasks")
	}
	if r := pm.Do("DELETE", base+"?confirm="+batch, nil); r.Status != http.StatusForbidden {
		t.Fatalf("pm deletes: %d %s", r.Status, r.Body)
	}
	b.Do("DELETE", base+"?confirm="+batch, nil).Expect(t, http.StatusAccepted)
}

// TestRetiredRoomSkipsChecks: a retired room's tasks get no lull or idle
// checks, and checks are never posted in it (0024).
func TestRetiredRoomSkipsChecks(t *testing.T) {
	e, brennan, _, team, tasks, pm, _ := workRoomSetup(t)
	ctx := context.Background()
	b := e.As(brennan)
	var wr workRoomOut
	pm.Do("POST", "/api/v1/teams/"+team.Slug+"/rooms", map[string]any{"name": "Batch", "members": []string{"elliot"},
		"tasks": []string{tasks[0].ID}}).Expect(t, http.StatusCreated).JSON(t, &wr)
	// Finish the lead's run; only the work room's task is waiting.
	e.Pool.Exec(ctx, `UPDATE agent_runs SET status = 'done', finished_at = now()`)
	for _, k := range tasks[1:] {
		b.Do("PATCH", "/api/v1/tasks/"+k.ID, map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	}
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"lull_minutes": 1, "idle_minutes": 1}).Expect(t, http.StatusOK)
	quiet := func() {
		e.Pool.Exec(ctx, `UPDATE messages SET created_at = created_at - interval '1 hour'`)
		e.Pool.Exec(ctx, `UPDATE agent_runs SET created_at = created_at - interval '1 hour', started_at = started_at - interval '1 hour', finished_at = finished_at - interval '1 hour'`)
		e.Pool.Exec(ctx, `UPDATE tasks SET claimed_at = claimed_at - interval '1 hour', status_note_at = status_note_at - interval '1 hour'`)
		e.Pool.Exec(ctx, `UPDATE teams SET lull_checked_at = NULL`)
	}
	quiet()
	lulls, err := e.Store.LullTeams(ctx, time.Now())
	if err != nil || len(lulls) != 1 {
		t.Fatalf("lull before retiring: %v %+v", err, lulls)
	}
	b.Do("POST", "/api/v1/rooms/"+wr.Room.Slug+"/retire", nil).Expect(t, http.StatusOK)
	quiet()
	if lulls, _ = e.Store.LullTeams(ctx, time.Now()); len(lulls) != 0 {
		t.Fatalf("lull check for a retired room's task: %+v", lulls)
	}
	// A claimed task in a retired room is not idle-checked either.
	b.Do("POST", "/api/v1/rooms/"+wr.Room.Slug+"/unretire", nil).Expect(t, http.StatusOK)
	e.Pool.Exec(ctx, `UPDATE tasks SET status = 'claimed', claimed_member_id = (SELECT id FROM members WHERE handle = 'elliot'), claimed_at = now() WHERE id = $1`, tasks[0].ID)
	quiet()
	idle, err := e.Store.IdleTeams(ctx, time.Now())
	if err != nil || len(idle) != 1 || len(idle[0].Rooms) == 0 {
		t.Fatalf("idle before retiring: %v %+v", err, idle)
	}
	b.Do("POST", "/api/v1/rooms/"+wr.Room.Slug+"/retire", nil).Expect(t, http.StatusOK)
	quiet()
	if idle, _ = e.Store.IdleTeams(ctx, time.Now()); len(idle) != 0 {
		t.Fatalf("idle check for a retired room's task: %+v", idle)
	}
}
