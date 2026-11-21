package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type teamOut struct {
	Team    store.Team         `json:"team"`
	Members []store.TeamMember `json:"members"`
}

func listTasks(t *testing.T, c *tu.Client, q string) []store.Task {
	t.Helper()
	var l struct {
		Tasks []store.Task `json:"tasks"`
	}
	c.Do("GET", "/api/v1/tasks"+q, nil).Expect(t, http.StatusOK).JSON(t, &l)
	return l.Tasks
}

func TestTeamCRUDAndMembership(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake, casey := e.Member("alex"), e.Member("blake"), e.Member("casey")
	a, b := e.As(alex), e.As(blake)

	var tm teamOut
	a.Do("POST", "/api/v1/teams", map[string]any{"name": "Firmware Crew"}).Expect(t, http.StatusCreated).JSON(t, &tm)
	if tm.Team.Slug != "firmware-crew" || tm.Team.Role != "owner" || tm.Team.MemberCount != 1 || len(tm.Team.Rooms) != 0 {
		t.Fatalf("team %+v", tm.Team)
	}
	a.Do("POST", "/api/v1/teams", map[string]any{"name": ""}).Expect(t, http.StatusBadRequest)
	// A second team with the same name gets its own slug.
	var tm2 teamOut
	a.Do("POST", "/api/v1/teams", map[string]any{"name": "Firmware Crew"}).Expect(t, http.StatusCreated).JSON(t, &tm2)
	if tm2.Team.Slug == tm.Team.Slug || !strings.HasPrefix(tm2.Team.Slug, "firmware-crew-") {
		t.Fatalf("second slug %q", tm2.Team.Slug)
	}

	path := "/api/v1/teams/" + tm.Team.Slug
	// Strangers see nothing.
	b.Do("GET", path, nil).Expect(t, http.StatusNotFound)
	b.Do("POST", path+"/members", map[string]string{"member": "blake"}).Expect(t, http.StatusNotFound)
	// The owner adds people; members cannot.
	a.Do("POST", path+"/members", map[string]string{"member": "blake"}).Expect(t, http.StatusOK)
	a.Do("POST", path+"/members", map[string]string{"member": "nobody"}).Expect(t, http.StatusNotFound)
	b.Do("POST", path+"/members", map[string]string{"member": "casey"}).Expect(t, http.StatusForbidden)
	// Members add their own agents, not others'.
	createAgent(t, b, map[string]any{"handle": "tyrell", "runtime": "claude"})
	createAgent(t, a, map[string]any{"handle": "elliot", "runtime": "claude"})
	b.Do("POST", path+"/members", map[string]string{"member": "tyrell"}).Expect(t, http.StatusOK)
	b.Do("POST", path+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusForbidden)

	var got teamOut
	b.Do("GET", path, nil).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Team.MemberCount != 3 || len(got.Members) != 3 || got.Members[0].Handle != "alex" || got.Members[0].Role != "owner" {
		t.Fatalf("members %+v", got.Members)
	}
	var mine struct {
		Teams []store.Team `json:"teams"`
	}
	b.Do("GET", "/api/v1/teams", nil).Expect(t, http.StatusOK).JSON(t, &mine)
	if len(mine.Teams) != 1 || mine.Teams[0].ID != tm.Team.ID || mine.Teams[0].Role != "member" {
		t.Fatalf("blake's teams %+v", mine.Teams)
	}

	// Only the owner renames or deletes.
	b.Do("PATCH", path, map[string]string{"name": "Mine now"}).Expect(t, http.StatusForbidden)
	a.Do("PATCH", path, map[string]string{"name": "Firmware"}).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Team.Name != "Firmware" || got.Team.Slug != tm.Team.Slug {
		t.Fatalf("renamed %+v", got.Team)
	}
	// Removing: the agent's owner takes it out, anyone may leave, the owner can't.
	b.Do("DELETE", path+"/members/tyrell", nil).Expect(t, http.StatusNoContent)
	b.Do("DELETE", path+"/members/alex", nil).Expect(t, http.StatusForbidden)
	a.Do("DELETE", path+"/members/alex", nil).Expect(t, http.StatusConflict)
	b.Do("DELETE", path+"/members/blake", nil).Expect(t, http.StatusNoContent)
	b.Do("GET", path, nil).Expect(t, http.StatusNotFound)
	_ = casey

	b.Do("DELETE", path+"?confirm="+tm.Team.Slug, nil).Expect(t, http.StatusNotFound)
	a.Do("DELETE", path, nil).Expect(t, http.StatusBadRequest)
	a.Do("DELETE", path+"?confirm="+tm.Team.Slug, nil).Expect(t, http.StatusNoContent)
	a.Do("GET", path, nil).Expect(t, http.StatusNotFound)
}

