package system1_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// countingLaya forwards to laya and counts the questions System 1 asks.
func countingLaya(t *testing.T, laya *httptest.Server) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	u, _ := url.Parse(laya.URL)
	proxy := httputil.NewSingleHostReverseProxy(u)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			n.Add(1)
		}
		proxy.ServeHTTP(w, r)
	})), &n
}

// threadOfThree has gideon (a lead), elliot and tyrell each answer in a
// thread Brennan started, and returns its root. Their answers wake nobody.
func threadOfThree(t *testing.T, e *tu.Env, svc *system1.Service, brennan store.Member, rm store.Room, runner *tu.Client) store.Message {
	t.Helper()
	b := e.As(brennan)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "gideon", "runtime": "claude", "role": "Lead: plans and hands out tasks.", "mention_policy": "room"}).
		Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "gideon"}).Expect(t, http.StatusOK)
	root := b.Post(rm.Slug, "@gideon @elliot @tyrell the retry button: plan, build and design it")
	for range 3 {
		c := openClaim(t, runner)
		if c == nil {
			t.Fatal("fewer than three runs")
		}
		e.Bearer(c.Run.Token).Post(rm.Slug, "On it.", map[string]any{"thread_id": root.ID})
		finish(runner, c)
	}
	svc.Wait()
	if c := claim(t, runner); c != nil {
		t.Fatalf("an agent's thread reply woke %s", c.Run.Agent.Handle)
	}
	return root
}

// A person's mention in a thread wakes exactly the mentioned agent, with
// no System 1 call; an unmentioned reply wakes only whom Laya picks from
// the thread's agents (0104).
func TestThreadMentionWakesOnlyTheMentioned(t *testing.T) {
	inner := keywordLaya(t)
	defer inner.Close()
	laya, asks := countingLaya(t, inner)
	defer laya.Close()
	e, svc, brennan, _, rm, runner := setup(t, laya.URL)
	b := e.As(brennan)
	root := threadOfThree(t, e, svc, brennan, rm, runner)

	before := asks.Load()
	b.Post(rm.Slug, "@tyrell review it", map[string]any{"thread_id": root.ID})
	svc.Wait()
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "tyrell" || c.Run.Reason != "mention" {
		t.Fatalf("mention: %+v", c)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("the mention also woke %s (%s)", c.Run.Agent.Handle, c.Run.Reason)
	}
	if n := asks.Load() - before; n != 0 {
		t.Fatalf("System 1 was asked %d times about a person's mention", n)
	}

	// Two mentions: those two, no one else.
	b.Post(rm.Slug, "@elliot take this and send it back to @tyrell to confirm", map[string]any{"thread_id": root.ID})
	got := map[string]string{}
	for c := claim(t, runner); c != nil; c = claim(t, runner) {
		got[c.Run.Agent.Handle] = c.Run.Reason
	}
	if len(got) != 2 || got["elliot"] != "mention" || got["tyrell"] != "mention" {
		t.Fatalf("two mentions woke %v", got)
	}

	// Unmentioned: Laya picks the one that fits (code: elliot).
	b.Post(rm.Slug, "the code throws on retry, can it be fixed?", map[string]any{"thread_id": root.ID})
	svc.Wait()
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "elliot" || c.Run.Reason != "routed" {
		t.Fatalf("unmentioned: %+v", c)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("the unmentioned reply also woke %s (%s)", c.Run.Agent.Handle, c.Run.Reason)
	}
	// Not a request: nobody.
	b.Post(rm.Slug, "FYI the build is green", map[string]any{"thread_id": root.ID})
	svc.Wait()
	if c := claim(t, runner); c != nil {
		t.Fatalf("FYI woke %s (%s)", c.Run.Agent.Handle, c.Run.Reason)
	}
}

// When Laya is down (or unsure: TestUnsure), a person's unmentioned reply
// in a thread wakes the thread's starter (an agent), not everyone who
// answered there; in a task's thread, the agent working the task (0104).
func TestThreadReplyFallsBackToTheStarter(t *testing.T) {
	t.Run("down", func(t *testing.T) {
		laya := keywordLaya(t)
		u := laya.URL
		laya.Close()
		e, svc, brennan, _, rm, runner := setup(t, u)
		testStarterFallback(t, e, svc, brennan, rm, runner)
	})
	t.Run("off", func(t *testing.T) {
		// No System 1 at all: the store wakes the starter itself.
		e := tu.NewEnv(t, tu.Options{})
		brennan := e.Member("brennan")
		rm := e.Room(brennan, "Plain Room")
		b := e.As(brennan)
		for _, h := range []string{"elliot", "tyrell"} {
			b.Do("POST", "/api/v1/agents", map[string]any{"handle": h, "runtime": "claude", "mention_policy": "room"}).Expect(t, http.StatusCreated)
			b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
		}
		_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
		runner := e.Bearer(rs)
		heartbeat(t, runner, "claude")
		testStarterFallback(t, e, &system1.Service{}, brennan, rm, runner)
	})
}

