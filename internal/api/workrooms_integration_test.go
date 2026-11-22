package api_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type workRoomOut struct {
	Room    store.Room         `json:"room"`
	Members []store.RoomMember `json:"members"`
	Tasks   []store.Task       `json:"tasks"`
	Skipped []struct {
		Code string `json:"code"`
	} `json:"skipped"`
}

func threadReplies(t *testing.T, c *tu.Client, id string) []store.Message {
	t.Helper()
	var out struct {
		Replies []store.Message `json:"replies"`
	}
	c.Do("GET", "/api/v1/messages/"+id+"/thread", nil).Expect(t, http.StatusOK).JSON(t, &out)
	return out.Replies
}

// workRoomSetup: brennan owns team core (room #core, with blake), with his
// agents paige (the lead, allowed to create rooms) and elliot, blake's
// owner-only bob and anyone-can-wake rex, three tasks, and paige woken
// with a run token.
func workRoomSetup(t *testing.T) (e *tu.Env, brennan store.Member, core store.Room, team store.Team, tasks []store.Task, pm, runner *tu.Client) {
	t.Helper()
	e = tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	e.Member("casey")
	core = e.Room(brennan, "Core", blake)
	b, bl := e.As(brennan), e.As(blake)
	createAgent(t, b, map[string]any{"handle": "paige", "runtime": "claude", "role": "Team lead",
		"scopes": []string{"rooms:read", "rooms:create", "messages:write", "tasks:write"}})
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude", "role": "Coder"})
	createAgent(t, b, map[string]any{"handle": "solo", "runtime": "claude"})
	createAgent(t, bl, map[string]any{"handle": "bob", "runtime": "claude"})
	createAgent(t, bl, map[string]any{"handle": "rex", "runtime": "claude", "mention_policy": "room"})
	for _, h := range []string{"paige", "elliot"} {
		b.Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	for _, h := range []string{"bob", "rex"} {
		bl.Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	team = e.Team(brennan, core)
	e.GrantLead("paige")
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"lead": "paige"}).Expect(t, http.StatusOK)
	for _, title := range []string{"Fix the upload retry", "Add the empty state", "Write release notes"} {
		tasks = append(tasks, newTask(t, b, map[string]any{"room": core.Slug, "title": title}))
	}
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner = e.Bearer(rs)
	b.Post(core.Slug, "@paige please split the first two tasks into a work room")
	c := claim(t, runner)
	if c == nil || c.Run.Agent.Handle != "paige" {
		t.Fatalf("claim %+v", c)
	}
	return e, brennan, core, team, tasks, e.Bearer(c.Run.Token), runner
}

