package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type threadOut struct {
	Message store.Message   `json:"message"`
	Replies []store.Message `json:"replies"`
}

func thread(t *testing.T, c *tu.Client, id string) threadOut {
	t.Helper()
	var out threadOut
	c.Do("GET", "/api/v1/messages/"+id+"/thread", nil).Expect(t, http.StatusOK).JSON(t, &out)
	return out
}

func newTask(t *testing.T, c *tu.Client, body map[string]any) store.Task {
	t.Helper()
	var out taskOut
	c.Do("POST", "/api/v1/tasks", body).Expect(t, http.StatusCreated).JSON(t, &out)
	return out.Task
}

func moveTask(t *testing.T, c *tu.Client, id string, body map[string]any, want int) store.Task {
	t.Helper()
	var out taskOut
	r := c.Do("PATCH", "/api/v1/tasks/"+id, body).Expect(t, want)
	if want == http.StatusOK {
		r.JSON(t, &out)
	}
	return out.Task
}

// TestMoveTask (0021): who may move a task to another team, re-announcing
// it or keeping its room, clearing an assignee or claim that can't follow,
// the notices, events and audit entry.
func TestMoveTask(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake, casey, dana := e.Member("alex"), e.Member("blake"), e.Member("casey"), e.Member("dana")
	a, b, c, d := e.As(alex), e.As(blake), e.As(casey), e.As(dana)
	// Team alpha (room alpha): alex (owner), blake, casey.
	// Team beta (room beta): alex (owner), blake, dana.
	alpha := e.TeamRoom(alex, "Alpha", blake, casey)
	beta := e.TeamRoom(alex, "Beta", blake, dana)

	t1 := newTask(t, a, map[string]any{"room": alpha.Slug, "title": "Owner's task", "body": "Details.", "assignee": "casey"})
	t2 := newTask(t, c, map[string]any{"room": alpha.Slug, "title": "Casey's task"})
	t3 := newTask(t, b, map[string]any{"room": alpha.Slug, "title": "Blake's task", "assignee": "blake"})

	// Permission: on both teams and the source team's owner or the creator.
	r := c.Do("PATCH", "/api/v1/tasks/"+t2.ID, map[string]any{"team": *beta.Team}).Expect(t, http.StatusNotFound) // casey is not on beta
	_ = r
	d.Do("PATCH", "/api/v1/tasks/"+t1.ID, map[string]any{"team": *beta.Team}).Expect(t, http.StatusNotFound) // dana is not on alpha
	r = b.Do("PATCH", "/api/v1/tasks/"+t1.ID, map[string]any{"team": *beta.Team}).Expect(t, http.StatusForbidden)
	if r.ErrCode() != "not_allowed" {
		t.Fatalf("non-owner non-creator: %s", r.Body)
	}
	b.Do("PATCH", "/api/v1/tasks/"+t1.ID, map[string]any{"team": ""}).Expect(t, http.StatusBadRequest)
	// room alone moves a task within its team (0023): not for blake, and
	// never to another team's room.
	b.Do("PATCH", "/api/v1/tasks/"+t1.ID, map[string]any{"room": beta.Slug}).Expect(t, http.StatusForbidden)
	a.Do("PATCH", "/api/v1/tasks/"+t1.ID, map[string]any{"room": beta.Slug}).Expect(t, http.StatusBadRequest)
	// Nothing changed.
	if got := listTasks(t, a, "?team="+*beta.Team); len(got) != 0 {
		t.Fatalf("beta tasks after refusals %+v", got)
	}

	// The creator (not the owner) moves their own; blake is in beta, so the
	// assignee stays. Re-announced in beta: a new message, the old thread
	// gets a notice and stays.
	moved := moveTask(t, b, t3.ID, map[string]any{"team": *beta.Team}, http.StatusOK)
	if moved.TeamID != *beta.TeamID || moved.Room != beta.Slug || moved.MessageID == t3.MessageID || moved.Assignee == nil || *moved.Assignee != "blake" || moved.Status != "open" {
		t.Fatalf("moved %+v", moved)
	}
	ann := thread(t, a, moved.MessageID)
	if ann.Message.RoomID != beta.ID || !strings.Contains(ann.Message.Body, "**Task:** Blake's task") || !strings.Contains(ann.Message.Body, "Moved here from team **"+*alpha.Team+"**") ||
		!strings.Contains(ann.Message.Body, "/r/"+alpha.Slug+"/t/"+t3.MessageID) || ann.Message.Task == nil || ann.Message.Task.ID != t3.ID {
		t.Fatalf("new announcement %+v", ann.Message)
	}
	old := thread(t, a, t3.MessageID)
	if old.Message.Task != nil || len(old.Replies) != 1 || !strings.Contains(old.Replies[0].Body, "Moved to team "+*beta.Team) ||
		!strings.Contains(old.Replies[0].Body, "/r/"+beta.Slug+"/t/"+moved.MessageID) || old.Replies[0].Author.Handle != "blake" {
		t.Fatalf("old thread %+v", old)
	}
	// Now only beta lists it; dana (beta only) sees it, casey (alpha only) does not.
	d.Do("GET", "/api/v1/tasks/"+t3.ID, nil).Expect(t, http.StatusOK)
	c.Do("GET", "/api/v1/tasks/"+t3.ID, nil).Expect(t, http.StatusNotFound)
	// Moving it to the team it is on changes nothing.
	same := moveTask(t, b, t3.ID, map[string]any{"team": *beta.Team}, http.StatusOK)
	if same.MessageID != moved.MessageID || same.TeamID != moved.TeamID {
		t.Fatalf("same-team move %+v", same)
	}

	// The owner moves a task assigned to casey, who is not on beta: the
	// assignee is cleared and the old thread says so. Status and a note
	// may come with the move.
	m1 := moveTask(t, a, t1.ID, map[string]any{"team": *beta.Team, "room": beta.Slug, "status": "blocked", "note": "Waiting on beta."}, http.StatusOK)
	if m1.Assignee != nil || m1.Status != "blocked" || m1.Room != beta.Slug {
		t.Fatalf("owner's move %+v", m1)
	}
	old = thread(t, a, t1.MessageID)
	if len(old.Replies) != 1 || !strings.Contains(old.Replies[0].Body, "Its assignee @casey was cleared") {
		t.Fatalf("old thread of t1 %+v", old.Replies)
	}
	if nt := thread(t, a, m1.MessageID); len(nt.Replies) != 1 || !strings.Contains(nt.Replies[0].Body, "Waiting on beta.") {
		t.Fatalf("note in the new thread %+v", nt.Replies)
	}

	// Claims: casey's claim is cleared (casey is not on beta) and the task
	// is open again; blake's stays. Review rounds are kept.
	t4 := newTask(t, a, map[string]any{"room": alpha.Slug, "title": "Claimed by casey"})
	c.Do("POST", "/api/v1/tasks/"+t4.ID+"/claim", nil).Expect(t, http.StatusOK)
	t5 := newTask(t, a, map[string]any{"room": alpha.Slug, "title": "Claimed by blake"})
	b.Do("POST", "/api/v1/tasks/"+t5.ID+"/claim", nil).Expect(t, http.StatusOK)
	b.Do("PATCH", "/api/v1/tasks/"+t5.ID, map[string]any{"status": "needs_review"}).Expect(t, http.StatusOK)
	a.Do("PATCH", "/api/v1/tasks/"+t5.ID, map[string]any{"status": "open"}).Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/tasks/"+t5.ID+"/claim", nil).Expect(t, http.StatusOK)
	m4 := moveTask(t, a, t4.ID, map[string]any{"team": *beta.Team}, http.StatusOK)
	if m4.ClaimedBy != nil || m4.Status != "open" {
		t.Fatalf("casey's claim after the move %+v", m4)
	}
	if old := thread(t, a, t4.MessageID); len(old.Replies) != 1 || !strings.Contains(old.Replies[0].Body, "@casey's claim was cleared") || !strings.Contains(old.Replies[0].Body, "open again") {
		t.Fatalf("t4 notice %+v", old.Replies)
	}
	m5 := moveTask(t, a, t5.ID, map[string]any{"team": *beta.Team}, http.StatusOK)
	if m5.ClaimedBy == nil || *m5.ClaimedBy != "blake" || m5.Status != "claimed" {
		t.Fatalf("blake's claim after the move %+v", m5)
	}
	var rounds int
	if err := e.Pool.QueryRow(context.Background(), `SELECT review_rounds FROM tasks WHERE id = $1`, t5.ID).Scan(&rounds); err != nil || rounds != 1 {
		t.Fatalf("review rounds %d %v", rounds, err)
	}

	// Keeping the room: a room linked to the destination team keeps the
	// task's announcement; one notice in its thread.
	gamma := e.Room(alex, "Gamma", blake)
	a.Do("PATCH", "/api/v1/rooms/"+gamma.Slug, map[string]any{"team": *alpha.Team}).Expect(t, http.StatusOK)
	t6 := newTask(t, a, map[string]any{"room": gamma.Slug, "title": "Stays in gamma", "assignee": "blake"})
	a.Do("PATCH", "/api/v1/rooms/"+gamma.Slug, map[string]any{"team": *beta.Team}).Expect(t, http.StatusOK)
	m6 := moveTask(t, a, t6.ID, map[string]any{"team": *beta.Team, "room": beta.Slug}, http.StatusOK)
	if m6.MessageID != t6.MessageID || m6.Room != gamma.Slug || m6.TeamID != *beta.TeamID || m6.Assignee == nil {
		t.Fatalf("kept room %+v", m6)
	}
	if th := thread(t, a, t6.MessageID); th.Message.Task == nil || len(th.Replies) != 1 ||
		!strings.Contains(th.Replies[0].Body, "Moved from team "+*alpha.Team+" to team "+*beta.Team) {
		t.Fatalf("kept-room thread %+v", th)
	}

	// no_room: the destination team has no room the caller is in.
	solo := e.Room(blake, "Solo")
	var lone teamOut
	b.Do("POST", "/api/v1/teams", map[string]any{"room": solo.Slug}).Expect(t, http.StatusCreated).JSON(t, &lone)
	b.Do("POST", "/api/v1/teams/"+lone.Team.Slug+"/members", map[string]string{"member": "alex"}).Expect(t, http.StatusOK)
	t7 := newTask(t, a, map[string]any{"room": alpha.Slug, "title": "Nowhere to go"})
	r = a.Do("PATCH", "/api/v1/tasks/"+t7.ID, map[string]any{"team": lone.Team.Slug}).Expect(t, http.StatusBadRequest)
	if r.ErrCode() != "no_room" {
		t.Fatalf("no room: %s", r.Body)
	}
	// A room not linked to the destination is refused.
	a.Do("PATCH", "/api/v1/tasks/"+t7.ID, map[string]any{"team": *beta.Team, "room": alpha.Slug}).Expect(t, http.StatusBadRequest)

	// Records: task.updated in the old and the new room, and an audit entry.
	var oldRoomEv, newRoomEv int
	if err := e.Pool.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE room_id = $2), count(*) FILTER (WHERE room_id = $3)
		FROM events WHERE type = 'task.updated' AND data->>'id' = $1 AND data->>'team_id' = $4`, t3.ID, alpha.ID, beta.ID, *beta.TeamID).Scan(&oldRoomEv, &newRoomEv); err != nil {
		t.Fatal(err)
	}
	if oldRoomEv != 1 || newRoomEv != 1 {
		t.Fatalf("task.updated events: old room %d, new room %d", oldRoomEv, newRoomEv)
	}
	var audits int
	if err := e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = 'task.move' AND target LIKE $1 || '%'`, t3.ID).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audit entries %d %v", audits, err)
	}
}

