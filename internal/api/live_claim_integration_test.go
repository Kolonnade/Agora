package api_test

import (
	"net/http"
	"testing"

	tu "github.com/Kolonnade/Agora/internal/testutil"
)

func (x *sdEnv) claimLive(t *testing.T, oneShot ...string) *sdClaim {
	t.Helper()
	body := map[string]any{"wait": 0, "kinds": []string{"live"}}
	if oneShot != nil {
		body["one_shot"] = oneShot
	}
	r := x.runner.Do("POST", "/api/v1/runner/claim", body)
	if r.Status == http.StatusNoContent {
		return nil
	}
	r.Expect(t, http.StatusOK)
	var c sdClaim
	r.JSON(t, &c)
	c.c = x.e.Bearer(c.Run.Token)
	return &c
}

// A runner with live runtimes (the claim's "live" kind, 0173, 0181) runs
// an agent in several rooms at once, and is handed a coder's next run for
// its task while one runs, to deliver into the running turn. In the same
// room anything else still waits, and a runner without live runtimes
// still gets one run of an agent at a time.
func TestLiveClaims(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	lab := x.e.Room(x.owner, "Lab")
	x.b.Do("POST", "/api/v1/rooms/"+lab.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	ka := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "A", "assignee": "@elliot", "reviewers": []string{"@dennis"}})
	el := x.want(t, "elliot", "assignment")
	el.c.Do("POST", x.path(ka)+"/claim", nil).Expect(t, http.StatusOK)

	// Chat in the same room, and in another room, while the task run runs.
	x.b.Post(x.room.Slug, "@elliot what's for lunch?")
	x.b.Post(lab.Slug, "@elliot hello from the lab")
	if c := x.claim(t); c != nil {
		t.Fatalf("a runner without live runtimes got @%s's %s run while @elliot runs", c.Run.Agent.Handle, c.Run.Reason)
	}
	c := x.claimLive(t)
	if c == nil || c.Run.Agent.Handle != "elliot" || c.Run.Room.Slug != lab.Slug {
		t.Fatalf("a live runner should get @elliot's run in the lab: %+v", c)
	}
	if again := x.claimLive(t); again != nil {
		t.Fatalf("@elliot's chat in its busy room was handed out: %s in %s", again.Run.Reason, again.Run.Room.Slug)
	}
	x.finish(t, c)

	// A message in the task's thread is the coder's task run: a live runner
	// gets it while the first runs (delivered into the turn), once.
	x.b.Do("POST", "/api/v1/rooms/"+x.room.Slug+"/messages", map[string]any{"body": "@elliot also add a test", "thread_id": ka.MessageID}).
		Expect(t, http.StatusCreated)
	if c := x.claim(t); c != nil {
		t.Fatalf("a runner without live runtimes got a second @elliot run: %s", c.Run.Reason)
	}
	d := x.claimLive(t)
	if d == nil || d.Run.Agent.Handle != "elliot" || d.Run.Room.Slug != x.room.Slug || d.Run.TaskID == nil || *d.Run.TaskID != ka.ID {
		t.Fatalf("a live runner should get the task thread's run for delivery: %+v", d)
	}
	x.b.Do("POST", "/api/v1/rooms/"+x.room.Slug+"/messages", map[string]any{"body": "@elliot and the docs", "thread_id": ka.MessageID}).
		Expect(t, http.StatusCreated)
	if e := x.claimLive(t); e != nil {
		t.Fatalf("a third run while two run in the room: %s", e.Run.Reason)
	}
	x.finish(t, d)
	x.finish(t, el)
	if next := x.claim(t); next == nil || next.Run.Agent.Handle != "elliot" {
		t.Fatalf("after both finished, the queued runs go to any runner: %+v", next)
	}
}

// A live runner that runs an agent's coder runs one-shot all the same
// (one_shot, 0187: a grant or runtime it can't run live) can't deliver a
// second coder run into a running turn: Agora keeps that coder to one run
// in the room, as for a runner without live runtimes, and the queued run
// waits for the running one. Other agents, and the coder's other rooms,
// are unaffected.
func TestLiveClaimsOneShot(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	lab := x.e.Room(x.owner, "Lab")
	x.b.Do("POST", "/api/v1/rooms/"+lab.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	ka := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "A", "assignee": "@elliot", "reviewers": []string{"@dennis"}})
	el := x.want(t, "elliot", "assignment")
	el.c.Do("POST", x.path(ka)+"/claim", nil).Expect(t, http.StatusOK)
	elliot := el.Run.Agent.ID
	if elliot == "" {
		t.Fatal("the claim has no agent id")
	}

	// A second coder run in the same room: a message in its task's thread.
	// (A second task assigned to it queues no run: its running queue run
	// takes it up, 0192.)
	newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "B", "assignee": "@elliot", "reviewers": []string{"@dennis"}})
	x.wantQueued(t, "B assigned while A's run runs")
	x.b.Do("POST", "/api/v1/rooms/"+x.room.Slug+"/messages", map[string]any{"body": "@elliot also add a test", "thread_id": ka.MessageID}).
		Expect(t, http.StatusCreated)
	if c := x.claimLive(t, elliot); c != nil {
		t.Fatalf("a runner that runs @elliot one-shot got a second coder run in the room: %s %s", c.Run.Agent.Handle, c.Run.Reason)
	}
	// In another room it still runs at once.
	x.b.Post(lab.Slug, "@elliot hello from the lab")
	c := x.claimLive(t, elliot)
	if c == nil || c.Run.Room.Slug != lab.Slug {
		t.Fatalf("@elliot's run in the lab should be handed out: %+v", c)
	}
	x.finish(t, c)
	// A runner that can deliver it live gets it.
	d := x.claimLive(t, "00000000-0000-0000-0000-000000000000")
	if d == nil || d.Run.Agent.Handle != "elliot" || d.Run.TaskID == nil || *d.Run.TaskID != ka.ID {
		t.Fatalf("a live runner should get the second coder run for delivery: %+v", d)
	}
	x.finish(t, d)
	x.finish(t, el)

	// Too many is refused.
	many := make([]string, 501)
	for i := range many {
		many[i] = elliot
	}
	x.runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0, "kinds": []string{"live"}, "one_shot": many}).Expect(t, http.StatusBadRequest)
}