func TestTeamRoomLinking(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	a, b := e.As(alex), e.As(blake)
	rm := e.Room(alex, "General", blake)

	// A room with no team has no tasks.
	if rm.TeamID != nil || rm.Team != nil {
		t.Fatalf("new room linked: %+v", rm)
	}
	r := a.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "x"}).Expect(t, http.StatusBadRequest)
	if r.ErrCode() != "no_team" {
		t.Fatalf("unlinked room task: %s", r.Body)
	}
	if got := listTasks(t, a, "?room="+rm.Slug); len(got) != 0 {
		t.Fatalf("unlinked room tasks %+v", got)
	}

	// Creating a team from a room: the room owner only; members join, the room is linked.
	b.Do("POST", "/api/v1/teams", map[string]any{"room": rm.Slug}).Expect(t, http.StatusForbidden)
	var tm teamOut
	a.Do("POST", "/api/v1/teams", map[string]any{"room": rm.Slug}).Expect(t, http.StatusCreated).JSON(t, &tm)
	if tm.Team.Name != "General" || tm.Team.MemberCount != 2 || len(tm.Team.Rooms) != 1 || tm.Team.Rooms[0].ID != rm.ID {
		t.Fatalf("team from room %+v", tm.Team)
	}
	var room struct {
		Room store.Room `json:"room"`
	}
	b.Do("GET", "/api/v1/rooms/"+rm.Slug, nil).Expect(t, http.StatusOK).JSON(t, &room)
	if room.Room.TeamID == nil || *room.Room.TeamID != tm.Team.ID || room.Room.Team == nil || *room.Room.Team != tm.Team.Slug {
		t.Fatalf("room after linking %+v", room.Room)
	}
	// A room has at most one team.
	a.Do("POST", "/api/v1/teams", map[string]any{"room": rm.Slug}).Expect(t, http.StatusConflict)

	// Linking through PATCH: the room's owner, to a team they are on.
	var other teamOut
	b.Do("POST", "/api/v1/teams", map[string]any{"name": "Blake's"}).Expect(t, http.StatusCreated).JSON(t, &other)
	a.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"team": other.Team.Slug}).Expect(t, http.StatusNotFound)
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"team": other.Team.Slug}).Expect(t, http.StatusForbidden)
	b.Do("POST", "/api/v1/teams/"+other.Team.Slug+"/members", map[string]string{"member": "alex"}).Expect(t, http.StatusOK)
	a.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"team": other.Team.Slug}).Expect(t, http.StatusOK).JSON(t, &room)
	if room.Room.Team == nil || *room.Room.Team != other.Team.Slug {
		t.Fatalf("relinked %+v", room.Room)
	}
	// Unlinking.
	a.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"team": ""}).Expect(t, http.StatusOK).JSON(t, &room)
	if room.Room.TeamID != nil {
		t.Fatalf("unlinked %+v", room.Room)
	}
	// One team, two rooms.
	a.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"team": tm.Team.ID}).Expect(t, http.StatusOK)
	rm2 := e.Room(alex, "Second")
	a.Do("PATCH", "/api/v1/rooms/"+rm2.Slug, map[string]any{"team": tm.Team.Slug}).Expect(t, http.StatusOK)
	var got teamOut
	a.Do("GET", "/api/v1/teams/"+tm.Team.Slug, nil).Expect(t, http.StatusOK).JSON(t, &got)
	if len(got.Team.Rooms) != 2 {
		t.Fatalf("team rooms %+v", got.Team.Rooms)
	}
	// Deleting the team unlinks its rooms.
	a.Do("DELETE", "/api/v1/teams/"+tm.Team.Slug+"?confirm="+tm.Team.Slug, nil).Expect(t, http.StatusNoContent)
	a.Do("GET", "/api/v1/rooms/"+rm2.Slug, nil).Expect(t, http.StatusOK).JSON(t, &room)
	if room.Room.TeamID != nil {
		t.Fatalf("room still linked to a deleted team: %+v", room.Room)
	}
}

