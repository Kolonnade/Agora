package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// Status-driven tasks (0152–0158, docs/status-driven-tasks.md). The team
// is #core: a lead (gideon), three coders (elliot, james, dennis), joey
// (an agent on the team that never works its tasks), the owner (brennan)
// and a runner. No model is configured anywhere: every wake is a rule.
type sdEnv struct {
	e      *tu.Env
	b      *tu.Client
	owner  store.Member
	room   store.Room
	team   store.Team
	runner *tu.Client
}

func newSDEnv(t *testing.T, opts tu.Options) *sdEnv {
	t.Helper()
	e := tu.NewEnv(t, opts)
	brennan := e.Member("brennan")
	core := e.Room(brennan, "Core")
	b := e.As(brennan)
	for _, h := range []string{"gideon", "elliot", "james", "dennis", "joey"} {
		createAgent(t, b, map[string]any{"handle": h, "runtime": "claude"})
		b.Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	team := e.Team(brennan, core)
	e.GrantLead("gideon")
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"lead": "gideon", "lull_minutes": 0}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}}).
		Expect(t, http.StatusOK)
	return &sdEnv{e: e, b: b, owner: brennan, room: core, team: team, runner: runner}
}

func (x *sdEnv) path(k store.Task) string { return "/api/v1/tasks/" + k.ID }

func (x *sdEnv) task(t *testing.T, id string) store.Task {
	t.Helper()
	var out taskOut
	x.b.Do("GET", "/api/v1/tasks/"+id, nil).Expect(t, http.StatusOK).JSON(t, &out)
	return out.Task
}

