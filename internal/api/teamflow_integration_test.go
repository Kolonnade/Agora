package api_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestScriptedTeam (0158) runs a lead and three coders through ten tasks
// with no model anywhere: scripted agents act on each run the way the
// instructions tell them, through assign, review, changes, approve, done,
// blocked and a dependency. After every step:
//
//   - a status change woke exactly the member it is for (the reviewer at
//     needs_review, the coder at changes_requested and approved, nobody at
//     claimed and in_review), and the lead has one queued wake after
//     blocked, but none for a task done (0177);
//   - a coder whose run ended with its queue empty while tasks wait
//     unassigned has the lead woken for it (0177);
//   - no task breaks the resting rule (0154);
//
// and at the end every task is done except the blocked one, and nothing
// but the announcements and assignment notices was posted.
func TestScriptedTeam(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	ctx := context.Background()
	coders := []string{"elliot", "james", "dennis"}
	var tasks []store.Task
	for i := 1; i <= 10; i++ {
		tasks = append(tasks, newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": fmt.Sprintf("Task %02d", i), "issue": fmt.Sprintf("%04d", i)}))
	}
	byTitle := func(title string) store.Task {
		for _, k := range tasks {
			if k.Title == title {
				return k
			}
		}
		t.Fatalf("no task %q", title)
		return store.Task{}
	}
	blocked := byTitle("Task 04") // its coder can't go on
	changes := byTitle("Task 03") // sent back for changes once
	dep := byTitle("Task 02")     // waits on Task 08
	depOn := byTitle("Task 08")
	sentBack := map[string]bool{}
	waited := false

	runsOf := func() map[string]bool {
		rows, err := x.e.Pool.Query(ctx, `SELECT id::text FROM agent_runs`)
		if err != nil {
			t.Fatal(err)
		}
		ids, err := collectStrings(rows)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, id := range ids {
			m[id] = true
		}
		return m
	}
	// newRuns are the runs added since before, as "handle reason".
	newRuns := func(before map[string]bool) []string {
		rows, err := x.e.Pool.Query(ctx, `SELECT x.id::text, m.handle || ' ' || x.reason FROM agent_runs x JOIN members m ON m.id = x.agent_id ORDER BY x.created_at`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var id, s string
			if err := rows.Scan(&id, &s); err != nil {
				t.Fatal(err)
			}
			if !before[id] {
				out = append(out, s)
			}
		}
		return out
	}
	leadQueued := func() int {
		var n int
		if err := x.e.Pool.QueryRow(ctx, `SELECT count(*) FROM agent_runs x JOIN members m ON m.id = x.agent_id
			WHERE m.handle = 'gideon' AND x.reason = 'queue' AND x.status = 'queued'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// set changes a task's status as c and checks whom it woke.
	set := func(c *sdClaim, k store.Task, body map[string]any, wantWoken ...string) store.Task {
		t.Helper()
		before := runsOf()
		out := x.patch(t, c.c, k, body)
		got := newRuns(before)
		st, _ := body["status"].(string)
		switch st {
		case "blocked":
			if n := leadQueued(); n != 1 {
				t.Fatalf("%s %s: the lead has %d queued wakes (new runs %v)", k.Title, st, n, got)
			}
			got = slices.DeleteFunc(got, func(s string) bool { return s == "gideon queue" })
		case "done", "cancelled":
			// Not the lead (0177): the blocked task keeps the project open.
		}
		if strings.Join(got, ",") != strings.Join(wantWoken, ",") {
			t.Fatalf("%s → %s by %s woke %v, want %v", k.Title, st, c.Run.Agent.Handle, got, wantWoken)
		}
		return out
	}
	checkRule := func(when string) {
		t.Helper()
		ids, err := x.e.Store.TasksBreakingRule(ctx, x.team.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) > 0 {
			t.Fatalf("%s: tasks break the resting rule: %v (queued %v)", when, ids, x.queued(t))
		}
	}
	reviewerFor := func(coder string) string {
		i := slices.Index(coders, coder)
		return coders[(i+1)%len(coders)]
	}
	current := func(k store.Task) store.Task { return x.task(t, k.ID) }

	// The lead: give each free coder one open task, oldest first, naming
	// the reviewers (the other coders).
	lead := func(c *sdClaim, free []string) {
		var list struct {
			Tasks []store.Task `json:"tasks"`
		}
		x.b.Do("GET", "/api/v1/tasks?team="+x.team.Slug+"&status=open", nil).Expect(t, http.StatusOK).JSON(t, &list)
		slices.SortFunc(list.Tasks, func(a, b store.Task) int { return strings.Compare(a.Title, b.Title) })
		for _, k := range list.Tasks {
			if len(free) == 0 || k.Assignee != nil {
				continue
			}
			who := free[0]
			free = free[1:]
			var rs []string
			for _, o := range coders {
				if o != who {
					rs = append(rs, "@"+o)
				}
			}
			x.patch(t, c.c, k, map[string]any{"assignee": "@" + who, "reviewers": rs})
		}
	}
	// depMet: Task 08 no longer holds Task 02 back for coder me: done, or
	// me's own work under review (0176), which Task 02 builds on.
	depMet := func(me string) bool {
		d := current(depOn)
		return d.Status == "done" || (d.Assignee != nil && *d.Assignee == me && slices.Contains([]string{"needs_review", "in_review", "approved"}, d.Status))
	}
	// work is a coder's turn on its task: claim it, then send it to review
	// (or block it, or wait on its dependency).
	work := func(c *sdClaim, k store.Task) {
		k = current(k)
		if k.Status == "open" {
			c.c.Do("POST", x.path(k)+"/claim", nil).Expect(t, http.StatusOK)
		}
		me := c.Run.Agent.Handle
		switch {
		case k.ID == blocked.ID:
			set(c, k, map[string]any{"status": "blocked", "status_note": "Needs the staging API key."})
		case k.ID == dep.ID && !depMet(me):
			out := x.patch(t, c.c, k, map[string]any{"next": "waiting: on #0008", "status_note": "Needs Task 08's schema."})
			if len(out.WaitsOn) != 1 || out.WaitsOn[0] != depOn.ID {
				t.Fatalf("waits_on %v", out.WaitsOn)
			}
			waited = true
		default:
			set(c, k, map[string]any{"status": "needs_review", "reviewer": "@" + reviewerFor(me)}, reviewerFor(me)+" status")
		}
	}

	// The owner asks the lead to start. (Its ten new tasks queued one lead
	// wake already: nobody has worked a task yet, so no coder is free.)
	x.b.Post(x.room.Slug, "@gideon please start the milestone")
	doneCount, steps, leadWakes, dryWakes := 0, 0, 0, 0
	for ; steps < 200; steps++ {
		c := x.claim(t)
		if c == nil {
			break
		}
		me := c.Run.Agent.Handle
		var k store.Task
		if c.Run.TaskID != nil {
			k = x.task(t, *c.Run.TaskID)
		}
		switch {
		case me == "gideon" && c.Run.Reason == "mention":
			lead(c, slices.Clone(coders))
		case me == "gideon" && c.Run.Reason == "queue":
			leadWakes++
			if strings.Contains(c.Run.Trigger.Body, "'s queue is empty") {
				dryWakes++
			}
			var free []string
			for _, l := range strings.Split(c.Run.Trigger.Body, "\n") {
				if s, ok := strings.CutPrefix(l, "**Free coders:** "); ok && !strings.HasPrefix(s, "none") {
					free = strings.Split(strings.TrimSuffix(s, "."), ", ")
				}
			}
			for _, h := range free {
				if !slices.Contains(coders, h) {
					t.Fatalf("free coder %q is not a coder", h)
				}
			}
			lead(c, free)
		case c.Run.Reason == "assignment" || (c.Run.Reason == "continue" && (k.Status == "open" || k.Status == "claimed")):
			work(c, k)
		case c.Run.Reason == "status" && (k.Status == "needs_review") && k.Reviewer != nil && *k.Reviewer == me:
			set(c, k, map[string]any{"status": "in_review"})
			if k.ID == changes.ID && !sentBack[k.ID] {
				sentBack[k.ID] = true
				coder := *k.Assignee
				set(c, k, map[string]any{"status": "changes_requested", "note": "Please add a test for the empty case."}, coder+" status")
			} else if k.ID == dep.ID && current(depOn).Status != "done" {
				// Approved on top of Task 08, not merged yet: it rests until
				// Task 08 is done (0176).
				set(c, k, map[string]any{"status": "approved"})
			} else {
				set(c, k, map[string]any{"status": "approved"}, *k.Assignee+" status")
			}
		case c.Run.Reason == "status" && k.Status == "changes_requested":
			set(c, k, map[string]any{"status": "needs_review"}, *k.Reviewer+" status")
		case (c.Run.Reason == "status" || c.Run.Reason == "continue") && k.Status == "approved":
			var woken []string
			if d := current(dep); k.ID == depOn.ID && d.Assignee != nil && *d.Assignee != me && (d.Status == "claimed" || d.Status == "approved") {
				woken = []string{*d.Assignee + " continue"}
			}
			set(c, k, map[string]any{"status": "done"}, woken...)
			doneCount++
		default:
			t.Fatalf("step %d: unexpected %s run for @%s on %q (%s)", steps, c.Run.Reason, me, k.Title, k.Status)
		}
		x.finish(t, c)
		checkRule(fmt.Sprintf("step %d (%s %s)", steps, me, c.Run.Reason))
		// A coder left with an empty queue while tasks wait unassigned:
		// the lead is woken for it (0177).
		if me != "gideon" {
			q, err := x.e.Store.TeamLeadQueue(ctx, x.team.ID)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(q.Free, me) && q.Unassigned > 0 && leadQueued() != 1 {
				t.Fatalf("step %d (%s on %q %s): @%s queue is empty with %d tasks unassigned, and the lead has no wake; queued %v", steps, c.Run.Reason, k.Title, k.Status, me, q.Unassigned, x.queued(t))
			}
		}
	}
	if steps >= 200 {
		t.Fatal("the team never settled")
	}
	for _, k := range tasks {
		got := current(k)
		want := "done"
		if k.ID == blocked.ID {
			want = "blocked"
		}
		if got.Status != want {
			t.Errorf("%s is %s (%q), want %s", k.Title, got.Status, got.StatusNote, want)
		}
	}
	if doneCount != 9 || !sentBack[changes.ID] || !waited {
		t.Fatalf("done %d, sent back %v, waited %v", doneCount, sentBack, waited)
	}
	// The lead was woken for exceptions only: the new tasks, coders run
	// dry with tasks unassigned, and the block; never for a task done.
	if leadWakes >= 10 || dryWakes == 0 {
		t.Fatalf("%d lead wakes (%d for an empty queue)", leadWakes, dryWakes)
	}
	t.Logf("%d runs: 9 tasks done, 1 blocked, 1 sent back for changes, 1 waited on another; the lead woken %d times (%d for an empty queue)", steps, leadWakes, dryWakes)
	// Nothing but announcements, assignment notices and the reviewer's
	// one note was posted.
	var other int
	if err := x.e.Pool.QueryRow(ctx, `SELECT count(*) FROM messages WHERE room_id = $1 AND body NOT LIKE '**Task:**%'
		AND body NOT LIKE $2 || '%' AND body NOT LIKE 'Status → **changes_requested**%' AND body <> '@gideon please start the milestone'`,
		x.room.ID, store.AssignedPrefix).Scan(&other); err != nil || other != 0 {
		t.Fatalf("%d other messages (%v)", other, err)
	}
}

func collectStrings(rows interface {
	Next() bool
	Scan(...any) error
	Close()
	Err() error
}) ([]string, error) {
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
