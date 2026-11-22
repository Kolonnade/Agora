package api_test

import (
	"context"
	"errors"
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

// fakeLaya answers run-end questions (0060) with a set choice, or fails.
type fakeLaya struct {
	mu     sync.Mutex
	choice string
	p      float64
	err    error
	asked  int
	state  string
}

func (f *fakeLaya) set(choice string, p float64, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.choice, f.p, f.err = choice, p, err
}

func (f *fakeLaya) Ask(_ context.Context, batch map[string]system1.Prompt) (system1.Answers, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	f.state = batch["run_end"].State
	if f.err != nil {
		return nil, f.err
	}
	return system1.Answers{"run_end.next": {Type: "choice", Choice: f.choice, Probabilities: map[string]float64{f.choice: f.p}}}, nil
}

// runEndEnv is a team room (#core) with a coder (elliot), a lead (paige),
// the team's owner (brennan), a runner and a fake Laya.
type runEndEnv struct {
	e      *tu.Env
	b      *tu.Client
	owner  store.Member
	room   store.Room
	team   store.Team
	runner *tu.Client
	laya   *fakeLaya
}

type endClaim struct {
	Run struct {
		ID       string         `json:"id"`
		Token    string         `json:"token"`
		Reason   string         `json:"reason"`
		ThreadID *string        `json:"thread_id"`
		TaskID   *string        `json:"task_id"`
		Trigger  *store.Message `json:"trigger"`
		Agent    struct {
			Handle string `json:"handle"`
		} `json:"agent"`
	} `json:"run"`
}

func newRunEndEnv(t *testing.T, lim store.Limits) *runEndEnv {
	t.Helper()
	laya := &fakeLaya{}
	e := tu.NewEnv(t, tu.Options{RunEndAsk: laya, Limits: lim})
	brennan := e.Member("brennan")
	core := e.Room(brennan, "Core")
	b := e.As(brennan)
	for _, h := range []string{"elliot", "paige"} {
		createAgent(t, b, map[string]any{"handle": h, "runtime": "claude"})
		b.Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	team := e.Team(brennan, core)
	e.GrantLead("paige")
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"lead": "paige", "lull_minutes": 0}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}}).
		Expect(t, http.StatusOK)
	return &runEndEnv{e: e, b: b, owner: brennan, room: core, team: team, runner: runner, laya: laya}
}

func (x *runEndEnv) claim(t *testing.T) *endClaim {
	t.Helper()
	r := x.runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0})
	if r.Status == http.StatusNoContent {
		return nil
	}
	r.Expect(t, http.StatusOK)
	var c endClaim
	r.JSON(t, &c)
	return &c
}

// want claims the next run and checks it is handle's, for reason, on task.
func (x *runEndEnv) want(t *testing.T, handle, reason string, task store.Task) (*tu.Client, *endClaim) {
	t.Helper()
	c := x.claim(t)
	if c == nil || c.Run.Agent.Handle != handle || c.Run.Reason != reason {
		t.Fatalf("want a %s run for @%s, got %+v", reason, handle, c)
	}
	if c.Run.TaskID == nil || *c.Run.TaskID != task.ID || c.Run.ThreadID == nil || *c.Run.ThreadID != task.MessageID {
		t.Fatalf("run not on the task's thread: task %v thread %v", c.Run.TaskID, c.Run.ThreadID)
	}
	return x.e.Bearer(c.Run.Token), c
}

func (x *runEndEnv) none(t *testing.T, what string) {
	t.Helper()
	if c := x.claim(t); c != nil {
		t.Fatalf("%s: a run for @%s (%s)", what, c.Run.Agent.Handle, c.Run.Reason)
	}
}

func (x *runEndEnv) finish(t *testing.T, c *endClaim, body map[string]any) {
	t.Helper()
	if body == nil {
		body = map[string]any{"status": "done"}
	}
	x.runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", body).Expect(t, http.StatusOK)
}

// decision is what the run's end recorded.
func (x *runEndEnv) decision(t *testing.T, runID string) (action, by, why string) {
	t.Helper()
	if err := x.e.Pool.QueryRow(context.Background(), `SELECT end_action, end_by, end_reason FROM agent_runs WHERE id = $1`, runID).
		Scan(&action, &by, &why); err != nil {
		t.Fatal(err)
	}
	return
}

