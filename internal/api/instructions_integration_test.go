package api_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// testClock is a clock a test moves.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func useClock(e *tu.Env) *testClock {
	c := &testClock{t: time.Now().Truncate(time.Second)}
	e.API.SetNow(c.Now)
	return c
}

type instructionOut struct {
	Instruction *store.TeamInstruction  `json:"instruction"`
	History     []store.TeamInstruction `json:"history"`
	Instructors []string                `json:"instructors"`
	CanSet      bool                    `json:"can_set"`
	TimeZone    string                  `json:"time_zone"`
	Now         string                  `json:"now"`
}

func getInstruction(t *testing.T, c *tu.Client, team string) instructionOut {
	t.Helper()
	var out instructionOut
	c.Do("GET", "/api/v1/teams/"+team+"/instruction", nil).Expect(t, http.StatusOK).JSON(t, &out)
	return out
}

// agentToken mentions handle in the room, claims its run and returns a
// client with the run's token (valid until the run is finished).
func (x *assignEnv) agentToken(t *testing.T, handle string) (*tu.Client, string) {
	t.Helper()
	x.b.Post(x.room.Slug, "@"+handle+" ping")
	c := x.claimRun(t)
	if c == nil || c.Run.Agent.Handle != handle {
		t.Fatalf("want a run for @%s, got %+v", handle, c)
	}
	return x.e.Bearer(c.taskClaim.Run.Token), c.taskClaim.Run.ID
}