// queued are the queued runs, as "handle reason" (with ":<task title>"
// for a run on a task), oldest first.
func (x *sdEnv) queued(t *testing.T) []string {
	t.Helper()
	rows, err := x.e.Pool.Query(context.Background(), `SELECT m.handle || ' ' || x.reason || COALESCE(':' || k.title, '')
		FROM agent_runs x JOIN members m ON m.id = x.agent_id LEFT JOIN tasks k ON k.id = x.task_id
		WHERE x.status = 'queued' ORDER BY x.created_at, x.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// sdClaim is a claimed run.
type sdClaim struct {
	Run struct {
		ID       string         `json:"id"`
		Token    string         `json:"token"`
		Reason   string         `json:"reason"`
		ThreadID *string        `json:"thread_id"`
		TaskID   *string        `json:"task_id"`
		Trigger  *store.Message `json:"trigger"`
		Agent    struct {
			ID     string `json:"id"`
			Handle string `json:"handle"`
		} `json:"agent"`
		Room struct {
			Slug string `json:"slug"`
		} `json:"room"`
	} `json:"run"`
	c *tu.Client
}

func (x *sdEnv) claim(t *testing.T) *sdClaim {
	t.Helper()
	r := x.runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0})
	if r.Status == http.StatusNoContent {
		return nil
	}
	r.Expect(t, http.StatusOK)
	var c sdClaim
	r.JSON(t, &c)
	c.c = x.e.Bearer(c.Run.Token)
	return &c
}

// want claims the next run and checks it is handle's, for reason.
func (x *sdEnv) want(t *testing.T, handle, reason string) *sdClaim {
	t.Helper()
	c := x.claim(t)
	if c == nil || c.Run.Agent.Handle != handle || c.Run.Reason != reason {
		got := "none"
		if c != nil {
			got = c.Run.Agent.Handle + " " + c.Run.Reason
		}
		t.Fatalf("want a %s run for @%s, got %s (queued %v)", reason, handle, got, x.queued(t))
	}
	return c
}

func (x *sdEnv) finish(t *testing.T, c *sdClaim) {
	t.Helper()
	x.runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
}

// messages counts the messages in a task's thread.
func (x *sdEnv) messages(t *testing.T, k store.Task) int {
	t.Helper()
	var n int
	if err := x.e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM messages WHERE thread_id = $1`, k.MessageID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A task names its reviewers when assigned; its coder picks one at
// needs_review, and each wrong pick is refused with a clear error (0152).
func TestTaskReviewer(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	x.e.Member("casey") // not in the room

	// Reviewers must be on the team and in the room.
	x.b.Do("POST", "/api/v1/tasks", map[string]any{"room": x.room.Slug, "title": "Bad", "assignee": "@elliot", "reviewers": []string{"@casey"}}).
		Expect(t, http.StatusBadRequest)
	k := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Export", "assignee": "@elliot", "reviewers": []string{"@dennis", "@james"}})
	if strings.Join(k.Reviewers, ",") != "dennis,james" || k.Reviewer != nil {
		t.Fatalf("reviewers %v reviewer %v", k.Reviewers, k.Reviewer)
	}
	el := x.want(t, "elliot", "assignment").c
	el.Do("POST", x.path(k)+"/claim", nil).Expect(t, http.StatusOK)

	refused := func(body map[string]any, code string) {
		t.Helper()
		r := el.Do("PATCH", x.path(k), body).Expect(t, http.StatusBadRequest)
		if !strings.Contains(string(r.Body), code) {
			t.Fatalf("want %s, got %s", code, r.Body)
		}
	}
	refused(map[string]any{"status": "needs_review"}, "reviewer_required")
	refused(map[string]any{"status": "needs_review", "reviewer": "@elliot"}, "reviewer_is_coder")
	refused(map[string]any{"status": "needs_review", "reviewer": "@casey"}, "unknown_reviewer")
	refused(map[string]any{"status": "needs_review", "reviewer": "@joey"}, "reviewer_not_allowed")
	if got := x.task(t, k.ID); got.Status != "claimed" {
		t.Fatalf("a refused change went through: %s", got.Status)
	}
	var out taskOut
	el.Do("PATCH", x.path(k), map[string]any{"status": "needs_review", "reviewer": "@dennis"}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Task.Reviewer == nil || *out.Task.Reviewer != "dennis" || out.Task.Assignee == nil || *out.Task.Assignee != "elliot" {
		t.Fatalf("reviewer %v assignee %v", out.Task.Reviewer, out.Task.Assignee)
	}
	// list_tasks shows it.
	var list struct {
		Tasks []store.Task `json:"tasks"`
	}
	x.b.Do("GET", "/api/v1/tasks?team="+x.team.Slug, nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Tasks) != 1 || list.Tasks[0].Reviewer == nil || *list.Tasks[0].Reviewer != "dennis" {
		t.Fatalf("list %+v", list.Tasks)
	}
	// Back for changes, then to review again: the reviewer is kept.
	x.b.Do("PATCH", x.path(k), map[string]any{"status": "changes_requested"}).Expect(t, http.StatusOK)
	el.Do("PATCH", x.path(k), map[string]any{"status": "needs_review"}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Task.Reviewer == nil || *out.Task.Reviewer != "dennis" {
		t.Fatalf("reviewer not kept: %v", out.Task.Reviewer)
	}

	// No reviewers named: any member in the room but the coder; none at
	// all is fine (the project doesn't review).
	k2 := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Docs", "assignee": "@james"})
	x.b.Do("PATCH", x.path(k2), map[string]any{"status": "claimed"}).Expect(t, http.StatusOK)
	x.b.Do("PATCH", x.path(k2), map[string]any{"status": "needs_review", "reviewer": "@james"}).Expect(t, http.StatusBadRequest)
	x.b.Do("PATCH", x.path(k2), map[string]any{"status": "needs_review", "reviewer": "@joey"}).Expect(t, http.StatusOK)
	k3 := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Typo", "assignee": "@james"})
	x.b.Do("PATCH", x.path(k3), map[string]any{"status": "needs_review"}).Expect(t, http.StatusOK)
	// The lead (or a person) changes the allowed reviewers.
	x.b.Do("PATCH", x.path(k3), map[string]any{"reviewers": []string{"@dennis"}}).Expect(t, http.StatusOK).JSON(t, &out)
	if strings.Join(out.Task.Reviewers, ",") != "dennis" {
		t.Fatalf("reviewers %v", out.Task.Reviewers)
	}
}

// wantQueued checks the queued runs are exactly these ("handle reason" or
// "handle reason:task title").
func (x *sdEnv) wantQueued(t *testing.T, what string, want ...string) {
	t.Helper()
	got := x.queued(t)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("%s: queued %q, want %q", what, got, want)
	}
}

func (x *sdEnv) patch(t *testing.T, c *tu.Client, k store.Task, body map[string]any) store.Task {
	t.Helper()
	var out taskOut
	c.Do("PATCH", x.path(k), body).Expect(t, http.StatusOK).JSON(t, &out)
	return out.Task
}

func (x *sdEnv) attention(t *testing.T) int {
	t.Helper()
	var n int
	if err := x.e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM inbox WHERE member_id = $1 AND reason = 'attention'`, x.owner.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// wantTaskRun checks a claimed run is on task k, in its thread, with the
// change as its request (no message).
func wantTaskRun(t *testing.T, c *sdClaim, k store.Task, body string) {
	t.Helper()
	if c.Run.TaskID == nil || *c.Run.TaskID != k.ID || c.Run.ThreadID == nil || *c.Run.ThreadID != k.MessageID {
		t.Fatalf("run not on the task's thread: task %v thread %v", c.Run.TaskID, c.Run.ThreadID)
	}
	if c.Run.Trigger == nil || c.Run.Trigger.ID != "" || c.Run.Trigger.Via == nil || c.Run.Trigger.Via.Label != api.WakeLabel ||
		!strings.Contains(c.Run.Trigger.Body, body) {
		t.Fatalf("request %+v, want one saying %q", c.Run.Trigger, body)
	}
}

// Each status change wakes exactly one member by a fixed rule, with a run
// on the task and no message posted (0153). No model is configured.
func TestStatusWakes(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	k := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Export", "assignee": "@elliot", "reviewers": []string{"@dennis"}})
	x.wantQueued(t, "assigned", "elliot assignment:Export")
	el := x.want(t, "elliot", "assignment")
	el.c.Do("POST", x.path(k)+"/claim", nil).Expect(t, http.StatusOK)
	x.wantQueued(t, "claimed")
	msgs := x.messages(t, k)

	// needs_review: the reviewer.
	x.patch(t, el.c, k, map[string]any{"status": "needs_review", "reviewer": "@dennis", "status_note": "Export done on agent/elliot/export."})
	x.wantQueued(t, "needs_review", "dennis status:Export")
	x.finish(t, el) // it changed the status: nothing more
	x.wantQueued(t, "coder's run end", "dennis status:Export")
	dv := x.want(t, "dennis", "status")
	wantTaskRun(t, dv, k, "Status → needs_review")
	// in_review: nobody.
	x.patch(t, dv.c, k, map[string]any{"status": "in_review"})
	x.wantQueued(t, "in_review")
	// changes_requested: the coder.
	x.patch(t, dv.c, k, map[string]any{"status": "changes_requested"})
	x.wantQueued(t, "changes_requested", "elliot status:Export")
	x.finish(t, dv)
	el = x.want(t, "elliot", "status")
	wantTaskRun(t, el, k, "Changes were requested")
	x.patch(t, el.c, k, map[string]any{"status": "needs_review"})
	x.finish(t, el)
	dv = x.want(t, "dennis", "status")
	// approved: the coder, to merge.
	x.patch(t, dv.c, k, map[string]any{"status": "approved"})
	x.wantQueued(t, "approved", "elliot status:Export")
	x.finish(t, dv)
	el = x.want(t, "elliot", "status")
	wantTaskRun(t, el, k, "approved")
	// done: the team's last unfinished task, so the lead is woken once, at
	// the top level of the team's room, to close out (0177). A task done
	// while others remain wakes nobody (TestLeadWakes).
	x.patch(t, el.c, k, map[string]any{"status": "done"})
	x.wantQueued(t, "done", "gideon queue")
	x.finish(t, el)
	x.wantQueued(t, "done, coder's run end", "gideon queue")
	if n := x.messages(t, k); n != msgs {
		t.Fatalf("%d messages were posted in the task's thread", n-msgs)
	}
	gd := x.want(t, "gideon", "queue")
	if gd.Run.TaskID != nil || gd.Run.ThreadID != nil || gd.Run.Trigger == nil || !strings.Contains(gd.Run.Trigger.Body, "the project is finished") ||
		!strings.Contains(gd.Run.Trigger.Body, "**Free coders:** elliot.") || !strings.Contains(gd.Run.Trigger.Body, "- joey: no task of the team yet") {
		t.Fatalf("lead's run %+v", gd.Run)
	}

	// The lead cancelling a task wakes nobody: it made the change (and a
	// task it creates wakes nobody either).
	var out taskOut
	gd.c.Do("POST", "/api/v1/tasks", map[string]any{"room": x.room.Slug, "title": "Dropped"}).Expect(t, http.StatusCreated).JSON(t, &out)
	x.wantQueued(t, "lead created")
	x.patch(t, gd.c, out.Task, map[string]any{"status": "cancelled"})
	x.wantQueued(t, "lead cancelled")
	// A lead that sets done on its own task is not woken.
	k3 := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Lead's own", "assignee": "@gideon"})
	x.wantQueued(t, "assigned to the lead", "gideon assignment:Lead's own")
	x.patch(t, gd.c, k3, map[string]any{"status": "done"})
	x.wantQueued(t, "lead's own done", "gideon assignment:Lead's own")
	x.finish(t, gd)
	x.finish(t, x.want(t, "gideon", "assignment"))
	x.wantQueued(t, "lead's runs ended")

	// blocked: the owner is told at once, and the lead woken.
	k4 := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Needs a key", "assignee": "@james"})
	jm := x.want(t, "james", "assignment")
	before := x.attention(t)
	x.patch(t, jm.c, k4, map[string]any{"status": "blocked", "status_note": "Needs the staging API key."})
	if x.attention(t) != before+1 {
		t.Fatal("the owner was not told")
	}
	x.wantQueued(t, "blocked", "gideon queue")
	x.finish(t, jm)
	x.finish(t, x.want(t, "gideon", "queue"))

	// Two new tasks close together: one lead wake, naming both; done
	// while the blocked task remains, they wake nobody.
	k5 := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Five"})
	k6 := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Six"})
	x.wantQueued(t, "two new", "gideon queue")
	x.patch(t, x.b, k5, map[string]any{"status": "done"})
	x.patch(t, x.b, k6, map[string]any{"status": "done"})
	x.wantQueued(t, "two done", "gideon queue")
	if gd = x.want(t, "gideon", "queue"); !strings.Contains(gd.Run.Trigger.Body, `New task "Five"`) || !strings.Contains(gd.Run.Trigger.Body, `New task "Six"`) {
		t.Fatalf("lead's request %q", gd.Run.Trigger.Body)
	}
}

func (x *sdEnv) decision(t *testing.T, runID string) (action, by, why string) {
	t.Helper()
	if err := x.e.Pool.QueryRow(context.Background(), `SELECT end_action, end_by, end_reason FROM agent_runs WHERE id = $1`, runID).
		Scan(&action, &by, &why); err != nil {
		t.Fatal(err)
	}
	return
}

func (x *sdEnv) finishWith(t *testing.T, c *sdClaim, body map[string]any) {
	t.Helper()
	x.runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", body).Expect(t, http.StatusOK)
}

// age makes task k and its runs look minutes old, as the sweep sees them.
func (x *sdEnv) age(t *testing.T, k store.Task, minutes int) {
	t.Helper()
	ctx := context.Background()
	if _, err := x.e.Pool.Exec(ctx, `UPDATE tasks SET updated_at = updated_at - make_interval(mins => $2) WHERE id = $1`, k.ID, minutes); err != nil {
		t.Fatal(err)
	}
	if _, err := x.e.Pool.Exec(ctx, `UPDATE agent_runs SET finished_at = finished_at - make_interval(mins => $2) WHERE task_id = $1`, k.ID, minutes); err != nil {
		t.Fatal(err)
	}
}

// The resting rule (0154): a task left in an active status with nothing
// queued wakes its owner once more, then is set blocked and its owner
// told. A run that ends without changing the status keeps its own next
// step (continue, retries), by rule only. No model is configured.
func TestRestingRule(t *testing.T) {
	x := newSDEnv(t, tu.Options{})

	// Claimed, then the run ends with no next step: woken once more.
	k := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Half done", "assignee": "@elliot"})
	el := x.want(t, "elliot", "assignment")
	x.patch(t, el.c, k, map[string]any{"status": "claimed", "status_note": "Parser done; tests next."})
	x.finish(t, el)
	if a, by, _ := x.decision(t, el.Run.ID); a != "continue" || by != "rule" {
		t.Fatalf("decision %s by %s", a, by)
	}
	x.wantQueued(t, "left claimed", "elliot continue:Half done")
	el = x.want(t, "elliot", "continue")
	wantTaskRun(t, el, k, "still claimed")
	if !strings.Contains(el.Run.Trigger.Body, "Parser done; tests next.") {
		t.Fatalf("request %q", el.Run.Trigger.Body)
	}
	// It ends like that again: blocked, the owner told, the lead woken.
	before := x.attention(t)
	x.finish(t, el)
	if a, by, _ := x.decision(t, el.Run.ID); a != "blocked" || by != "rule" {
		t.Fatalf("decision %s by %s", a, by)
	}
	got := x.task(t, k.ID)
	if got.Status != "blocked" || got.StatusNote != store.StoppedPrefix+"Parser done; tests next." {
		t.Fatalf("task %s %q", got.Status, got.StatusNote)
	}
	if x.attention(t) != before+1 {
		t.Fatal("the owner was not told")
	}
	x.wantQueued(t, "blocked by the rule", "gideon queue")
	x.finish(t, x.want(t, "gideon", "queue"))

	// next: continue queues another run, up to the team's max_continues,
	// then the task is blocked.
	x.b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"max_continues": 1}).Expect(t, http.StatusOK)
	k2 := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Long job", "assignee": "@elliot"})
	el = x.want(t, "elliot", "assignment")
	el.c.Do("POST", x.path(k2)+"/claim", nil).Expect(t, http.StatusOK)
	x.finish(t, el) // changed open → claimed, nothing next: woken once more
	el = x.want(t, "elliot", "continue")
	x.patch(t, el.c, k2, map[string]any{"next": "continue", "status_note": "Step 1 of 3."})
	x.finish(t, el)
	if a, by, _ := x.decision(t, el.Run.ID); a != "continue" || by != "agent" {
		t.Fatalf("decision %s by %s", a, by)
	}
	el = x.want(t, "elliot", "continue")
	wantTaskRun(t, el, k2, "Step 1 of 3.")
	x.patch(t, el.c, k2, map[string]any{"next": "continue"})
	x.finish(t, el)
	if a, by, why := x.decision(t, el.Run.ID); a != "blocked" || by != "limit" || !strings.Contains(why, "1 automatic continues") {
		t.Fatalf("decision %s by %s: %s", a, by, why)
	}
	if got := x.task(t, k2.ID); got.Status != "blocked" {
		t.Fatalf("task %s", got.Status)
	}
	x.finish(t, x.want(t, "gideon", "queue"))

	// A failed run is retried once; failing again blocks the task.
	x.b.Do("PATCH", "/api/v1/teams/"+x.team.Slug, map[string]any{"max_continues": 6}).Expect(t, http.StatusOK)
	k3 := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Crashy", "assignee": "@james"})
	jm := x.want(t, "james", "assignment")
	jm.c.Do("POST", x.path(k3)+"/claim", nil).Expect(t, http.StatusOK)
	x.finish(t, jm)
	jm = x.want(t, "james", "continue")
	x.finishWith(t, jm, map[string]any{"status": "failed", "error": "exit status 1"})
	if a, by, _ := x.decision(t, jm.Run.ID); a != "continue" || by != "rule" {
		t.Fatalf("first failure: %s by %s", a, by)
	}
	jm = x.want(t, "james", "continue")
	wantTaskRun(t, jm, k3, "failed")
	x.finishWith(t, jm, map[string]any{"status": "failed", "error": "exit status 1"})
	if a, by, why := x.decision(t, jm.Run.ID); a != "blocked" || by != "limit" || !strings.Contains(why, "failed 2 times") {
		t.Fatalf("second failure: %s by %s: %s", a, by, why)
	}
	x.finish(t, x.want(t, "gideon", "queue"))
	x.wantQueued(t, "after the failures")

	// A run that could not start (0196) is not retried: the task is
	// blocked with the runner's error as its note, and the lead is woken.
	k6 := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "No Belfry", "assignee": "@james"})
	jm = x.want(t, "james", "assignment")
	x.finishWith(t, jm, map[string]any{"status": "failed",
		"error": "could not start: starting the live claude runtime: creating a Belfry terminal for kolo runtime-host: dial unix /x/belfry.sock: connect: no such file or directory"})
	if a, by, why := x.decision(t, jm.Run.ID); a != "blocked" || by != "rule" || !strings.Contains(why, "could not start") {
		t.Fatalf("start failure: %s by %s: %s", a, by, why)
	}
	if got := x.task(t, k6.ID); got.Status != "blocked" || !strings.Contains(got.StatusNote, "belfry.sock: connect: no such file or directory") ||
		!strings.Contains(got.StatusNote, "not the task") {
		t.Fatalf("task after a start failure: %s %q", got.Status, got.StatusNote)
	}
	x.finish(t, x.want(t, "gideon", "queue"))
	x.wantQueued(t, "after the start failure: no retry")

	// The sweep: an assigned task whose wake was lost is woken within a
	// minute; done and blocked tasks never are.
	k4 := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Lost wake", "assignee": "@dennis"})
	if _, err := x.e.Pool.Exec(context.Background(), `UPDATE agent_runs SET status = 'failed', finished_at = now(), error = 'lost' WHERE task_id = $1`, k4.ID); err != nil {
		t.Fatal(err)
	}
	k5 := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Finished", "assignee": "@dennis"})
	x.patch(t, x.b, k5, map[string]any{"status": "done"})
	if _, err := x.e.Pool.Exec(context.Background(), `UPDATE agent_runs SET status = 'failed', finished_at = now() WHERE status = 'queued'`); err != nil {
		t.Fatal(err)
	}
	lulls := &system1.Lulls{Store: x.e.Store}
	ctx := context.Background()
	if rs, err := lulls.RestTick(ctx); err != nil || len(rs) != 0 {
		t.Fatalf("swept within the minute: %+v %v", rs, err)
	}
	for _, kk := range []store.Task{k, k2, k3, k4, k5} {
		x.age(t, kk, 2)
	}
	rs, err := lulls.RestTick(ctx)
	if err != nil || len(rs) != 1 || rs[0].TaskID != k4.ID || rs[0].Outcome != store.RestWoken {
		t.Fatalf("sweep %+v %v", rs, err)
	}
	x.wantQueued(t, "swept", "dennis continue:Lost wake")
	if rs, err := lulls.RestTick(ctx); err != nil || len(rs) != 0 {
		t.Fatalf("swept again: %+v %v", rs, err)
	}
}

// Less noise in task threads (0155): a status note is kept on the task
// only; an agent's reply in a task's thread wakes only whom it mentions,
// not the lead who started it; no timed dispatch check is posted; agents
// that never worked a task of the team are not free.
func TestTaskThreadNoise(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	// The lead hands out a task (its announcement starts the thread).
	k := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Seed", "assignee": "@gideon"})
	gd := x.want(t, "gideon", "assignment")
	var out taskOut
	gd.c.Do("POST", "/api/v1/tasks", map[string]any{"room": x.room.Slug, "title": "Import", "assignee": "@elliot"}).Expect(t, http.StatusCreated).JSON(t, &out)
	k2 := out.Task
	el := x.want(t, "elliot", "assignment")
	el.c.Do("POST", x.path(k2)+"/claim", nil).Expect(t, http.StatusOK)
	msgs := x.messages(t, k2)
	x.patch(t, el.c, k2, map[string]any{"status_note": "Reading the CSV spec."})
	if x.messages(t, k2) != msgs {
		t.Fatal("a status note was posted")
	}
	// The coder replies in the lead's task thread: the lead is not woken.
	el.c.Post(x.room.Slug, "Found the CSV spec; starting now.", map[string]any{"thread_id": k2.MessageID})
	x.wantQueued(t, "coder's reply")
	// Mentioning the lead does wake it.
	el.c.Post(x.room.Slug, "@gideon which delimiter?", map[string]any{"thread_id": k2.MessageID})
	x.wantQueued(t, "coder's mention", "gideon mention")
	x.finish(t, gd)
	x.finish(t, el)
	_ = k

	// No dispatch check: the minute's checks post nothing; joey, who
	// never worked a task of the team, is not free.
	lulls := &system1.Lulls{Store: x.e.Store}
	if _, err := lulls.RestTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := x.e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM messages WHERE via_label = $1`, store.DispatchLabel).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d dispatch checks (%v)", n, err)
	}
	q, err := x.e.Store.TeamLeadQueue(context.Background(), x.team.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range q.Free {
		if h == "joey" || h == "gideon" || h == "james" {
			t.Fatalf("free %v", q.Free)
		}
	}
}

// A task waits on another (0156): it rests while that is not done, its
// coder is woken when it is, and a cycle is refused.
func TestTaskWaitsOn(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	ka := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Schema", "assignee": "@elliot", "issue": "0002"})
	el := x.want(t, "elliot", "assignment")
	el.c.Do("POST", x.path(ka)+"/claim", nil).Expect(t, http.StatusOK)
	kb := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Queries", "assignee": "@james"})
	jm := x.want(t, "james", "assignment")
	jm.c.Do("POST", x.path(kb)+"/claim", nil).Expect(t, http.StatusOK)

	// next "waiting: #0002" sets waits_on; waiting on itself or a cycle is
	// refused, and so is a reference to no task.
	got := x.patch(t, jm.c, kb, map[string]any{"next": "waiting: on #0002 for the schema", "status_note": "Needs the schema."})
	if len(got.WaitsOn) != 1 || got.WaitsOn[0] != ka.ID {
		t.Fatalf("waits_on %v", got.WaitsOn)
	}
	jm.c.Do("PATCH", x.path(kb), map[string]any{"waits_on": []string{kb.ID[:8]}}).Expect(t, http.StatusBadRequest)
	el.c.Do("PATCH", x.path(ka), map[string]any{"waits_on": []string{kb.ID[:8]}}).Expect(t, http.StatusBadRequest)
	el.c.Do("PATCH", x.path(ka), map[string]any{"waits_on": []string{"#0999"}}).Expect(t, http.StatusBadRequest)
	x.finish(t, jm)
	x.wantQueued(t, "waiting rests")
	// The sweep leaves it too.
	x.age(t, kb, 2)
	if rs, err := (&system1.Lulls{Store: x.e.Store}).RestTick(context.Background()); err != nil || len(rs) != 0 {
		t.Fatalf("sweep %+v %v", rs, err)
	}

	// A is done: B's coder gets one run; the lead isn't woken (0177).
	x.patch(t, el.c, ka, map[string]any{"status": "done"})
	x.wantQueued(t, "dependency done", "james continue:Queries")
	jm = x.want(t, "james", "continue")
	wantTaskRun(t, jm, kb, "which this task waits on, is done")
}

// A task that combines several issues (0163) names them in its title.
// Waiting on one of them resolves to it once the per-issue task it
// replaced is cancelled; while both are live the reference is ambiguous.
func TestTaskWaitsOnCombinedTask(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	single := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Schema", "issue": "0003"})
	combined := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "#0003 #0004 Schema and migration",
		"body": "Issues, in order:\n1. #0003 — Schema\n2. #0004 — Migration"})
	later := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Queries"})
	x.b.Do("PATCH", x.path(later), map[string]any{"waits_on": []string{"#0003"}}).Expect(t, http.StatusBadRequest)
	x.patch(t, x.b, single, map[string]any{"status": "cancelled", "note": "combined into " + combined.ID[:8]})
	for _, ref := range []string{"#0003", "#0004"} {
		got := x.patch(t, x.b, later, map[string]any{"waits_on": []string{ref}})
		if len(got.WaitsOn) != 1 || got.WaitsOn[0] != combined.ID {
			t.Fatalf("waits_on %s: %v, want the combined task %s", ref, got.WaitsOn, combined.ID)
		}
	}
}

