package system1_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// lullAsker answers lull questions with P(done) = done, and counts them.
type lullAsker struct {
	mu   sync.Mutex
	done float64
	n    int
}

func (a *lullAsker) Ask(_ context.Context, b map[string]system1.Prompt) (system1.Answers, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := system1.Answers{}
	for k := range b {
		a.n++
		out[k+".done"] = system1.Answer{Type: "choice", Probabilities: map[string]float64{"done": a.done, "busy": 1 - a.done}}
	}
	return out, nil
}

func TestTeamLeadSettings(t *testing.T) {
	laya := guardLaya(t)
	defer laya.Close()
	e, _, brennan, blake, rm, _ := guardSetup(t, laya.URL)
	b := e.As(brennan)
	team := e.Team(brennan, rm)
	path := "/api/v1/teams/" + team.Slug
	var out struct {
		Team        store.Team `json:"team"`
		LeadWarning string     `json:"lead_warning"`
	}
	b.Do("GET", path, nil).Expect(t, http.StatusOK).JSON(t, &out)
	if out.LeadWarning != store.LeadWarnNoLead {
		t.Fatalf("no lead: lead_warning %q", out.LeadWarning)
	}
	// An agent without teams:manage and teams:instruct can't be the lead
	// (0063); the error names the scopes and who grants them.
	if r := b.Do("PATCH", path, map[string]any{"lead": "elliot"}); r.Status != http.StatusBadRequest || r.ErrCode() != "missing_scopes" ||
		!strings.Contains(r.Map(t)["error"].(map[string]any)["message"].(string), "teams:manage and teams:instruct") {
		t.Fatalf("missing scopes: %d %s", r.Status, r.ErrCode())
	}
	e.GrantLead("elliot")
	// Not on the team yet; not an agent; another person's owner-only agent.
	b.Do("PATCH", path, map[string]any{"lead": "elliot"}).Expect(t, http.StatusOK) // room members (agents too) joined with the room
	b.Do("PATCH", path, map[string]any{"lead": "blake"}).Expect(t, http.StatusBadRequest)
	e.As(blake).Do("POST", "/api/v1/agents", map[string]any{"handle": "bob", "runtime": "claude"}).Expect(t, http.StatusCreated)
	e.GrantLead("bob")
	if r := b.Do("PATCH", path, map[string]any{"lead": "bob"}); r.Status != http.StatusBadRequest || r.ErrCode() != "not_on_team" {
		t.Fatalf("not on the team: %d %s", r.Status, r.ErrCode())
	}
	e.As(blake).Do("POST", path+"/members", map[string]string{"member": "bob"}).Expect(t, http.StatusOK)
	if r := b.Do("PATCH", path, map[string]any{"lead": "bob"}); r.Status != http.StatusForbidden || r.ErrCode() != "cannot_wake" {
		t.Fatalf("someone else's owner-only agent: %d %s", r.Status, r.ErrCode())
	}
	e.As(blake).Do("PATCH", "/api/v1/agents/bob", map[string]any{"mention_policy": "room"}).Expect(t, http.StatusOK)
	b.Do("PATCH", path, map[string]any{"lead": "bob"}).Expect(t, http.StatusOK)
	// Only the owner; bad minutes.
	e.As(blake).Do("PATCH", path, map[string]any{"lead": ""}).Expect(t, http.StatusForbidden)
	b.Do("PATCH", path, map[string]any{"lull_minutes": 2000}).Expect(t, http.StatusBadRequest)
	b.Do("PATCH", path, map[string]any{"lead": "@elliot", "lull_minutes": 45}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Team.Lead == nil || *out.Team.Lead != "elliot" || out.Team.LullMinutes != 45 || out.LeadWarning != "" {
		t.Fatalf("team %+v, lead_warning %q", out.Team, out.LeadWarning)
	}
	// A lead that loses a scope is kept, with a warning, and saving the
	// team's other settings with it still works.
	if _, err := e.Pool.Exec(context.Background(), `UPDATE agents SET scopes = array_remove(scopes, 'teams:instruct')
		WHERE member_id = (SELECT id FROM members WHERE handle = 'elliot')`); err != nil {
		t.Fatal(err)
	}
	b.Do("PATCH", path, map[string]any{"lead": "elliot", "lull_minutes": 45}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Team.Lead == nil || *out.Team.Lead != "elliot" || out.LeadWarning != store.LeadWarnMissingScopes {
		t.Fatalf("lead without a scope: %+v, lead_warning %q", out.Team.Lead, out.LeadWarning)
	}
	// The lead leaving the team stops being its lead.
	b.Do("DELETE", path+"/members/elliot", nil).Expect(t, http.StatusNoContent)
	b.Do("GET", path, nil).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Team.Lead != nil || out.Team.LullMinutes != 45 || out.LeadWarning != store.LeadWarnNoLead {
		t.Fatalf("after leaving %+v, lead_warning %q", out.Team, out.LeadWarning)
	}
}

// lullSetup is guardSetup without the router, so people's messages wake
// nobody unless they @mention them: the only runs are the ones a test
// asks for.
func lullSetup(t *testing.T, laya string) (*tu.Env, *system1.Service, store.Member, store.Room, *tu.Client) {
	t.Helper()
	svc := &system1.Service{Limits: store.DefaultLimits, Router: &system1.Router{Ask: system1.NewClient(laya, "", 4)}}
	e := tu.NewEnv(t, tu.Options{Guard: func(ctx context.Context, p store.Post) store.Post { return svc.GuardPost(ctx, p) }})
	svc.Store = e.Store
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Core Room", e.Member("blake"))
	b := e.As(brennan)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "elliot", "runtime": "claude", "role": "Code, bugs and tests."}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	heartbeat(t, runner, "claude")
	return e, svc, brennan, rm, runner
}

// The lull → lead wake path against Postgres, with a clock the test moves.
func TestLullWakesLead(t *testing.T) {
	laya := guardLaya(t)
	defer laya.Close()
	e, svc, brennan, rm, runner := lullSetup(t, laya.URL)
	b := e.As(brennan)
	ctx := context.Background()
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "paige", "runtime": "claude", "role": "Team lead: hands out tasks."}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "paige"}).Expect(t, http.StatusOK)
	team := e.Team(brennan, rm)
	e.GrantLead("paige")
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"lead": "paige", "lull_minutes": 30}).Expect(t, http.StatusOK)
	for _, title := range []string{"Fix the upload retry", "Design the empty state"} {
		b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": title}).Expect(t, http.StatusCreated)
	}
	dropLeadWakes(t, e) // the lead's wake for the new tasks (0177) isn't what this test is about
	b.Post(rm.Slug, "Two tasks are on the board. That's all from me today.")

	ask := &lullAsker{done: 0.9}
	lulls := &system1.Lulls{Store: e.Store, Ask: ask, Guard: svc.GuardPost}
	// pass moves the room's history and the team's last check back by d,
	// as if d had passed with nobody writing.
	pass := func(d time.Duration) {
		t.Helper()
		for _, q := range []string{`UPDATE messages SET created_at = created_at - make_interval(secs => $1)`,
			`UPDATE teams SET lull_checked_at = lull_checked_at - make_interval(secs => $1)`} {
			if _, err := e.Pool.Exec(ctx, q, d.Seconds()); err != nil {
				t.Fatal(err)
			}
		}
	}
	tick := func() []system1.LullResult {
		t.Helper()
		rs, err := lulls.Tick(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return rs
	}

	// Not quiet for 30 minutes yet: nothing to check.
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("checked too soon: %+v", rs)
	}
	// Quiet for 45 minutes: the lead is woken by a message in the room.
	pass(45 * time.Minute)
	rs := tick()
	if len(rs) != 1 || !rs[0].Decision.Wake || rs[0].Message == nil || len(rs[0].Runs) != 1 {
		t.Fatalf("lull: %+v", rs)
	}
	m := rs[0].Message
	if m.Author.ID != brennan.ID || m.Via == nil || m.Via.Label != store.LullLabel || !strings.HasPrefix(m.Body, "@paige ") ||
		!strings.Contains(m.Body, "2 tasks waiting (2 open)") || m.NeedsHuman || ask.n != 1 {
		t.Fatalf("check message %+v (asked %d)", m, ask.n)
	}
	if r := rs[0].Runs[0]; r.AgentHandle != "paige" || r.Reason != "check" || r.Status != "queued" {
		t.Fatalf("run %+v", r)
	}
	c := claim(t, runner)
	if c == nil || c.Run.Agent.Handle != "paige" || c.Run.Reason != "check" || c.Run.Trigger == nil || c.Run.Trigger.ID != m.ID {
		t.Fatalf("claimed %+v", c)
	}

	// Within the next lull period: not checked again.
	pass(10 * time.Minute)
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("checked twice in one period: %+v", rs)
	}
	// A period later, the lead's own reply is all that happened: nothing
	// changed, so no second wake, and the model is not asked.
	// (claim finished the lead's run: it said NO_REPLY.)
	pass(40 * time.Minute)
	rs = tick()
	if len(rs) != 1 || rs[0].Decision.Wake || !strings.Contains(rs[0].Decision.Why, "nothing changed") || ask.n != 1 {
		t.Fatalf("unchanged: %+v (asked %d)", rs, ask.n)
	}

	// A person's message changes things; while their agent works, no check.
	b.Post(rm.Slug, "@elliot can you look at the flaky test when you get a chance")
	pass(40 * time.Minute)
	rs = tick()
	if len(rs) != 1 || rs[0].Decision.Wake || !strings.Contains(rs[0].Decision.Why, "still working") {
		t.Fatalf("working: %+v", rs)
	}
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("elliot: %+v", c)
	}
	// The model says someone is still busy: no wake.
	ask.done = 0.2
	pass(40 * time.Minute)
	rs = tick()
	if len(rs) != 1 || rs[0].Decision.Wake || ask.n != 2 {
		t.Fatalf("busy: %+v (asked %d)", rs, ask.n)
	}
	// ... until the lull has lasted StallAfter periods.
	pass(system1.StallAfter * 30 * time.Minute)
	rs = tick()
	if len(rs) != 1 || !rs[0].Decision.Wake || !strings.Contains(rs[0].Decision.Why, "stalled") || len(rs[0].Runs) != 1 || ask.n != 2 {
		t.Fatalf("stalled: %+v (asked %d)", rs, ask.n)
	}
	finish(runner, openClaim(t, runner))

	// The same limits as any agent wake: this room's budget for agents
	// waking agents is used up, so the check is held for a person, and the
	// Lead's owner is told.
	ask.done = 0.9
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Write the release notes"}).Expect(t, http.StatusCreated)
	dropLeadWakes(t, e)
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_budget": 0}).Expect(t, http.StatusOK)
	pass(40 * time.Minute)
	rs = tick()
	if len(rs) != 1 || !rs[0].Decision.Wake || rs[0].Message == nil || !rs[0].Message.NeedsHuman || len(rs[0].Runs) != 0 ||
		len(rs[0].Message.Held) != 1 || rs[0].Message.Held[0] != "paige" {
		t.Fatalf("held: %+v", rs)
	}
	held := false
	for _, it := range b.Inbox() {
		held = held || it.Reason == "held" && it.Message != nil && it.Message.ID == rs[0].Message.ID
	}
	if !held {
		t.Fatal("the lead's owner was not told about the held check")
	}
	// A person lets it continue: the lead runs.
	b.Do("POST", "/api/v1/messages/"+rs[0].Message.ID+"/continue", nil).Expect(t, http.StatusOK)
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "paige" {
		t.Fatalf("continued: %+v", c)
	}
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_budget": nil}).Expect(t, http.StatusOK)

	// The lead has used its runs for today: no check is posted.
	b.Do("PATCH", "/api/v1/agents/paige", map[string]any{"max_runs_per_day": 1}).Expect(t, http.StatusOK)
	b.Post(rm.Slug, "Back. The release notes task is new.")
	pass(40 * time.Minute)
	rs = tick()
	if len(rs) != 1 || rs[0].Decision.Wake || !strings.Contains(rs[0].Decision.Why, "used its runs") {
		t.Fatalf("spent: %+v", rs)
	}
	b.Do("PATCH", "/api/v1/agents/paige", map[string]any{"max_runs_per_day": 0}).Expect(t, http.StatusOK)

	// Someone asked everyone to wait.
	b.Post(rm.Slug, "Hold off on new work until I'm back from lunch.")
	pass(40 * time.Minute)
	rs = tick()
	if len(rs) != 1 || rs[0].Decision.Wake || !strings.Contains(rs[0].Decision.Why, "asked to wait") {
		t.Fatalf("hold: %+v", rs)
	}

	// Every task done: nothing waits, so the team is not checked at all.
	var ts struct {
		Tasks []store.Task `json:"tasks"`
	}
	b.Do("GET", "/api/v1/tasks?team="+team.Slug, nil).Expect(t, http.StatusOK).JSON(t, &ts)
	for _, k := range ts.Tasks {
		b.Do("PATCH", "/api/v1/tasks/"+k.ID, map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	}
	b.Post(rm.Slug, "All done, thanks.")
	pass(40 * time.Minute)
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("no tasks waiting: %+v", rs)
	}
	// Lull checks off.
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "One more"}).Expect(t, http.StatusCreated)
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"lull_minutes": 0}).Expect(t, http.StatusOK)
	pass(40 * time.Minute)
	if rs := tick(); len(rs) != 0 {
		t.Fatalf("lull checks off: %+v", rs)
	}
}
