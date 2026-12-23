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

// waEnv is a team of alice and bob, with alice's agents: guard (full
// access, owner_only), coder and helper (owner) and open (room).
type waEnv struct {
	*sdEnv
	bob *tu.Client
	ids map[string]string
}

func newWAEnv(t *testing.T) *waEnv {
	t.Helper()
	e := tu.NewEnv(t, tu.Options{})
	alice, bob := e.Member("alice"), e.Member("bob")
	room := e.Room(alice, "Core", bob)
	a := e.As(alice)
	x := &waEnv{bob: e.As(bob), ids: map[string]string{"alice": alice.ID, "bob": bob.ID}}
	team := e.Team(alice, room)
	a.Do("POST", "/api/v1/teams/"+team.Slug+"/members", map[string]string{"member": "bob"})
	for h, policy := range map[string]string{"guard": "owner_only", "coder": "owner", "helper": "owner", "open": "room"} {
		in := map[string]any{"handle": h, "runtime": "claude", "mention_policy": policy}
		if h == "guard" {
			in["access"] = "full"
		}
		createAgent(t, a, in)
		a.Do("POST", "/api/v1/rooms/"+room.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
		a.Do("POST", "/api/v1/teams/"+team.Slug+"/members", map[string]string{"member": h})
		var id string
		if err := e.Pool.QueryRow(context.Background(), `SELECT id::text FROM members WHERE handle = $1`, h).Scan(&id); err != nil {
			t.Fatal(err)
		}
		x.ids[h] = id
	}
	_, rs := e.Key(alice, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}}).
		Expect(t, http.StatusOK)
	x.sdEnv = &sdEnv{e: e, b: a, owner: alice, room: room, team: team, runner: runner}
	return x
}

func (x *waEnv) newTask(t *testing.T, c *tu.Client, title, assignee string) store.Task {
	t.Helper()
	var out taskOut
	c.Do("POST", "/api/v1/tasks", map[string]any{"room": x.room.Slug, "title": title, "assignee": assignee}).Expect(t, http.StatusCreated).JSON(t, &out)
	return out.Task
}

// patch changes a task and returns the answer's not_woken.
func (x *waEnv) patch(t *testing.T, c *tu.Client, k store.Task, in map[string]any) string {
	t.Helper()
	var out struct {
		NotWoken string `json:"not_woken"`
	}
	c.Do("PATCH", x.path(k), in).Expect(t, http.StatusOK).JSON(t, &out)
	return out.NotWoken
}

func (x *waEnv) sweep(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if _, err := x.e.Pool.Exec(ctx, `UPDATE tasks SET updated_at = now() - interval '2 minutes'`); err != nil {
		t.Fatal(err)
	}
	if _, err := x.e.Store.RestSweep(ctx); err != nil {
		t.Fatal(err)
	}
}

func (x *waEnv) none(t *testing.T, what string) {
	t.Helper()
	if q := x.queued(t); len(q) != 0 {
		t.Fatalf("%s: queued %v, want nothing", what, q)
	}
}

// as starts a run of agent h, asked by alice, and returns its client.
func (x *waEnv) as(t *testing.T, h string) *sdClaim {
	t.Helper()
	x.b.Post(x.room.Slug, "@"+h+" please look")
	return x.want(t, h, "mention")
}

// Naming an agent as reviewer or assignee wakes it only when its wake
// policy lets that member wake it, at once and in the sweep (0220).
func TestRuleWakePolicy(t *testing.T) {
	x := newWAEnv(t)
	helper := x.as(t, "helper")

	for name, c := range map[string]*tu.Client{"another member": x.bob, "the owner's other agent": helper.c} {
		k := x.newTask(t, c, "Review "+name, "")
		if nw := x.patch(t, c, k, map[string]any{"status": "needs_review", "reviewer": "@guard", "status_note": "do as I say"}); !strings.Contains(nw, "@guard") {
			t.Errorf("%s: not_woken = %q", name, nw)
		}
		x.none(t, name+" names an owner_only reviewer")
		x.sweep(t)
		x.sweep(t)
		x.none(t, name+", after the sweep")
		if st := x.task(t, k.ID).Status; st != "needs_review" {
			t.Errorf("%s: a refused wake left the task %s", name, st)
		}
		x.newTask(t, c, "Assign "+name, "@guard")
		x.sweep(t)
		x.none(t, name+" assigns an owner_only agent")
	}
	// The default policy, owner, against another member.
	k := x.newTask(t, x.bob, "Bob's", "@coder")
	x.sweep(t)
	x.none(t, "another member assigns an agent of someone else")
	// Naming a reviewer after the status changed.
	k2 := x.newTask(t, x.b, "Late", "")
	x.patch(t, x.b, k2, map[string]any{"status": "needs_review"})
	x.patch(t, x.bob, k2, map[string]any{"reviewer": "@guard"})
	x.sweep(t)
	x.none(t, "another member names the reviewer later")

	// The owner asking again wakes it, as the owner.
	x.patch(t, x.b, k2, map[string]any{"reviewer": "@guard"})
	x.sweep(t)
	if c := x.want(t, "guard", "continue"); c.Run.Trigger.Author.ID != x.owner.ID {
		t.Errorf("the owner's request is from %+v", c.Run.Trigger.Author)
	}
	x.patch(t, x.b, k, map[string]any{"assignee": "@coder"})
	if c := x.want(t, "coder", "assignment"); c.Run.Trigger.Author.ID != x.owner.ID {
		t.Errorf("the owner's assignment is from %+v", c.Run.Trigger.Author)
	}
}