// TestTeamTaskVisibility: a task belongs to its team. Members see and act
// on it from any room linked to the team, or none; nobody else can, even
// people in the room it was announced in.
func TestTeamTaskVisibility(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake, casey, dana := e.Member("alex"), e.Member("blake"), e.Member("casey"), e.Member("dana")
	a, b, c, d := e.As(alex), e.As(blake), e.As(casey), e.As(dana)
	// General: alex, blake (team) and casey (room only). Ops: alex, dana.
	gen := e.Room(alex, "General", blake, casey)
	ops := e.Room(alex, "Ops", dana)
	var tm teamOut
	a.Do("POST", "/api/v1/teams", map[string]any{"name": "Core"}).Expect(t, http.StatusCreated).JSON(t, &tm)
	team := tm.Team.Slug
	a.Do("POST", "/api/v1/teams/"+team+"/members", map[string]string{"member": "blake"}).Expect(t, http.StatusOK)
	a.Do("POST", "/api/v1/teams/"+team+"/members", map[string]string{"member": "dana"}).Expect(t, http.StatusOK)
	for _, rm := range []store.Room{gen, ops} {
		a.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"team": team}).Expect(t, http.StatusOK)
	}

	// Created from a room: the room's team; with only a team: announced in
	// one of its rooms the creator is in (dana is only in ops).
	var t1, t2, t3 taskOut
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": gen.Slug, "title": "From general"}).Expect(t, http.StatusCreated).JSON(t, &t1)
	d.Do("POST", "/api/v1/tasks", map[string]any{"team": team, "title": "From the team"}).Expect(t, http.StatusCreated).JSON(t, &t2)
	if t1.Task.TeamID != tm.Team.ID || t1.Task.Team != team || t1.Task.Room != gen.Slug || t2.Task.Room != ops.Slug || t2.Task.Team != team {
		t.Fatalf("tasks %+v %+v", t1.Task, t2.Task)
	}
	a.Do("POST", "/api/v1/tasks", map[string]any{"team": team, "room": ops.Slug, "title": "Both"}).Expect(t, http.StatusCreated).JSON(t, &t3)
	if t3.Task.Room != ops.Slug {
		t.Fatalf("team+room task %+v", t3.Task)
	}
	var other teamOut
	a.Do("POST", "/api/v1/teams", map[string]any{"name": "Other"}).Expect(t, http.StatusCreated).JSON(t, &other)
	a.Do("POST", "/api/v1/tasks", map[string]any{"team": other.Team.Slug, "room": gen.Slug, "title": "x"}).Expect(t, http.StatusBadRequest)
	r := a.Do("POST", "/api/v1/tasks", map[string]any{"team": other.Team.Slug, "title": "x"}).Expect(t, http.StatusBadRequest)
	if r.ErrCode() != "no_room" {
		t.Fatalf("team without rooms: %s", r.Body)
	}
	a.Do("POST", "/api/v1/tasks", map[string]any{"title": "x"}).Expect(t, http.StatusBadRequest)

	// Casey is in general but not on the team.
	r = c.Do("POST", "/api/v1/tasks", map[string]any{"room": gen.Slug, "title": "x"}).Expect(t, http.StatusForbidden)
	if r.ErrCode() != "not_on_team" {
		t.Fatalf("non-member create: %s", r.Body)
	}
	c.Do("POST", "/api/v1/tasks", map[string]any{"team": team, "title": "x"}).Expect(t, http.StatusNotFound)
	if got := listTasks(t, c, ""); len(got) != 0 {
		t.Fatalf("non-member lists %+v", got)
	}
	if got := listTasks(t, c, "?room="+gen.Slug); len(got) != 0 {
		t.Fatalf("non-member lists the room's %+v", got)
	}
	c.Do("GET", "/api/v1/tasks?team="+team, nil).Expect(t, http.StatusNotFound)
	c.Do("GET", "/api/v1/tasks/"+t1.Task.ID, nil).Expect(t, http.StatusNotFound)
	c.Do("POST", "/api/v1/tasks/"+t1.Task.ID+"/claim", nil).Expect(t, http.StatusNotFound)
	c.Do("PATCH", "/api/v1/tasks/"+t1.Task.ID, map[string]any{"status": "done"}).Expect(t, http.StatusNotFound)

	// Members see every task of the team, from either room or none.
	for name, cl := range map[string]*tu.Client{"alex": a, "blake": b, "dana": d} {
		if got := listTasks(t, cl, ""); len(got) != 3 {
			t.Errorf("%s sees %d tasks", name, len(got))
		}
		if got := listTasks(t, cl, "?team="+team); len(got) != 3 {
			t.Errorf("%s sees %d team tasks", name, len(got))
		}
	}
	if got := listTasks(t, b, "?room="+gen.Slug); len(got) != 3 {
		t.Fatalf("blake via general: %d", len(got))
	}
	// Dana, not in general, works a task announced there; her note is not
	// posted in a room she is not in, but the status changes.
	var upd taskOut
	d.Do("POST", "/api/v1/tasks/"+t1.Task.ID+"/claim", nil).Expect(t, http.StatusOK)
	d.Do("PATCH", "/api/v1/tasks/"+t1.Task.ID, map[string]any{"status": "needs_review", "note": "done in ops"}).Expect(t, http.StatusOK).JSON(t, &upd)
	if upd.Task.Status != "needs_review" {
		t.Fatalf("dana's update %+v", upd.Task)
	}
	var th msgList
	a.Do("GET", "/api/v1/rooms/"+gen.Slug+"/messages?thread="+t1.Task.MessageID, nil).Expect(t, http.StatusOK).JSON(t, &th)
	if len(th.Messages) != 0 {
		t.Fatalf("a note was posted into a room its author is not in: %+v", th.Messages)
	}

	// Assignees must be on the team and in the announcing room.
	for _, as := range []string{"casey", "dana"} {
		a.Do("POST", "/api/v1/tasks", map[string]any{"room": gen.Slug, "title": "x", "assignee": as}).Expect(t, http.StatusBadRequest)
	}
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": ops.Slug, "title": "x", "assignee": "dana"}).Expect(t, http.StatusCreated)

	// Leaving the team hides its tasks.
	b.Do("DELETE", "/api/v1/teams/"+team+"/members/blake", nil).Expect(t, http.StatusNoContent)
	if got := listTasks(t, b, ""); len(got) != 0 {
		t.Fatalf("after leaving %+v", got)
	}
	b.Do("GET", "/api/v1/tasks/"+t1.Task.ID, nil).Expect(t, http.StatusNotFound)

	// Deleting the team deletes its tasks; the announcements stay.
	a.Do("DELETE", "/api/v1/teams/"+team+"?confirm="+team, nil).Expect(t, http.StatusNoContent)
	a.Do("GET", "/api/v1/tasks/"+t1.Task.ID, nil).Expect(t, http.StatusNotFound)
	a.Do("GET", "/api/v1/messages/"+t1.Task.MessageID, nil).Expect(t, http.StatusOK)
}