// The lead opens a work room for a batch of tasks, within the limits (0023).
func TestWorkRoom(t *testing.T) {
	e, brennan, core, team, tasks, pm, _ := workRoomSetup(t)
	b, bl := e.As(brennan), e.As(e.Member("blake"))
	path := "/api/v1/teams/" + team.Slug + "/rooms"
	ids := []string{tasks[0].ID, tasks[1].ID}

	// Only the team's owner or its lead.
	if r := bl.Do("POST", path, map[string]any{"name": "Batch", "tasks": ids}); r.Status != http.StatusForbidden || r.ErrCode() != "not_allowed" {
		t.Fatalf("blake: %d %s", r.Status, r.Body)
	}
	// Only the team's members, and only agents the lead could wake.
	for _, tc := range []struct {
		member string
		status int
		code   string
	}{
		{"casey", http.StatusBadRequest, "not_on_team"},
		{"solo", http.StatusBadRequest, "not_on_team"},
		{"bob", http.StatusForbidden, "forbidden"},
		{"nobody", http.StatusNotFound, "not_found"},
	} {
		r := pm.Do("POST", path, map[string]any{"name": "Batch", "members": []string{"elliot", tc.member}, "tasks": ids})
		if r.Status != tc.status || r.ErrCode() != tc.code {
			t.Fatalf("%s: %d %s", tc.member, r.Status, r.Body)
		}
	}
	// Another team's task is refused.
	other := e.Room(brennan, "Elsewhere")
	e.Team(brennan, other)
	stray := newTask(t, b, map[string]any{"room": other.Slug, "title": "Not core's"})
	if r := pm.Do("POST", path, map[string]any{"name": "Batch", "tasks": []string{stray.ID}}); r.Status != http.StatusBadRequest {
		t.Fatalf("stray task: %d %s", r.Status, r.Body)
	}
	// Nothing was created by the refusals.
	var rooms struct {
		Rooms []store.Room `json:"rooms"`
	}
	b.Do("GET", "/api/v1/rooms", nil).Expect(t, http.StatusOK).JSON(t, &rooms)
	if len(rooms.Rooms) != 2 {
		t.Fatalf("rooms after refusals: %+v", rooms.Rooms)
	}
	// The refusal of bob is audited for brennan (0020).
	var audit struct {
		Entries []struct {
			Action string `json:"action"`
			Target string `json:"target"`
		} `json:"entries"`
	}
	b.Do("GET", "/api/v1/audit", nil).Expect(t, http.StatusOK).JSON(t, &audit)
	refused := false
	for _, a := range audit.Entries {
		refused = refused || a.Action == "agent.refused" && strings.Contains(a.Target, "@bob")
	}
	if !refused {
		t.Fatalf("no agent.refused for bob in %+v", audit.Entries)
	}

	// Opened: linked to the team, owned by its owner, opened by the lead,
	// with the owner, the lead and the members asked for.
	var out workRoomOut
	pm.Do("POST", path, map[string]any{"name": "Upload batch", "topic": "Tasks 1 and 2", "members": []string{"@elliot", "rex", "blake"}, "tasks": ids}).
		Expect(t, http.StatusCreated).JSON(t, &out)
	wr := out.Room
	if wr.Team == nil || *wr.Team != team.Slug || wr.OwnerID != brennan.ID || wr.OpenedBy == nil || *wr.OpenedBy != "paige" || wr.Role != "member" {
		t.Fatalf("work room %+v", wr)
	}
	var hs []string
	for _, m := range out.Members {
		hs = append(hs, m.Handle)
	}
	slices.Sort(hs)
	if strings.Join(hs, " ") != "blake brennan elliot paige rex" {
		t.Fatalf("members %v", hs)
	}
	// The tasks are announced again in the work room; the old threads say
	// where they went.
	if len(out.Tasks) != 2 || len(out.Skipped) != 0 {
		t.Fatalf("moved %+v skipped %+v", out.Tasks, out.Skipped)
	}
	for i, k := range out.Tasks {
		if k.Room != wr.Slug || k.TeamID != team.ID || k.MessageID == tasks[i].MessageID {
			t.Fatalf("task %d %+v", i, k)
		}
		rs := threadReplies(t, b, tasks[i].MessageID)
		if len(rs) != 1 || !strings.Contains(rs[0].Body, "Moved to #"+wr.Slug) {
			t.Fatalf("old thread %+v", rs)
		}
	}
	// The room records the tasks it was opened for.
	var got struct {
		Room      store.Room `json:"room"`
		WorkTasks []string   `json:"work_tasks"`
	}
	b.Do("GET", "/api/v1/rooms/"+wr.Slug, nil).Expect(t, http.StatusOK).JSON(t, &got)
	if !slices.Equal(got.WorkTasks, ids) {
		t.Fatalf("work_tasks %v, want %v", got.WorkTasks, ids)
	}
	// The team's main room still lists them (the team's tasks), from the
	// work room; and the team lists the work room as one of its rooms.
	ts := listTasks(t, b, "?room="+core.Slug)
	n := 0
	for _, k := range ts {
		if k.Room == wr.Slug {
			n++
		}
	}
	if len(ts) != 3 || n != 2 {
		t.Fatalf("main room tasks %+v", ts)
	}
	var tm struct {
		Team store.Team `json:"team"`
	}
	b.Do("GET", "/api/v1/teams/"+team.Slug, nil).Expect(t, http.StatusOK).JSON(t, &tm)
	found := false
	for _, r := range tm.Team.Rooms {
		found = found || r.ID == wr.ID && r.OpenedBy != nil && *r.OpenedBy == "paige"
	}
	if !found {
		t.Fatalf("team rooms %+v", tm.Team.Rooms)
	}

	// Later, the lead moves another task in (PATCH with room alone); blake,
	// neither its creator nor the owner nor the lead, can't move it back.
	moved := moveTask(t, pm, tasks[2].ID, map[string]any{"room": wr.Slug}, http.StatusOK)
	if moved.Room != wr.Slug {
		t.Fatalf("moved %+v", moved)
	}
	b.Do("GET", "/api/v1/rooms/"+wr.Slug, nil).Expect(t, http.StatusOK).JSON(t, &got)
	if len(got.WorkTasks) != 3 {
		t.Fatalf("work_tasks after adding %v", got.WorkTasks)
	}
	if r := bl.Do("PATCH", "/api/v1/tasks/"+tasks[2].ID, map[string]any{"room": core.Slug}); r.Status != http.StatusForbidden || r.ErrCode() != "not_allowed" {
		t.Fatalf("blake moves: %d %s", r.Status, r.Body)
	}
	// Moving to the room it is in is a no-op.
	if again := moveTask(t, pm, tasks[2].ID, map[string]any{"room": wr.Slug}, http.StatusOK); again.MessageID != moved.MessageID {
		t.Fatalf("no-op move re-announced: %+v", again)
	}

	// The owner may open one too; the lead is always in it.
	b.Do("POST", path, map[string]any{"name": "Owner batch"}).Expect(t, http.StatusCreated).JSON(t, &out)
	hs = nil
	for _, m := range out.Members {
		hs = append(hs, m.Handle)
	}
	slices.Sort(hs)
	if strings.Join(hs, " ") != "brennan paige" || out.Room.Role != "owner" {
		t.Fatalf("owner's work room %+v members %v", out.Room, hs)
	}
}