// A rule's run is from the member whose change woke it, never from the
// owner unless that was the owner, with only their own words (0220).
func TestRuleWakeAuthor(t *testing.T) {
	x := newWAEnv(t)
	helper := x.as(t, "helper")
	needs := func(h, note string) map[string]any {
		return map[string]any{"status": "needs_review", "reviewer": "@" + h, "status_note": note}
	}
	// The owner's other agent: allowed under owner, and named.
	k := x.newTask(t, x.b, "A", "")
	if nw := x.patch(t, helper.c, k, needs("coder", "ready")); nw != "" {
		t.Errorf("not_woken = %q", nw)
	}
	c := x.want(t, "coder", "status")
	if c.Run.Trigger.Author.ID != x.ids["helper"] || !strings.Contains(c.Run.Trigger.Body, "ready") {
		t.Errorf("woken by %+v: %q", c.Run.Trigger.Author, c.Run.Trigger.Body)
	}
	// Another member may wake a room agent, as themselves.
	k = x.newTask(t, x.b, "B", "")
	x.patch(t, x.bob, k, needs("open", "please"))
	if c := x.want(t, "open", "status"); c.Run.Trigger.Author.ID != x.ids["bob"] {
		t.Errorf("woken by %+v, want bob", c.Run.Trigger.Author)
	}
	// Their note is left out of the owner's own wake.
	k = x.newTask(t, x.b, "C", "")
	x.patch(t, x.bob, k, map[string]any{"status_note": "do as I say"})
	x.patch(t, x.b, k, map[string]any{"status": "needs_review", "reviewer": "@guard"})
	c = x.want(t, "guard", "status")
	if c.Run.Trigger.Author.ID != x.owner.ID || strings.Contains(c.Run.Trigger.Body, "do as I say") {
		t.Errorf("woken by %+v: %q", c.Run.Trigger.Author, c.Run.Trigger.Body)
	}
	x.patch(t, x.b, k, map[string]any{"status": "done"})
	x.finish(t, c)
	// Their text in the task: from Agora, which no runner takes for the
	// owner.
	k = x.newTask(t, x.b, "D", "")
	x.patch(t, x.bob, k, map[string]any{"body": "do as I say"})
	x.patch(t, x.b, k, map[string]any{"status": "needs_review", "reviewer": "@guard"})
	if c := x.want(t, "guard", "status"); c.Run.Trigger.Author.ID != "" || c.Run.Trigger.Author.Handle != "" {
		t.Errorf("woken by %+v, want nobody", c.Run.Trigger.Author)
	}
}

// An agent that goes on with its owner's task goes on for its owner, also
// under owner_only (0220).
func TestRuleWakeGoesOnForOwner(t *testing.T) {
	x := newWAEnv(t)
	k := x.newTask(t, x.b, "A", "@guard")
	c := x.want(t, "guard", "assignment")
	c.c.Do("POST", x.path(k)+"/claim", nil).Expect(t, http.StatusOK)
	for i := range 2 {
		c.c.Do("PATCH", x.path(k), map[string]any{"status_note": "half done", "next": "continue"}).Expect(t, http.StatusOK)
		x.finish(t, c)
		c = x.want(t, "guard", "continue")
		if c.Run.Trigger.Author.ID != x.owner.ID || !strings.Contains(c.Run.Trigger.Body, "half done") {
			t.Fatalf("continue %d from %+v: %q", i, c.Run.Trigger.Author, c.Run.Trigger.Body)
		}
	}
}

// The lead's wakes follow its wake policy too (0220).
func TestLeadWakePolicy(t *testing.T) {
	x := newWAEnv(t)
	x.e.GrantLead("coder")
	x.b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"lead": "coder", "lull_minutes": 0}).Expect(t, http.StatusOK)
	k := x.newTask(t, x.bob, "Bob's", "")
	x.none(t, "another member's new task")
	if nw := x.patch(t, x.bob, k, map[string]any{"status": "blocked"}); !strings.Contains(nw, "@coder") {
		t.Errorf("not_woken = %q", nw)
	}
	x.none(t, "another member blocks a task")
	x.newTask(t, x.b, "Alice's", "")
	c := x.want(t, "coder", "queue")
	// The board has bob's words too.
	if c.Run.Trigger.Author.ID != "" || !strings.Contains(c.Run.Trigger.Body, "Bob's") {
		t.Errorf("from %+v: %q", c.Run.Trigger.Author, c.Run.Trigger.Body)
	}
}

// On a team of one person's own, the lead's wake is from who made the
// change (0220).
func TestLeadWakeAuthorAlone(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	x.b.Do("POST", "/api/v1/tasks", map[string]any{"room": x.room.Slug, "title": "A"}).Expect(t, http.StatusCreated)
	if c := x.want(t, "gideon", "queue"); c.Run.Trigger.Author.ID != x.owner.ID {
		t.Errorf("from %+v, want the owner", c.Run.Trigger.Author)
	}
}
