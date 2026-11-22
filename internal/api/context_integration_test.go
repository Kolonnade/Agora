package api_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type recentClaim struct {
	Run struct {
		ID        string          `json:"id"`
		Token     string          `json:"token"`
		Trigger   *store.Message  `json:"trigger"`
		Context   []store.Message `json:"context"`
		Selection struct {
			Method  string     `json:"method"`
			Window  int        `json:"window"`
			Kept    int        `json:"kept"`
			Days    int        `json:"days"`
			Since   *time.Time `json:"since"`
			Older   bool       `json:"older"`
			Handoff int        `json:"handoff"`
		} `json:"context_selection"`
		Tasks []store.ContextTask `json:"tasks"`
	} `json:"run"`
}

func claimRecent(t *testing.T, runner *tu.Client) *recentClaim {
	t.Helper()
	var c recentClaim
	runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c)
	return &c
}

func bodies(ms []store.Message) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.Body
	}
	return out
}

// A run's context reads only recent activity (0025): messages older than
// the age limit are not read, but the hand-off chain that led to the
// trigger is sent however old, and so are the team's active tasks with
// their status notes and recent thread replies.
func TestRunContextRecent(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{ContextDays: 2})
	ctx := context.Background()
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
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}}).
		Expect(t, http.StatusOK)
	finish := func(c *recentClaim) {
		runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	}

	// Five days ago: chatter, then a person's request that starts a
	// hand-off (brennan → elliot → paige), and the team's tasks.
	for i := range 5 {
		b.Post(core.Slug, fmt.Sprintf("old chatter %d", i))
	}
	b.Post(core.Slug, "@elliot please plan the launch")
	c1 := claimRecent(t, runner)
	e.Bearer(c1.Run.Token).Post(core.Slug, "@paige please draft the launch notes")
	finish(c1)
	c2 := claimRecent(t, runner)
	if c2.Run.Trigger == nil || c2.Run.Trigger.Body != "@paige please draft the launch notes" {
		t.Fatalf("paige's run: %+v", c2.Run.Trigger)
	}
	active := newTask(t, b, map[string]any{"room": core.Slug, "title": "Write the launch notes"})
	oldDone := newTask(t, b, map[string]any{"room": core.Slug, "title": "Pick a date"})
	newDone := newTask(t, b, map[string]any{"room": core.Slug, "title": "Book the venue"})
	b.Do("PATCH", "/api/v1/tasks/"+oldDone.ID, map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	b.Post(core.Slug, "old reply on the notes", map[string]any{"thread_id": active.MessageID})
	for _, q := range []string{
		`UPDATE messages SET created_at = created_at - interval '5 days'`,
		`UPDATE agent_runs SET created_at = created_at - interval '5 days'`,
		`UPDATE tasks SET updated_at = updated_at - interval '5 days', created_at = created_at - interval '5 days'`,
	} {
		if _, err := e.Pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	// Now: recent chatter, a note and a reply on the active task, the other
	// task finished, and paige hands back to elliot.
	for i := range 3 {
		b.Post(core.Slug, fmt.Sprintf("recent chatter %d", i))
	}
	b.Do("PATCH", "/api/v1/tasks/"+active.ID, map[string]any{"status_note": "Outline done; draft next."}).Expect(t, http.StatusOK)
	b.Post(core.Slug, "recent reply on the notes", map[string]any{"thread_id": active.MessageID})
	b.Do("PATCH", "/api/v1/tasks/"+newDone.ID, map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	e.Bearer(c2.Run.Token).Post(core.Slug, "@elliot drafted, please check")
	finish(c2)

	c3 := claimRecent(t, runner)
	if c3.Run.Trigger == nil || c3.Run.Trigger.Body != "@elliot drafted, please check" {
		t.Fatalf("elliot's run: %+v", c3.Run.Trigger)
	}
	got := bodies(c3.Run.Context)
	for _, want := range []string{"@elliot please plan the launch", "@paige please draft the launch notes", "recent chatter 0", "recent chatter 2", "@elliot drafted, please check"} {
		if !slices.Contains(got, want) {
			t.Fatalf("context lacks %q: %q", want, got)
		}
	}
	for _, m := range got {
		if strings.HasPrefix(m, "old chatter") {
			t.Fatalf("old message read: %q", got)
		}
	}
	// In room order: the hand-off chain first.
	if got[0] != "@elliot please plan the launch" || got[1] != "@paige please draft the launch notes" {
		t.Fatalf("order %q", got)
	}
	sel := c3.Run.Selection
	if sel.Days != 2 || sel.Since == nil || !sel.Older || sel.Handoff != 2 {
		t.Fatalf("selection %+v", sel)
	}
	// Tasks: the active one with its note and only its recent reply, the
	// one finished now; not the one finished five days ago.
	var titles []string
	for _, k := range c3.Run.Tasks {
		titles = append(titles, k.Title)
	}
	if len(c3.Run.Tasks) != 2 || c3.Run.Tasks[0].ID != active.ID || c3.Run.Tasks[1].ID != newDone.ID {
		t.Fatalf("tasks %q", titles)
	}
	a := c3.Run.Tasks[0]
	if a.StatusNote != "Outline done; draft next." || len(a.Replies) != 1 || a.Replies[0].Body != "recent reply on the notes" {
		t.Fatalf("active task %+v, replies %q", a.Task, bodies(a.Replies))
	}
	finish(c3)

	// The team turns the age limit off and caps the count: the old
	// chatter is read again, at most 4 messages (the chain on top).
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"context_days": 0, "context_messages": 4}).Expect(t, http.StatusOK)
	var tm struct {
		Team store.Team `json:"team"`
	}
	b.Do("GET", "/api/v1/teams/"+team.Slug, nil).Expect(t, http.StatusOK).JSON(t, &tm)
	if tm.Team.ContextDays == nil || *tm.Team.ContextDays != 0 || tm.Team.ContextMessages == nil || *tm.Team.ContextMessages != 4 {
		t.Fatalf("team %+v", tm.Team)
	}
	b.Post(core.Slug, "@elliot one more thing")
	c4 := claimRecent(t, runner)
	if c4.Run.Selection.Days != 0 || c4.Run.Selection.Since != nil || c4.Run.Selection.Window != 3 || !c4.Run.Selection.Older {
		t.Fatalf("no age limit, 4 messages: %+v %q", c4.Run.Selection, bodies(c4.Run.Context))
	}
	finish(c4)
	// Bad values are refused; null puts back the server's default.
	for _, body := range []map[string]any{{"context_days": -1}, {"context_days": 366}, {"context_messages": 0}, {"context_messages": 201}, {"context_days": "2"}} {
		b.Do("PATCH", "/api/v1/teams/"+team.Slug, body).Expect(t, http.StatusBadRequest)
	}
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"context_days": nil}).Expect(t, http.StatusOK).JSON(t, &tm)
	if tm.Team.ContextDays != nil || tm.Team.ContextMessages == nil {
		t.Fatalf("after null: %+v", tm.Team)
	}
}