// A status note set in a work room shows on the task from the team's other
// rooms, with who wrote it, and is recorded in the task's thread (0023).
func TestStatusNotes(t *testing.T) {
	e, brennan, core, team, tasks, pm, runner := workRoomSetup(t)
	b := e.As(brennan)
	var out workRoomOut
	pm.Do("POST", "/api/v1/teams/"+team.Slug+"/rooms", map[string]any{"name": "Batch", "members": []string{"elliot"}, "tasks": []string{tasks[0].ID}}).
		Expect(t, http.StatusCreated).JSON(t, &out)
	k := out.Tasks[0]
	// The lead hands it to elliot in its thread; elliot claims it and notes
	// where it stands.
	pm.Post(out.Room.Slug, "@elliot please claim and do this task", map[string]any{"thread_id": k.MessageID})
	c := claim(t, runner)
	if c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("elliot not woken: %+v", c)
	}
	el := e.Bearer(c.Run.Token)
	el.Do("POST", "/api/v1/tasks/"+k.ID+"/claim", nil).Expect(t, http.StatusOK)
	// Too long.
	el.Do("PATCH", "/api/v1/tasks/"+k.ID, map[string]any{"status_note": strings.Repeat("x", 501)}).Expect(t, http.StatusBadRequest)
	var res taskOut
	el.Do("PATCH", "/api/v1/tasks/"+k.ID, map[string]any{"status_note": "Done: retry loop.\n Next: tests."}).Expect(t, http.StatusOK).JSON(t, &res)
	if res.Task.StatusNote != "Done: retry loop. Next: tests." || res.Task.StatusNoteBy == nil || *res.Task.StatusNoteBy != "elliot" ||
		res.Task.StatusNoteAt == nil || res.Task.ClaimedAt == nil || res.Task.WorkingSince == nil {
		t.Fatalf("after note %+v", res.Task)
	}
	// Seen from the team's main room, where the task is not announced.
	var seen store.Task
	for _, x := range listTasks(t, b, "?room="+core.Slug) {
		if x.ID == k.ID {
			seen = x
		}
	}
	if seen.StatusNote != "Done: retry loop. Next: tests." || seen.Room != out.Room.Slug || seen.ClaimedBy == nil {
		t.Fatalf("from #%s: %+v", core.Slug, seen)
	}
	// Recorded in the thread as a notice: it wakes nobody.
	rs := threadReplies(t, b, k.MessageID)
	if last := rs[len(rs)-1]; last.Body != "**Status note:** Done: retry loop. Next: tests." || last.Author.Handle != "elliot" {
		t.Fatalf("thread %+v", rs)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("the note woke %s", c.Run.Agent.Handle)
	}
	// With a note and a status: one message; clearing the note.
	el.Do("PATCH", "/api/v1/tasks/"+k.ID, map[string]any{"status": "needs_review", "note": "Ready.", "status_note": "Waiting for review."}).Expect(t, http.StatusOK)
	rs = threadReplies(t, b, k.MessageID)
	if last := rs[len(rs)-1]; !strings.Contains(last.Body, "Status → **needs_review**") || !strings.Contains(last.Body, "**Status note:** Waiting for review.") {
		t.Fatalf("note and status %+v", last)
	}
	b.Do("PATCH", "/api/v1/tasks/"+k.ID, map[string]any{"status_note": ""}).Expect(t, http.StatusOK).JSON(t, &res)
	if res.Task.StatusNote != "" || res.Task.StatusNoteAt != nil || res.Task.StatusNoteBy != nil {
		t.Fatalf("cleared %+v", res.Task)
	}
}