// TestMoveTaskAsAgent: an agent follows the same rule with its own team
// memberships: it moves tasks it created, to teams it is on, announcing
// them in rooms it is in.
func TestMoveTaskAsAgent(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	a := e.As(alex)
	alpha := e.TeamRoom(alex, "Alpha")
	beta := e.TeamRoom(alex, "Beta")
	createAgent(t, a, map[string]any{"handle": "elliot", "runtime": "claude"})
	a.Do("POST", "/api/v1/rooms/"+alpha.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	a.Do("POST", "/api/v1/teams/"+*alpha.Team+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	_, rs := e.Key(alex, api.KeyRequest{Label: "mac", Preset: "runner"})
	a.Post(alpha.Slug, "@elliot sort out the tasks")
	cl := claim(t, e.Bearer(rs))
	if cl == nil {
		t.Fatal("no run")
	}
	tok := e.Bearer(cl.Run.Token)

	mine := newTask(t, tok, map[string]any{"room": alpha.Slug, "title": "Elliot's task"})
	owners := newTask(t, a, map[string]any{"room": alpha.Slug, "title": "Alex's task"})
	// Not on beta: as for a person, the team is not found.
	tok.Do("PATCH", "/api/v1/tasks/"+mine.ID, map[string]any{"team": *beta.Team}).Expect(t, http.StatusNotFound)
	a.Do("POST", "/api/v1/teams/"+*beta.Team+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	// On beta but in none of its rooms: nowhere to announce it.
	if r := tok.Do("PATCH", "/api/v1/tasks/"+mine.ID, map[string]any{"team": *beta.Team}).Expect(t, http.StatusBadRequest); r.ErrCode() != "no_room" {
		t.Fatalf("agent no_room: %s", r.Body)
	}
	a.Do("POST", "/api/v1/rooms/"+beta.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	// Its owner owns alpha, but the agent does not: only its own task moves.
	if r := tok.Do("PATCH", "/api/v1/tasks/"+owners.ID, map[string]any{"team": *beta.Team}).Expect(t, http.StatusForbidden); r.ErrCode() != "not_allowed" {
		t.Fatalf("agent moving its owner's task: %s", r.Body)
	}
	got := moveTask(t, tok, mine.ID, map[string]any{"team": *beta.Team}, http.StatusOK)
	if got.TeamID != *beta.TeamID || got.Room != beta.Slug {
		t.Fatalf("agent's move %+v", got)
	}
	// Bulk: only what it may move moves.
	newTask(t, tok, map[string]any{"room": alpha.Slug, "title": "Another of Elliot's"})
	var bulk struct {
		Moved   []store.Task `json:"moved"`
		Skipped []struct {
			Task store.Task `json:"task"`
			Code string     `json:"code"`
		} `json:"skipped"`
	}
	tok.Do("POST", "/api/v1/tasks/move", map[string]any{"from": *alpha.Team, "team": *beta.Team}).Expect(t, http.StatusOK).JSON(t, &bulk)
	if len(bulk.Moved) != 1 || bulk.Moved[0].Title != "Another of Elliot's" || len(bulk.Skipped) != 1 || bulk.Skipped[0].Task.ID != owners.ID || bulk.Skipped[0].Code != "not_allowed" {
		t.Fatalf("agent bulk %+v", bulk)
	}
}

// TestMoveTasksBulk: moving every task, or those with one status, from one
// team to another; with the empty team deleted, the two are merged.
func TestMoveTasksBulk(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	a, b := e.As(alex), e.As(blake)
	alpha := e.TeamRoom(alex, "Alpha", blake)
	beta := e.TeamRoom(alex, "Beta", blake)
	var ids []string
	for _, title := range []string{"One", "Two", "Three"} {
		ids = append(ids, newTask(t, a, map[string]any{"room": alpha.Slug, "title": title}).ID)
	}
	byBlake := newTask(t, b, map[string]any{"room": alpha.Slug, "title": "Blake's"})
	a.Do("PATCH", "/api/v1/tasks/"+ids[0], map[string]any{"status": "done"}).Expect(t, http.StatusOK)

	type bulkOut struct {
		Moved   []store.Task `json:"moved"`
		Skipped []struct {
			Task    store.Task `json:"task"`
			Code    string     `json:"code"`
			Message string     `json:"message"`
		} `json:"skipped"`
	}
	a.Do("POST", "/api/v1/tasks/move", map[string]any{"from": *alpha.Team}).Expect(t, http.StatusBadRequest)
	a.Do("POST", "/api/v1/tasks/move", map[string]any{"from": *alpha.Team, "team": *alpha.Team}).Expect(t, http.StatusBadRequest)
	a.Do("POST", "/api/v1/tasks/move", map[string]any{"from": *alpha.Team, "team": *beta.Team, "status": "bogus"}).Expect(t, http.StatusBadRequest)
	e.As(e.Member("casey")).Do("POST", "/api/v1/tasks/move", map[string]any{"from": *alpha.Team, "team": *beta.Team}).Expect(t, http.StatusNotFound)

	// A member who is not the owner moves only the tasks they created.
	var out bulkOut
	b.Do("POST", "/api/v1/tasks/move", map[string]any{"from": *alpha.Team, "team": *beta.Team, "status": "open"}).Expect(t, http.StatusOK).JSON(t, &out)
	if len(out.Moved) != 1 || out.Moved[0].ID != byBlake.ID || len(out.Skipped) != 2 || out.Skipped[0].Code != "not_allowed" {
		t.Fatalf("blake's bulk move %+v", out)
	}
	// One status: the open ones; the done one stays.
	out = bulkOut{}
	a.Do("POST", "/api/v1/tasks/move", map[string]any{"from": *alpha.Team, "team": *beta.Team, "status": "open"}).Expect(t, http.StatusOK).JSON(t, &out)
	if len(out.Moved) != 2 || len(out.Skipped) != 0 || out.Moved[0].Title != "Two" || out.Moved[1].Title != "Three" {
		t.Fatalf("open tasks moved %+v", out)
	}
	if got := listTasks(t, a, "?team="+*alpha.Team); len(got) != 1 || got[0].ID != ids[0] {
		t.Fatalf("alpha after moving open tasks %+v", got)
	}
	// All the rest, then delete the empty team: merged.
	out = bulkOut{}
	a.Do("POST", "/api/v1/tasks/move", map[string]any{"from": *alpha.Team, "team": *beta.Team}).Expect(t, http.StatusOK).JSON(t, &out)
	if len(out.Moved) != 1 || out.Moved[0].Status != "done" {
		t.Fatalf("rest moved %+v", out)
	}
	a.Do("DELETE", "/api/v1/teams/"+*alpha.Team+"?confirm="+*alpha.Team, nil).Expect(t, http.StatusNoContent)
	got := listTasks(t, a, "?team="+*beta.Team)
	if len(got) != 4 {
		t.Fatalf("beta after merging %+v", got)
	}
	for _, tk := range got {
		if tk.Room != beta.Slug {
			t.Fatalf("task not announced in beta %+v", tk)
		}
	}
	// The old announcements are history in alpha, each with a notice.
	var msgs struct {
		Messages []store.Message `json:"messages"`
	}
	a.Do("GET", "/api/v1/rooms/"+alpha.Slug+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &msgs)
	if len(msgs.Messages) != 4 {
		t.Fatalf("alpha messages %d", len(msgs.Messages))
	}
	for _, m := range msgs.Messages {
		if m.Task != nil || m.ReplyCount != 1 {
			t.Fatalf("old announcement %+v", m)
		}
	}
}