// A task announced in a room the agent is not in shows its status and note
// in the agent's context, but not its thread.
func TestRunContextTasksOtherRoom(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{ContextDays: 2})
	brennan := e.Member("brennan")
	core := e.Room(brennan, "Core")
	side := e.Room(brennan, "Side")
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	team := e.Team(brennan, core)
	b.Do("PATCH", "/api/v1/rooms/"+side.Slug, map[string]any{"team": team.Slug}).Expect(t, http.StatusOK)
	k := newTask(t, b, map[string]any{"room": side.Slug, "title": "Private work"})
	b.Do("PATCH", "/api/v1/tasks/"+k.ID, map[string]any{"status_note": "halfway"}).Expect(t, http.StatusOK)
	b.Post(side.Slug, "secret detail in the side room", map[string]any{"thread_id": k.MessageID})
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	b.Post(core.Slug, "@elliot status?")
	c := claimRecent(t, runner)
	if len(c.Run.Tasks) != 1 || c.Run.Tasks[0].StatusNote != "halfway" || len(c.Run.Tasks[0].Replies) != 0 {
		t.Fatalf("tasks %+v", c.Run.Tasks)
	}
}

// An agent in a team's room but not on the team gets none of the team's
// tasks, as list_tasks shows it none.
func TestRunContextTasksNotOnTeam(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{ContextDays: 2})
	brennan := e.Member("brennan")
	core := e.Room(brennan, "Core")
	b := e.As(brennan)
	team := e.Team(brennan, core)
	newTask(t, b, map[string]any{"room": core.Slug, "title": "Team only"})
	createAgent(t, b, map[string]any{"handle": "outsider", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": "outsider"}).Expect(t, http.StatusOK)
	var tm struct {
		Members []store.TeamMember `json:"members"`
	}
	b.Do("GET", "/api/v1/teams/"+team.Slug, nil).Expect(t, http.StatusOK).JSON(t, &tm)
	for _, m := range tm.Members {
		if m.Handle == "outsider" {
			b.Do("DELETE", "/api/v1/teams/"+team.Slug+"/members/outsider", nil).Expect(t, http.StatusOK)
		}
	}
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	b.Post(core.Slug, "@outsider hello")
	c := claimRecent(t, runner)
	if c.Run.Trigger == nil || len(c.Run.Tasks) != 0 {
		t.Fatalf("outsider got tasks: %+v", c.Run.Tasks)
	}
	// On the team, it does.
	b.Do("POST", "/api/v1/teams/"+team.Slug+"/members", map[string]string{"member": "outsider"}).Expect(t, http.StatusOK)
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	b.Post(core.Slug, "@outsider again")
	if c := claimRecent(t, runner); len(c.Run.Tasks) != 1 {
		t.Fatalf("team member got %d tasks", len(c.Run.Tasks))
	}
}

// Over the cap, work under way is kept before open tasks.
func TestRunContextTasksOrder(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	core := e.Room(brennan, "Core")
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	e.Team(brennan, core)
	blocked := newTask(t, b, map[string]any{"room": core.Slug, "title": "Oldest, blocked"})
	b.Do("PATCH", "/api/v1/tasks/"+blocked.ID, map[string]any{"status": "blocked"}).Expect(t, http.StatusOK)
	for i := range store.MaxContextTasks {
		newTask(t, b, map[string]any{"room": core.Slug, "title": fmt.Sprintf("open %d", i)})
	}
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	b.Post(core.Slug, "@elliot what is going on?")
	c := claimRecent(t, e.Bearer(rs))
	if len(c.Run.Tasks) != store.MaxContextTasks || c.Run.Tasks[0].ID != blocked.ID {
		t.Fatalf("%d tasks, first %q", len(c.Run.Tasks), c.Run.Tasks[0].Title)
	}
}

// A room of the team pending deletion (0032) is hidden, its tasks too: they
// leave the run's context, as they leave list_tasks.
func TestRunContextTasksPendingRoom(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	core := e.Room(brennan, "Core")
	side := e.Room(brennan, "Side")
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	team := e.Team(brennan, core)
	b.Do("PATCH", "/api/v1/rooms/"+side.Slug, map[string]any{"team": team.Slug}).Expect(t, http.StatusOK)
	newTask(t, b, map[string]any{"room": core.Slug, "title": "In core"})
	newTask(t, b, map[string]any{"room": side.Slug, "title": "In side"})
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	b.Post(core.Slug, "@elliot status?")
	c := claimRecent(t, runner)
	if len(c.Run.Tasks) != 2 {
		t.Fatalf("before: %d tasks", len(c.Run.Tasks))
	}
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	b.Do("DELETE", "/api/v1/rooms/"+side.Slug+"?confirm="+side.Slug, nil).Expect(t, http.StatusAccepted)
	b.Post(core.Slug, "@elliot and now?")
	if c := claimRecent(t, runner); len(c.Run.Tasks) != 1 || c.Run.Tasks[0].Title != "In core" {
		t.Fatalf("after: %+v", c.Run.Tasks)
	}
}