// An assignment always queues a run for its task (0157): neither System
// 1's guard (which may drop a wake it judges not a hand-off) nor the
// room's budget for agents waking agents holds it.
func TestAssignmentAlwaysRuns(t *testing.T) {
	holdAll := func(_ context.Context, p store.Post) store.Post {
		p.Hold = map[string]bool{}
		if p.Assign != "" && p.KeyID != "" { // an agent's post; a person's passes the guard
			p.Hold[p.Assign] = true // judged "not a hand-off": dropped without a reason
		}
		return p
	}
	x := newSDEnv(t, tu.Options{Guard: holdAll, Limits: store.Limits{MaxHops: 6, RoomBudget: 1}})
	// The lead's own run uses up the room's budget.
	x.newTaskAsLead(t, "Seed")
	gd := x.want(t, "gideon", "assignment")
	gd.c.Post(x.room.Slug, "@joey hello")
	x.wantQueued(t, "budget used", "joey mention")
	// Created assigned, by the lead: queued.
	var out taskOut
	gd.c.Do("POST", "/api/v1/tasks", map[string]any{"room": x.room.Slug, "title": "#0010 Report", "assignee": "@elliot"}).Expect(t, http.StatusCreated).JSON(t, &out)
	x.wantQueued(t, "created assigned", "joey mention", "elliot assignment:#0010 Report")
	// Assigned later: queued.
	gd.c.Do("POST", "/api/v1/tasks", map[string]any{"room": x.room.Slug, "title": "Later"}).Expect(t, http.StatusCreated).JSON(t, &out)
	x.patch(t, gd.c, out.Task, map[string]any{"assignee": "@james"})
	x.wantQueued(t, "assigned", "joey mention", "elliot assignment:#0010 Report", "james assignment:Later")
}

// newTaskAsLead assigns the lead a task from the owner, so it has a run.
func (x *sdEnv) newTaskAsLead(t *testing.T, title string) store.Task {
	t.Helper()
	return newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": title, "assignee": "@gideon"})
}