// Who may set a team's instruction (0048): the owner and the people they
// allow; the lead; another agent only with teams:instruct from its owner
// (never by default); a person's key with teams:instruct or teams:manage.
// Someone not on the team doesn't see it.
func TestTeamInstructionPermissions(t *testing.T) {
	x := newAssignEnv(t, nil)
	e, b := x.e, x.b
	vera, olga := e.Member("vera"), e.Member("olga")
	path := "/api/v1/teams/" + x.team.Slug + "/instruction"
	set := map[string]any{"text": "Wrap up by 19:00, we're deploying."}

	// The owner.
	b.Do("PUT", path, set).Expect(t, http.StatusOK)
	if out := getInstruction(t, b, x.team.Slug); out.Instruction == nil || !out.CanSet || out.Instruction.SetBy == nil || *out.Instruction.SetBy != "brennan" {
		t.Fatalf("owner: %+v", out)
	}
	// Another person on the team, until the owner allows them.
	b.Do("POST", "/api/v1/teams/"+x.team.Slug+"/members", map[string]string{"member": "vera"}).Expect(t, http.StatusOK)
	v := e.As(vera)
	if r := v.Do("PUT", path, set); r.Status != http.StatusForbidden {
		t.Fatalf("member not allowed: %d", r.Status)
	}
	v.Do("DELETE", path, nil).Expect(t, http.StatusForbidden)
	if out := getInstruction(t, v, x.team.Slug); out.CanSet || out.Instruction == nil {
		t.Fatalf("member sees %+v", out)
	}
	v.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"instructors": map[string]bool{"vera": true}}).Expect(t, http.StatusForbidden)
	b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"instructors": map[string]bool{"paige": true}}).Expect(t, http.StatusBadRequest)
	b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"instructors": map[string]bool{"olga": true}}).Expect(t, http.StatusBadRequest)
	b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"instructors": map[string]bool{"@vera": true}}).Expect(t, http.StatusOK)
	v.Do("PUT", path, set).Expect(t, http.StatusOK)
	if out := getInstruction(t, b, x.team.Slug); len(out.Instructors) != 1 || out.Instructors[0] != "vera" || *out.Instruction.SetBy != "vera" {
		t.Fatalf("instructors %+v", out)
	}
	// Another team's member: not found.
	e.As(olga).Do("GET", path, nil).Expect(t, http.StatusNotFound)
	e.As(olga).Do("PUT", path, set).Expect(t, http.StatusNotFound)

	// A person's key: needs teams:instruct (or teams:manage).
	_, plain := e.AgentKey(e.Member("brennan"), "plain")
	if r := e.Bearer(plain).Do("PUT", path, set); r.Status != http.StatusForbidden || !strings.Contains(r.Map(t)["error"].(map[string]any)["message"].(string), "teams:instruct") {
		t.Fatalf("plain key: %d", r.Status)
	}
	_, scoped := e.Key(e.Member("brennan"), api.KeyRequest{Label: "instruct", Scopes: []string{"rooms:read", "teams:instruct"}})
	e.Bearer(scoped).Do("PUT", path, set).Expect(t, http.StatusOK)

	// Agents: not by default; the lead can; another with teams:instruct can.
	for _, s := range authz.DefaultAgentScopes {
		if s == authz.TeamsInstruct {
			t.Fatal("teams:instruct is a default agent scope")
		}
	}
	elliot, elliotRun := x.agentToken(t, "elliot")
	if r := elliot.Do("PUT", path, set); r.Status != http.StatusForbidden {
		t.Fatalf("agent without the scope: %d", r.Status)
	}
	x.runner.Do("POST", "/api/v1/runner/runs/"+elliotRun+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	e.GrantLead("paige")
	b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"lead": "paige"}).Expect(t, http.StatusOK)
	paige, paigeRun := x.agentToken(t, "paige")
	paige.Do("PUT", path, set).Expect(t, http.StatusOK)
	paige.Do("DELETE", path, nil).Expect(t, http.StatusNoContent)
	x.runner.Do("POST", "/api/v1/runner/runs/"+paigeRun+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	scopes := []string{}
	for _, s := range authz.DefaultAgentScopes {
		scopes = append(scopes, string(s))
	}
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"scopes": append(scopes, "teams:instruct")}).Expect(t, http.StatusOK)
	elliot, _ = x.agentToken(t, "elliot")
	elliot.Do("PUT", path, set).Expect(t, http.StatusOK)

	var n int
	if err := e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action LIKE 'team.instruction.%'`).Scan(&n); err != nil || n != 6 {
		t.Fatalf("audited %d (%v), want 6", n, err)
	}
}

// Setting, replacing, clearing and expiry, by an injectable clock; the
// notices in the team's rooms wake nobody; the team JSON carries it.
func TestTeamInstructionLifecycle(t *testing.T) {
	x := newAssignEnv(t, nil)
	e, b := x.e, x.b
	clock := useClock(e)
	path := "/api/v1/teams/" + x.team.Slug + "/instruction"

	// Bad input.
	b.Do("PUT", path, map[string]any{"text": "  "}).Expect(t, http.StatusBadRequest)
	b.Do("PUT", path, map[string]any{"text": strings.Repeat("x", 1001)}).Expect(t, http.StatusBadRequest)
	b.Do("PUT", path, map[string]any{"text": "ok‮evil"}).Expect(t, http.StatusBadRequest)
	b.Do("PUT", path, map[string]any{"text": "ok", "expires_at": clock.Now().Add(-time.Minute)}).Expect(t, http.StatusBadRequest)
	b.Do("PUT", path, map[string]any{"text": "ok", "expires_at": clock.Now().Add(time.Hour), "pause_new_work_at": clock.Now().Add(2 * time.Hour)}).Expect(t, http.StatusBadRequest)
	b.Do("DELETE", path, nil).Expect(t, http.StatusNotFound)

	// Set: the text mentions agents, but setting it wakes nobody, and
	// nothing is posted in the team's rooms (0082).
	first := "@paige @elliot finish your current step and post a status note by 19:00."
	quiet := len(roomMessages(t, b, x.room.Slug))
	b.Do("PUT", path, map[string]any{"text": first, "expires_at": clock.Now().Add(time.Hour)}).Expect(t, http.StatusOK)
	x.noRun(t, "setting the instruction")
	if n := len(roomMessages(t, b, x.room.Slug)); n != quiet {
		t.Fatalf("setting posted %d messages in the room", n-quiet)
	}
	var tm struct {
		Team store.Team `json:"team"`
	}
	b.Do("GET", "/api/v1/teams/"+x.team.Slug, nil).Expect(t, http.StatusOK).JSON(t, &tm)
	if tm.Team.Instruction == nil || tm.Team.Instruction.Text != first {
		t.Fatalf("team JSON %+v", tm.Team.Instruction)
	}

	// Replace: the first is history.
	clock.Add(time.Minute)
	b.Do("PUT", path, map[string]any{"text": "Second instruction."}).Expect(t, http.StatusOK)
	out := getInstruction(t, b, x.team.Slug)
	if out.Instruction == nil || out.Instruction.Text != "Second instruction." || out.Instruction.ExpiresAt != nil ||
		len(out.History) != 1 || out.History[0].Text != first || out.History[0].ClearedWhy != "replaced" {
		t.Fatalf("after replacing: %+v", out)
	}
	// Clear.
	b.Do("DELETE", path, nil).Expect(t, http.StatusNoContent)
	out = getInstruction(t, b, x.team.Slug)
	if out.Instruction != nil || len(out.History) != 2 || out.History[0].ClearedWhy != "cleared" || out.History[0].ClearedBy == nil {
		t.Fatalf("after clearing: %+v", out)
	}
	if n := len(roomMessages(t, b, x.room.Slug)); n != quiet {
		t.Fatalf("replacing or clearing posted %d messages in the room", n-quiet)
	}

	// Expiry: out of force by the clock at once, cleared by the sweep,
	// quietly.
	b.Do("PUT", path, map[string]any{"text": "Short-lived.", "expires_at": clock.Now().Add(30 * time.Minute)}).Expect(t, http.StatusOK)
	clock.Add(20 * time.Minute)
	e.API.ExpireTeamInstructions(context.Background())
	if out := getInstruction(t, b, x.team.Slug); out.Instruction == nil {
		t.Fatal("expired too early")
	}
	clock.Add(20 * time.Minute)
	if out := getInstruction(t, b, x.team.Slug); out.Instruction != nil {
		t.Fatalf("past its expiry: %+v", out.Instruction)
	}
	before := len(roomMessages(t, b, x.room.Slug))
	e.API.ExpireTeamInstructions(context.Background())
	e.API.ExpireTeamInstructions(context.Background())
	if n := len(roomMessages(t, b, x.room.Slug)); n != before {
		t.Fatalf("expiry posted %d messages in the room", n-before)
	}
	out = getInstruction(t, b, x.team.Slug)
	if out.Instruction != nil || len(out.History) != 3 || out.History[0].ClearedWhy != "expired" {
		t.Fatalf("after expiry: %+v", out)
	}
	x.noRun(t, "the notices")
}

func roomMessages(t *testing.T, c *tu.Client, room string) []store.Message {
	t.Helper()
	var out struct {
		Messages []store.Message `json:"messages"`
	}
	c.Do("GET", "/api/v1/rooms/"+room+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &out)
	return out.Messages
}

// instructionClaim is what a run's claim says about the team instruction.
type instructionClaim struct {
	Run struct {
		ID    string `json:"id"`
		Agent struct {
			Handle string `json:"handle"`
		} `json:"agent"`
		TaskID          *string `json:"task_id"`
		TeamInstruction *struct {
			Team       string `json:"team"`
			Text       string `json:"text"`
			SetBy      string `json:"set_by"`
			Paused     bool   `json:"paused"`
			TimeZone   string `json:"time_zone"`
			Now        string `json:"now"`
			SetAtLocal string `json:"set_at_local"`
			PauseLocal string `json:"pause_local"`
		} `json:"team_instruction"`
		Context []store.Message `json:"context"`
		Reason  string          `json:"reason"`
	} `json:"run"`
}

// Every run on the team's tasks, and in its rooms, gets the instruction,
// with the time in the team's time zone; System 1's context selection
// can't drop it, since it is not a message.
func TestTeamInstructionInRuns(t *testing.T) {
	dropAll := func(_ context.Context, _ store.Message, before []store.Message, _ bool) ([]bool, error) {
		return make([]bool, len(before)), nil
	}
	e := tu.NewEnv(t, tu.Options{SelectContext: dropAll})
	brennan := e.Member("brennan")
	core := e.Room(brennan, "Core")
	b := e.As(brennan)
	for _, h := range []string{"elliot", "paige"} {
		createAgent(t, b, map[string]any{"handle": h, "runtime": "claude"})
		b.Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	team := e.Team(brennan, core)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}}).Expect(t, http.StatusOK)
	b.Do("PATCH", "/api/v1/me/notifications", map[string]any{"timezone": "America/Los_Angeles"}).Expect(t, http.StatusOK)
	clock := useClock(e)
	text := "Finish or pause your current step and post a status note by 19:00 PT; claim no new tasks after that."
	b.Do("PUT", "/api/v1/teams/"+team.Slug+"/instruction", map[string]any{"text": text, "pause_new_work_at": clock.Now().Add(3 * time.Hour)}).Expect(t, http.StatusOK)
	claimOne := func() instructionClaim {
		t.Helper()
		var c instructionClaim
		runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c)
		runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
		return c
	}
	check := func(what string, c instructionClaim) {
		t.Helper()
		in := c.Run.TeamInstruction
		if in == nil || in.Text != text || in.SetBy != "@brennan" || in.Team != team.Slug || in.Paused || in.TimeZone != "America/Los_Angeles" ||
			in.PauseLocal == "" || !(strings.Contains(in.Now, "PST") || strings.Contains(in.Now, "PDT")) {
			t.Fatalf("%s: instruction %+v", what, in)
		}
		loc, _ := time.LoadLocation("America/Los_Angeles")
		if want := clock.Now().In(loc).Format("Mon 2 Jan 2006 15:04 MST"); in.Now != want {
			t.Fatalf("%s: now %q, want %q", what, in.Now, want)
		}
	}
	// A run in the room (not a task's), with everything else dropped by
	// the selection.
	b.Post(core.Slug, "Some chatter")
	b.Post(core.Slug, "@paige what's next?")
	c := claimOne()
	if c.Run.Agent.Handle != "paige" || c.Run.TaskID != nil || len(c.Run.Context) != 1 {
		t.Fatalf("room run %+v", c.Run)
	}
	check("room run", c)
	// A task run.
	newTask(t, b, map[string]any{"room": core.Slug, "title": "Fix the login bug", "assignee": "@elliot"})
	c = claimOne()
	if c.Run.Agent.Handle != "elliot" || c.Run.TaskID == nil {
		t.Fatalf("task run %+v", c.Run)
	}
	check("task run", c)
	// It ended with the task left open: the resting rule (0154) wakes
	// elliot once more, with the instruction too; ending again blocks it.
	c = claimOne()
	if c.Run.Agent.Handle != "elliot" || c.Run.Reason != "continue" || c.Run.TaskID == nil {
		t.Fatalf("continue run %+v", c.Run)
	}
	check("continue run", c)
	// A room of no team: none.
	other := e.Room(brennan, "Elsewhere")
	b.Do("POST", "/api/v1/rooms/"+other.Slug+"/members", map[string]string{"member": "paige"}).Expect(t, http.StatusOK)
	b.Post(other.Slug, "@paige hello")
	c = claimOne()
	if c.Run.Agent.Handle != "paige" || c.Run.TeamInstruction != nil {
		t.Fatalf("a room of no team: %+v", c.Run.TeamInstruction)
	}
}

// The pause (0048): after its time, new task wakes are held and new claims
// refused, while runs in progress finish their work; the pipeline's next
// step waits; the activity page shows what is held; lifting the pause
// takes it all up.
func TestTeamPauseHoldsNewWork(t *testing.T) {
	x := newPipeEnv(t)
	clock := useClock(x.e)
	ipath := "/api/v1/teams/" + x.team.Slug + "/instruction"

	// Elliot is working a task before the pause.
	a := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Fix the login bug", "assignee": "@elliot"})
	elliot, _ := x.agentRun(t, "elliot", a)
	elliot.Do("POST", "/api/v1/tasks/"+a.ID+"/claim", nil).Expect(t, http.StatusOK)
	open := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Unassigned work"})

	// A pause an hour from now holds nothing yet.
	x.b.Do("PUT", ipath, map[string]any{"text": "Pause all work by 19:00, we're deploying.", "pause_new_work_at": clock.Now().Add(time.Hour)}).Expect(t, http.StatusOK)
	if out := getInstruction(t, x.b, x.team.Slug); out.Instruction == nil || out.Instruction.Paused {
		t.Fatalf("paused too soon: %+v", out.Instruction)
	}
	clock.Add(61 * time.Minute)
	if out := getInstruction(t, x.b, x.team.Slug); !out.Instruction.Paused {
		t.Fatalf("not paused: %+v", out.Instruction)
	}

	// A new assignment is recorded but wakes nobody.
	var created struct {
		Task store.Task `json:"task"`
		Held string     `json:"held"`
	}
	x.b.Do("POST", "/api/v1/tasks", map[string]any{"room": x.room.Slug, "title": "New work", "assignee": "@quinn"}).Expect(t, http.StatusCreated).JSON(t, &created)
	if created.Task.Assignee == nil || *created.Task.Assignee != "quinn" || !strings.Contains(created.Held, "paused by its team instruction") {
		t.Fatalf("created %+v held %q", created.Task, created.Held)
	}
	if m := x.lastInThread(t, created.Task); !strings.Contains(m.Body, "**Paused:**") {
		t.Fatalf("thread: %q", m.Body)
	}
	var upd struct {
		Held string `json:"held"`
	}
	x.b.Do("PATCH", "/api/v1/tasks/"+open.ID, map[string]any{"assignee": "@vera"}).Expect(t, http.StatusOK).JSON(t, &upd)
	if upd.Held == "" {
		t.Fatal("assignment wake not held")
	}
	x.noClaim(t, "assignments while paused")
	// New claims are refused, with a clear message.
	r := x.b.Do("POST", "/api/v1/tasks/"+created.Task.ID+"/claim", nil)
	if r.Status != http.StatusConflict || r.ErrCode() != "paused" || !strings.Contains(r.Map(t)["error"].(map[string]any)["message"].(string), "paused by its team instruction") {
		t.Fatalf("claim while paused: %d %s", r.Status, r.ErrCode())
	}
	x.b.Do("PATCH", "/api/v1/tasks/"+created.Task.ID, map[string]any{"status": "claimed"}).Expect(t, http.StatusConflict)

	// Elliot's run in progress goes on: notes and status changes work,
	// but the build it asks for waits.
	elliot.Do("PATCH", "/api/v1/tasks/"+a.ID, map[string]any{"status": "needs_build", "status_note": "Fixed; build when the deploy is done."}).Expect(t, http.StatusOK)
	if m := x.lastInThread(t, a); !strings.Contains(m.Body, "**Paused:** the build") {
		t.Fatalf("thread: %q", m.Body)
	}
	x.noClaim(t, "a build while paused")

	// The activity page shows what the pause holds.
	var act store.Activity
	x.b.Do("GET", "/api/v1/agents/activity", nil).Expect(t, http.StatusOK).JSON(t, &act)
	held := map[string]string{}
	for _, ag := range act.Agents {
		for _, h := range ag.Held {
			if h.Waiting != store.WaitPaused {
				t.Fatalf("held %+v", h)
			}
			held[ag.Handle] = h.Kind
		}
	}
	if held["quinn"] != "assign" || held["vera"] != "assign" || held["elliot"] != "route" {
		t.Fatalf("held on the activity page: %v", held)
	}

	// Lifting the pause (here by replacing the instruction with one that
	// does not pause) takes it all up: the build job and both wakes.
	x.b.Do("PUT", ipath, map[string]any{"text": "Deploy done; carry on."}).Expect(t, http.StatusOK)
	got := map[string]bool{}
	for i := 0; i < 3; i++ {
		c := x.claim(t)
		if c == nil {
			t.Fatalf("after lifting, only %v", got)
		}
		switch c.Run.Kind {
		case "task_job":
			got["build "+c.Run.Job.Task.ID] = true
		default:
			if c.Run.Reason != "assignment" {
				t.Fatalf("run %+v", c.Run)
			}
			got[c.Run.Agent.Handle] = true
			x.open[c.Run.Agent.Handle] = c.Run.ID
		}
	}
	if !got["build "+a.ID] || !got["quinn"] || !got["vera"] {
		t.Fatalf("after lifting: %v", got)
	}
	var after store.Activity
	x.b.Do("GET", "/api/v1/agents/activity", nil).Expect(t, http.StatusOK).JSON(t, &after)
	for _, ag := range after.Agents {
		if len(ag.Held) > 0 {
			t.Fatalf("still held: %+v", ag)
		}
	}
	x.b.Do("POST", "/api/v1/tasks/"+open.ID+"/claim", nil).Expect(t, http.StatusOK)

	// Clearing lifts a pause too.
	x.b.Do("PUT", ipath, map[string]any{"text": "Paused again.", "pause_new_work_at": clock.Now()}).Expect(t, http.StatusOK)
	third := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Third"})
	x.b.Do("POST", "/api/v1/tasks/"+third.ID+"/claim", nil).Expect(t, http.StatusConflict)
	x.b.Do("DELETE", ipath, nil).Expect(t, http.StatusNoContent)
	x.b.Do("POST", "/api/v1/tasks/"+third.ID+"/claim", nil).Expect(t, http.StatusOK)
}