// testStarterFallback: elliot starts a thread, tyrell answers in it, and
// Brennan replies without a mention: only elliot wakes, not tyrell.
func testStarterFallback(t *testing.T, e *tu.Env, svc *system1.Service, brennan store.Member, rm store.Room, runner *tu.Client) {
	t.Helper()
	b := e.As(brennan)
	b.Post(rm.Slug, "@elliot post the plan")
	c := openClaim(t, runner)
	if c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("elliot: %+v", c)
	}
	plan := e.Bearer(c.Run.Token).Post(rm.Slug, "Plan: a retry button with backoff.")
	finish(runner, c)
	b.Post(rm.Slug, "@tyrell your view?", map[string]any{"thread_id": plan.ID})
	c = openClaim(t, runner)
	if c == nil || c.Run.Agent.Handle != "tyrell" {
		t.Fatalf("tyrell: %+v", c)
	}
	e.Bearer(c.Run.Token).Post(rm.Slug, "Looks fine to me.", map[string]any{"thread_id": plan.ID})
	finish(runner, c)
	// An agent's reply in a thread an agent started still wakes the
	// starter (through the guard, where there is one): unchanged by 0104.
	if c := claim(t, runner); c != nil && c.Run.Agent.Handle != "elliot" {
		t.Fatalf("tyrell's reply woke %s", c.Run.Agent.Handle)
	}

	b.Post(rm.Slug, "what about the timeout?", map[string]any{"thread_id": plan.ID})
	svc.Wait()
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("fallback: %+v", c)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("the fallback also woke %s (%s)", c.Run.Agent.Handle, c.Run.Reason)
	}
}

// In a task's thread the fallback is the agent working the task, not the
// thread's starter (the person who announced it) or other agents there.
func TestTaskThreadReplyFallsBackToTheWorker(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Task Room")
	b := e.As(brennan)
	for _, h := range []string{"elliot", "tyrell"} {
		b.Do("POST", "/api/v1/agents", map[string]any{"handle": h, "runtime": "claude", "mention_policy": "room"}).Expect(t, http.StatusCreated)
		b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	heartbeat(t, runner, "claude")
	e.Team(brennan, rm)
	var out struct {
		Task store.Task `json:"task"`
	}
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Fix the upload retry"}).Expect(t, http.StatusCreated).JSON(t, &out)
	task := out.Task
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Set up CI"}).Expect(t, http.StatusCreated).JSON(t, &out)
	b.Post(rm.Slug, "@elliot please claim this", map[string]any{"thread_id": task.MessageID})
	c := openClaim(t, runner)
	if c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("elliot: %+v", c)
	}
	e.Bearer(c.Run.Token).Do("POST", "/api/v1/tasks/"+task.ID+"/claim", nil).Expect(t, http.StatusOK)
	// Waiting on another task (0156), it rests when the run ends.
	e.Bearer(c.Run.Token).Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"waits_on": []string{out.Task.ID}}).Expect(t, http.StatusOK)
	finish(runner, c)
	b.Post(rm.Slug, "@tyrell have a look too", map[string]any{"thread_id": task.MessageID})
	c = openClaim(t, runner)
	if c == nil || c.Run.Agent.Handle != "tyrell" {
		t.Fatalf("tyrell: %+v", c)
	}
	e.Bearer(c.Run.Token).Post(rm.Slug, "Seen it.", map[string]any{"thread_id": task.MessageID})
	finish(runner, c)
	for c := claim(t, runner); c != nil; c = claim(t, runner) {
	}

	b.Post(rm.Slug, "How is it going?", map[string]any{"thread_id": task.MessageID})
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "elliot" || c.Run.Reason != "reply" {
		t.Fatalf("task thread fallback: %+v", c)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("the task thread reply also woke %s", c.Run.Agent.Handle)
	}
}

// The hop check is on by default (0104): a new room asks System 1 at its
// hop limit.
func TestHopCheckOnByDefault(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "New Room")
	got, err := e.Store.NextHop(context.Background(), store.Post{RoomID: rm.ID}, store.DefaultLimits)
	if err != nil || !got.Check {
		t.Fatalf("hop info %+v %v", got, err)
	}
}
