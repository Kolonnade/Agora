package system1_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/mention"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
)

// The lead's lull and free checks see the team instruction (0048): its text
// is quoted, inert, in the check that wakes the lead; an instruction asking
// to hold off rules a lull check out; and a pause stops both from handing
// out work until it is lifted.
func TestLeadChecksSeeTeamInstruction(t *testing.T) {
	laya := guardLaya(t)
	defer laya.Close()
	e, svc, brennan, rm, runner := lullSetup(t, laya.URL)
	b := e.As(brennan)
	ctx := context.Background()
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "paige", "runtime": "claude", "role": "Team lead: hands out tasks."}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "paige"}).Expect(t, http.StatusOK)
	team := e.Team(brennan, rm)
	e.GrantLead("paige")
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"lead": "paige", "lull_minutes": 30, "idle_minutes": 0}).Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Fix the upload retry"}).Expect(t, http.StatusCreated)
	dropLeadWakes(t, e) // the lead's wake for the new tasks (0177) isn't what this test is about
	b.Post(rm.Slug, "One task on the board. That's all from me today.")
	ipath := "/api/v1/teams/" + team.Slug + "/instruction"
	b.Do("PUT", ipath, map[string]any{"text": "Ship the release notes by 19:00; @blake reviews them."}).Expect(t, http.StatusOK)

	lulls := &system1.Lulls{Store: e.Store, Ask: &lullAsker{done: 0.9}, Guard: svc.GuardPost}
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
	// The wake quotes the instruction, and its @mention is inert.
	pass(45 * time.Minute)
	rs := tick()
	if len(rs) != 1 || !rs[0].Decision.Wake || rs[0].Message == nil || len(rs[0].Runs) != 1 {
		t.Fatalf("lull: %+v", rs)
	}
	body := rs[0].Message.Body
	if !strings.Contains(body, "The team instruction (set by @⁠brennan) is in force") || !strings.Contains(body, "Ship the release notes by 19:00") ||
		strings.Contains(body, "@blake") {
		t.Fatalf("lull body: %s", body)
	}
	finish(runner, openClaim(t, runner))

	// An instruction to hold off: no wake.
	b.Do("PUT", ipath, map[string]any{"text": "Hold off on new work until I'm back."}).Expect(t, http.StatusOK)
	pass(45 * time.Minute)
	if rs := tick(); len(rs) != 1 || rs[0].Decision.Wake || rs[0].Decision.Why != "the team instruction asks to hold off" {
		t.Fatalf("hold: %+v", rs)
	}
	// A pause: no wake.
	b.Do("PUT", ipath, map[string]any{"text": "Deploying.", "pause_new_work_at": time.Now().Add(-time.Minute)}).Expect(t, http.StatusOK)
	pass(45 * time.Minute)
	if rs := tick(); len(rs) != 1 || rs[0].Decision.Wake || rs[0].Decision.Why != "new work is paused by the team instruction" {
		t.Fatalf("paused: %+v", rs)
	}

	// Free checks: a pause holds the hand-out, not recorded, so lifting it
	// lets the next check wake the lead.
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"pipeline": true, "lull_minutes": 0, "duties": map[string]string{"elliot": "coder"}}).Expect(t, http.StatusOK)
	frs, err := lulls.FreeTick(ctx)
	if err != nil || len(frs) != 1 || frs[0].Message != nil || frs[0].Why != "new work is paused by the team instruction" {
		t.Fatalf("free while paused: %+v %v", frs, err)
	}
	if c := openClaim(t, runner); c != nil {
		t.Fatalf("a run while paused: %+v", c.Run)
	}
	b.Do("PUT", ipath, map[string]any{"text": "Deploy done; @blake check the dashboards."}).Expect(t, http.StatusOK)
	frs, err = lulls.FreeTick(ctx)
	if err != nil || len(frs) != 1 || frs[0].Message == nil || len(frs[0].Runs) != 1 {
		t.Fatalf("free after the pause: %+v %v", frs, err)
	}
	if fb := frs[0].Message.Body; !strings.Contains(fb, "Deploy done") || strings.Contains(fb, "@blake") {
		t.Fatalf("free body: %s", fb)
	}
}

// An idle check quotes the team instruction too, without waking anyone it
// mentions; with none, it says nothing about one.
func TestIdleBodyQuotesTeamInstruction(t *testing.T) {
	now := time.Now()
	k := store.IdleTask{Agent: "elliot", Since: now.Add(-time.Hour)}
	k.ID, k.Title, k.Room, k.MessageID = "0d617f99-aaaa", "Ship it", "work", "m1"
	tm := store.IdleTeam{Slug: "core", Lead: store.RouteAgent{Handle: "paige"}, Minutes: 30, Tasks: []store.IdleTask{k}}
	if body := system1.IdleBody(tm, now); strings.Contains(body, "team instruction") {
		t.Fatalf("no instruction:\n%s", body)
	}
	who := "offwhite"
	tm.Instruction = &store.TeamInstruction{Text: "Pause all work by 19:00;\n@deploybot runs the deploy.", SetBy: &who}
	body := system1.IdleBody(tm, now)
	if got := mention.Parse(body); len(got) != 1 || got[0].Handle != "paige" {
		t.Fatalf("mentions %v\n%s", got, body)
	}
	if !strings.Contains(body, "The team instruction (set by @⁠offwhite)") || !strings.Contains(body, "> Pause all work by 19:00;\n> @⁠deploybot") {
		t.Fatalf("body:\n%s", body)
	}
}