func (x *runEndEnv) lastLine(t *testing.T, task store.Task) (string, string) {
	t.Helper()
	var body, via string
	if err := x.e.Pool.QueryRow(context.Background(), `SELECT body, via_label FROM messages WHERE thread_id = $1 ORDER BY seq DESC LIMIT 1`,
		task.MessageID).Scan(&body, &via); err != nil {
		t.Fatal(err)
	}
	return body, via
}

func (x *runEndEnv) task(t *testing.T, id string) store.Task {
	t.Helper()
	var out taskOut
	x.b.Do("GET", "/api/v1/tasks/"+id, nil).Expect(t, http.StatusOK).JSON(t, &out)
	return out.Task
}

func (x *runEndEnv) attention(t *testing.T) int {
	t.Helper()
	var n int
	if err := x.e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM inbox WHERE member_id = $1 AND reason = 'attention'`, x.owner.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// start assigns a new task to elliot and returns elliot's first run on it,
// with the task claimed.
func (x *runEndEnv) start(t *testing.T, title string) (store.Task, *tu.Client, *endClaim) {
	t.Helper()
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": title, "assignee": "@elliot"})
	el, c := x.want(t, "elliot", "assignment", task)
	el.Do("POST", "/api/v1/tasks/"+task.ID+"/claim", nil).Expect(t, http.StatusOK)
	return task, el, c
}

// Each explicit next step leads to its action (0060): continue queues a
// continue run (and re-claims a task set back to open), review without a
// pipeline and blocked wake the lead, blocked on access also tells the
// owner, waiting and done do nothing but say so.
func TestRunEndNextSteps(t *testing.T) {
	x := newRunEndEnv(t, store.Limits{})
	path := func(k store.Task) string { return "/api/v1/tasks/" + k.ID }

	// A bad step is refused; a person's next has no run to go on.
	task, el, c := x.start(t, "Add the export")
	el.Do("PATCH", path(task), map[string]any{"next": "later maybe"}).Expect(t, http.StatusBadRequest)
	var res struct {
		Next string `json:"next"`
	}
	x.b.Do("PATCH", path(task), map[string]any{"next": "continue"}).Expect(t, http.StatusOK).JSON(t, &res)
	if res.Next != "" {
		t.Fatalf("a person's next was recorded: %q", res.Next)
	}

	// continue: a continue run of elliot in the task's thread, at once.
	el.Do("PATCH", path(task), map[string]any{"status_note": "Milestone 1 of 3 done.", "next": "continue"}).Expect(t, http.StatusOK).JSON(t, &res)
	if res.Next != "continue" {
		t.Fatalf("next not recorded: %q", res.Next)
	}
	x.finish(t, c, nil)
	if a, by, _ := x.decision(t, c.Run.ID); a != "continue" || by != "agent" {
		t.Fatalf("decision %s by %s", a, by)
	}
	if body, via := x.lastLine(t, task); via != store.RunEndLabel || !strings.Contains(body, "continuing: queued run 1 of 6") ||
		!strings.Contains(body, "Milestone 1 of 3 done.") || strings.Contains(body, "@elliot") {
		t.Fatalf("line %q via %q", body, via)
	}
	el, c = x.want(t, "elliot", "continue", task)
	if c.Run.Trigger == nil || c.Run.Trigger.Via == nil || c.Run.Trigger.Via.Label != store.RunEndLabel {
		t.Fatalf("trigger %+v", c.Run.Trigger)
	}
	x.none(t, "one continue")

	// James's case: it sets the task back to open, saying the next run
	// goes on. The task is claimed for it again and continued.
	el.Do("PATCH", path(task), map[string]any{"status": "open", "status_note": "Pausing at the run limit; next run adds the docs.", "next": "continue"}).
		Expect(t, http.StatusOK)
	x.finish(t, c, nil)
	if got := x.task(t, task.ID); got.Status != "claimed" || got.ClaimedBy == nil || *got.ClaimedBy != "elliot" {
		t.Fatalf("not re-claimed: %+v", got)
	}
	if body, _ := x.lastLine(t, task); !strings.Contains(body, "queued run 2 of 6") {
		t.Fatalf("line %q", body)
	}
	el, c = x.want(t, "elliot", "continue", task)

	// review, as the final message's last line, with no pipeline: the lead
	// is woken in the thread.
	reply := el.Post(x.room.Slug, "All three milestones are in.\n\nNext: review", map[string]any{"thread_id": task.MessageID})
	x.finish(t, c, map[string]any{"status": "done", "reply_message_id": reply.ID})
	if a, by, _ := x.decision(t, c.Run.ID); a != "review" || by != "agent" {
		t.Fatalf("decision %s by %s", a, by)
	}
	if body, _ := x.lastLine(t, task); !strings.Contains(body, "ready for review") || !strings.Contains(body, "@paige as the team's lead") {
		t.Fatalf("line %q", body)
	}
	_, pc := x.want(t, "paige", "check", task)
	x.finish(t, pc, nil) // the lead is not the task's worker: no decision
	if a, _, _ := x.decision(t, pc.Run.ID); a != "" {
		t.Fatalf("the lead's run end was decided: %s", a)
	}
	x.none(t, "the lead's run end")
	if n := x.attention(t); n != 0 {
		t.Fatalf("owner told %d times", n)
	}

	// Dennis's case: blocked on access the sandbox doesn't have. The lead is
	// woken and the owner told.
	task2, el, c := x.start(t, "Fix the flaky DB test")
	el.Do("PATCH", path(task2), map[string]any{"status": "blocked", "status_note": "Sandbox can't reach Postgres over /tmp or read .env.dev.",
		"next": "blocked: needs access to .env.dev and the Postgres socket"}).Expect(t, http.StatusOK)
	x.finish(t, c, nil)
	if body, _ := x.lastLine(t, task2); !strings.Contains(body, "blocked: needs access") || !strings.Contains(body, "@paige") || !strings.Contains(body, "has been told too") {
		t.Fatalf("line %q", body)
	}
	x.want(t, "paige", "check", task2)
	if n := x.attention(t); n != 1 {
		t.Fatalf("owner told %d times, want 1", n)
	}

	// waiting and done: a line, no run.
	task3, el, c := x.start(t, "Wait for CI")
	el.Do("PATCH", path(task3), map[string]any{"next": "waiting: on CI"}).Expect(t, http.StatusOK)
	x.finish(t, c, nil)
	if body, _ := x.lastLine(t, task3); !strings.Contains(body, "waiting: on CI. Nothing to do now") {
		t.Fatalf("line %q", body)
	}
	x.none(t, "waiting")
	x.b.Do("POST", "/api/v1/rooms/"+x.room.Slug+"/messages", map[string]any{"body": "@elliot finish it", "thread_id": task3.MessageID}).Expect(t, http.StatusCreated)
	el, c = x.want(t, "elliot", "mention", task3)
	el.Do("PATCH", path(task3), map[string]any{"status": "done", "next": "done"}).Expect(t, http.StatusOK)
	x.finish(t, c, nil)
	if a, _, _ := x.decision(t, c.Run.ID); a != "done" {
		t.Fatalf("decision %s", a)
	}
	x.none(t, "done")
	if x.laya.asked != 0 {
		t.Fatalf("Laya asked %d times about explicit steps", x.laya.asked)
	}
}

// With no step (or one that contradicts the task's status), Laya decides;
// when it is down or unsure, the lead is woken. A run handed on by its
// status, or with another run already queued, needs no decision.
func TestRunEndLaya(t *testing.T) {
	x := newRunEndEnv(t, store.Limits{})

	// Elliot's case: it stopped at its time limit, mid-way. Laya: continue.
	x.laya.set("continue", 0.9, nil)
	task, el, c := x.start(t, "Big refactor")
	el.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status_note": "Milestone 1 of ~6 done."}).Expect(t, http.StatusOK)
	x.finish(t, c, map[string]any{"status": "failed", "error": "claude timed out after 30m0s"})
	if a, by, _ := x.decision(t, c.Run.ID); a != "continue" || by != "laya" {
		t.Fatalf("decision %s by %s", a, by)
	}
	if !strings.Contains(x.laya.state, "stopped at its turn or time limit") || !strings.Contains(x.laya.state, "Milestone 1 of ~6 done.") {
		t.Fatalf("Laya's state %q", x.laya.state)
	}
	if body, _ := x.lastLine(t, task); !strings.Contains(body, "Laya: continuing") {
		t.Fatalf("line %q", body)
	}
	_, c = x.want(t, "elliot", "continue", task)

	// A contradicting step (done on a claimed task) goes to Laya; it is
	// down: the lead is woken.
	x.laya.set("", 0, errors.New("down"))
	el = x.e.Bearer(c.Run.Token)
	el.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"next": "done"}).Expect(t, http.StatusOK)
	x.finish(t, c, nil)
	if a, by, why := x.decision(t, c.Run.ID); a != "wake_pm" || by != "fallback" || !strings.Contains(why, "contradicts") {
		t.Fatalf("decision %s by %s: %s", a, by, why)
	}
	_, pc := x.want(t, "paige", "check", task)
	x.finish(t, pc, nil)

	// Unsure: the lead again.
	x.laya.set("leave", 0.3, nil)
	task2, _, c := x.start(t, "Small fix")
	x.finish(t, c, nil)
	if a, by, why := x.decision(t, c.Run.ID); a != "wake_pm" || by != "fallback" || !strings.Contains(why, "unsure") {
		t.Fatalf("decision %s by %s: %s", a, by, why)
	}
	_, pc = x.want(t, "paige", "check", task2)
	x.finish(t, pc, nil)

	// notify_owner: a line and an inbox item, nothing queued.
	x.laya.set("notify_owner", 0.8, nil)
	task3, _, c := x.start(t, "Needs a key")
	x.finish(t, c, nil)
	if body, _ := x.lastLine(t, task3); !strings.Contains(body, "it needs a person") {
		t.Fatalf("line %q", body)
	}
	if n := x.attention(t); n != 1 {
		t.Fatalf("owner told %d times", n)
	}
	x.none(t, "notify_owner")

	// leave: nothing queued; the idle check looks at the task after the
	// team's run_end_minutes (5), not its idle_minutes (30).
	x.laya.set("leave", 0.8, nil)
	task4, _, c := x.start(t, "Asked a question")
	x.finish(t, c, nil)
	x.none(t, "leave")
	ctx := context.Background()
	idle := func(after time.Duration) bool {
		t.Helper()
		ts, err := x.e.Store.IdleTeams(ctx, time.Now().Add(after))
		if err != nil {
			t.Fatal(err)
		}
		for _, tm := range ts {
			for _, k := range tm.Tasks {
				if k.ID == task4.ID {
					return k.RunEnd
				}
			}
		}
		return false
	}
	if idle(3 * time.Minute) {
		t.Fatal("rechecked after 3 minutes")
	}
	if !idle(6 * time.Minute) {
		t.Fatal("not rechecked after 6 minutes")
	}

	// Handed on by its status: no decision, no line.
	asked := x.laya.asked
	task5, el, c := x.start(t, "Ready")
	el.Do("PATCH", "/api/v1/tasks/"+task5.ID, map[string]any{"status": "needs_review"}).Expect(t, http.StatusOK)
	x.finish(t, c, nil)
	if a, by, _ := x.decision(t, c.Run.ID); a != "none" || by != "status" || x.laya.asked != asked {
		t.Fatalf("decision %s by %s, asked %d", a, by, x.laya.asked-asked)
	}
	x.none(t, "handed on")
}

// Limits (0060): the continue cap, two error ends in a row, the team
// pause and the room budget turn a continue into a lead wake or hold it.
func TestRunEndLimits(t *testing.T) {
	x := newRunEndEnv(t, store.Limits{})
	x.b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"max_continues": 2, "run_end_minutes": 5}).Expect(t, http.StatusOK)
	x.b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"max_continues": 99}).Expect(t, http.StatusBadRequest)
	cont := func(el *tu.Client, task store.Task) {
		el.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"next": "continue"}).Expect(t, http.StatusOK)
	}

	// Two continues, then the lead.
	task, el, c := x.start(t, "Long job")
	for i := 0; i < 2; i++ {
		cont(el, task)
		x.finish(t, c, nil)
		el, c = x.want(t, "elliot", "continue", task)
	}
	cont(el, task)
	x.finish(t, c, nil)
	if a, by, why := x.decision(t, c.Run.ID); a != "wake_pm" || by != "limit" || !strings.Contains(why, "2 automatic continues") {
		t.Fatalf("decision %s by %s: %s", a, by, why)
	}
	_, pc := x.want(t, "paige", "check", task)
	x.finish(t, pc, nil)

	// Two error ends in a row: the lead, not another continue.
	x.laya.set("continue", 0.9, nil)
	task2, _, c := x.start(t, "Crashy job")
	x.finish(t, c, map[string]any{"status": "failed", "error": "exit status 1"})
	if a, _, _ := x.decision(t, c.Run.ID); a != "continue" {
		t.Fatalf("first error: %s", a)
	}
	_, c = x.want(t, "elliot", "continue", task2)
	x.finish(t, c, map[string]any{"status": "failed", "error": "exit status 1"})
	if a, by, why := x.decision(t, c.Run.ID); a != "wake_pm" || by != "limit" || !strings.Contains(why, "failed 2 times") {
		t.Fatalf("second error: %s by %s: %s", a, by, why)
	}
	_, pc = x.want(t, "paige", "check", task2)
	x.finish(t, pc, nil)
}

// The room budget holds a continue: nothing is queued, and the task is
// left for the short recheck.
func TestRunEndBudget(t *testing.T) {
	x := newRunEndEnv(t, store.Limits{MaxHops: 6, RoomBudget: 1})
	cont := func(el *tu.Client, task store.Task) {
		el.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"next": "continue"}).Expect(t, http.StatusOK)
	}
	task3, el, c := x.start(t, "Budget job")
	cont(el, task3)
	x.finish(t, c, nil)
	el, c = x.want(t, "elliot", "continue", task3) // the budget's one wake
	cont(el, task3)
	x.finish(t, c, nil)
	if a, by, why := x.decision(t, c.Run.ID); a != "leave" || by != "limit" || !strings.Contains(why, "continue held") {
		t.Fatalf("budget: %s by %s: %s", a, by, why)
	}
	x.none(t, "budget")
	var mark *string
	if err := x.e.Pool.QueryRow(context.Background(), `SELECT run_end_agent_id::text FROM tasks WHERE id = $1`, task3.ID).Scan(&mark); err != nil || mark == nil {
		t.Fatalf("not marked for the recheck: %v %v", mark, err)
	}
}

// The team pause (0048) holds a continue: nothing is queued, the thread
// says why.
func TestRunEndPause(t *testing.T) {
	x := newRunEndEnv(t, store.Limits{})
	clock := useClock(x.e)
	task, el, c := x.start(t, "Before the pause")
	x.b.Do("PUT", "/api/v1/teams/"+x.team.Slug+"/instruction", map[string]any{"text": "Deploying; pause.", "pause_new_work_at": clock.Now().Add(time.Minute)}).
		Expect(t, http.StatusOK)
	clock.Add(2 * time.Minute)
	el.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"next": "continue"}).Expect(t, http.StatusOK)
	x.finish(t, c, nil)
	if a, by, why := x.decision(t, c.Run.ID); a != "leave" || by != "limit" || !strings.Contains(why, "paused") {
		t.Fatalf("decision %s by %s: %s", a, by, why)
	}
	if body, _ := x.lastLine(t, task); !strings.Contains(body, "would continue, but new work is paused") {
		t.Fatalf("line %q", body)
	}
	x.none(t, "paused")
}

// With no lead, a run end that would wake the lead tells the agent's owner
// instead, and the notice (their inbox item) links to the team's lead
// setting and says to set one (0063).
func TestRunEndNoLeadLinksLeadSetting(t *testing.T) {
	x := newRunEndEnv(t, store.Limits{})
	x.b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"lead": ""}).Expect(t, http.StatusOK)
	task, el, c := x.start(t, "Add the import")
	reply := el.Post(x.room.Slug, "The import is in.\n\nNext: review", map[string]any{"thread_id": task.MessageID})
	before := x.attention(t)
	x.finish(t, c, map[string]any{"status": "done", "reply_message_id": reply.ID})
	if a, _, why := x.decision(t, c.Run.ID); a != "notify_owner" || !strings.Contains(why, "(no lead)") {
		t.Fatalf("decision %s (%s)", a, why)
	}
	body, via := x.lastLine(t, task)
	if via != store.RunEndLabel || !strings.Contains(body, "no lead to wake") || !strings.Contains(body, "[set one](/teams/"+x.team.Slug+"#s-team-lead)") {
		t.Fatalf("line %q via %q", body, via)
	}
	if x.attention(t) != before+1 {
		t.Fatal("the owner has no inbox item")
	}
	x.none(t, "no lead")
}