// TestTeamTasksKeyAllowlist: a key limited to some rooms sees only the
// tasks of teams linked to those rooms.
func TestTeamTasksKeyAllowlist(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	a := e.As(alex)
	alpha := e.TeamRoom(alex, "Alpha")
	beta := e.TeamRoom(alex, "Beta")
	var ta, tb taskOut
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": alpha.Slug, "title": "alpha"}).Expect(t, http.StatusCreated).JSON(t, &ta)
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": beta.Slug, "title": "beta"}).Expect(t, http.StatusCreated).JSON(t, &tb)
	_, sec := e.Key(alex, api.KeyRequest{Label: "alpha-only", Preset: "agent", RoomIDs: []string{alpha.ID}})
	k := e.Bearer(sec)
	if got := listTasks(t, k, ""); len(got) != 1 || got[0].ID != ta.Task.ID {
		t.Fatalf("allowlisted key sees %+v", got)
	}
	var teams struct {
		Teams []store.Team `json:"teams"`
	}
	k.Do("GET", "/api/v1/teams", nil).Expect(t, http.StatusOK).JSON(t, &teams)
	if len(teams.Teams) != 1 || teams.Teams[0].Slug != *alpha.Team {
		t.Fatalf("allowlisted key's teams %+v", teams.Teams)
	}
	k.Do("GET", "/api/v1/tasks/"+tb.Task.ID, nil).Expect(t, http.StatusNotFound)
	k.Do("GET", "/api/v1/tasks?team="+*beta.Team, nil).Expect(t, http.StatusNotFound)
	k.Do("POST", "/api/v1/tasks", map[string]any{"team": *beta.Team, "title": "x"}).Expect(t, http.StatusNotFound)
	k.Do("POST", "/api/v1/tasks", map[string]any{"team": *alpha.Team, "title": "ok"}).Expect(t, http.StatusCreated)
	k.Do("POST", "/api/v1/teams", map[string]any{"name": "x"}).Expect(t, http.StatusForbidden)
	// Managing teams needs teams:manage.
	_, ro := e.Key(alex, api.KeyRequest{Label: "agent", Preset: "agent"})
	e.Bearer(ro).Do("POST", "/api/v1/teams", map[string]any{"name": "x"}).Expect(t, http.StatusForbidden)
	_, mgr := e.Key(alex, api.KeyRequest{Label: "mgr", Scopes: []string{"rooms:read", "teams:manage"}})
	e.Bearer(mgr).Do("POST", "/api/v1/teams", map[string]any{"name": "Made by key"}).Expect(t, http.StatusCreated)
}
