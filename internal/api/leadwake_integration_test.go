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

// leadWhy is the queued lead wake's request so far ("" for none).
func (x *sdEnv) leadWhy(t *testing.T) string {
	t.Helper()
	var why string
	err := x.e.Pool.QueryRow(context.Background(), `SELECT COALESCE(string_agg(x.wake_text, '|'), '') FROM agent_runs x JOIN members m ON m.id = x.agent_id
		WHERE m.handle = 'gideon' AND x.reason = 'queue' AND x.status = 'queued'`).Scan(&why)
	if err != nil {
		t.Fatal(err)
	}
	return why
}

// TestLeadWakes (0177): the lead plans once and is woken only for
// exceptions. It is woken for new unassigned tasks (several close together
// make one wake naming each), a task blocked, changes asked a second time
// on the same task, a coder whose queue ran dry while tasks wait
// unassigned, and the team's last unfinished task finished (to close
// out). It isn't woken for a task done or cancelled otherwise, a coder
// going idle with work still in its queue, a task created assigned, or its
// own changes.
func TestLeadWakes(t *testing.T) {
	x := newSDEnv(t, tu.Options{})

	// New unassigned tasks from the owner: one wake, naming both.
	ka := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "A export", "issue": "0001"})
	kb := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "B import", "issue": "0002"})
	x.wantQueued(t, "two new tasks", "gideon queue")
	if why := x.leadWhy(t); !strings.Contains(why, `New task "A export"`) || !strings.Contains(why, `New task "B import"`) {
		t.Fatalf("lead's request %q", why)
	}
	// A task created assigned goes to its coder, not the lead.
	kc := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "C report", "assignee": "@james", "reviewers": []string{"@dennis"}})
	x.wantQueued(t, "created assigned", "gideon queue", "james assignment:C report")
	gd := x.want(t, "gideon", "queue")
	if b := gd.Run.Trigger.Body; !strings.Contains(b, "**What woke you:**") || !strings.Contains(b, "Open, unassigned:") ||
		!strings.Contains(b, "- **A export**") || !strings.Contains(b, "- james: running, 1 ready") {
		t.Fatalf("the board:\n%s", b)
	}
	// The lead plans: A then D for elliot (D waits on A), B left for later;
	// a task it creates itself wakes nobody.
	var out taskOut
	gd.c.Do("POST", "/api/v1/tasks", map[string]any{"room": x.room.Slug, "title": "D docs"}).Expect(t, http.StatusCreated).JSON(t, &out)
	kd := out.Task
	x.patch(t, gd.c, ka, map[string]any{"assignee": "@elliot", "reviewers": []string{"@dennis"}})
	x.patch(t, gd.c, kd, map[string]any{"assignee": "@elliot", "reviewers": []string{"@dennis"}, "waits_on": []string{ka.ID}})
	x.finish(t, gd)
	// D's assignment queues no run of its own: elliot's queue run, queued
	// for A, lists it (0192).
	x.wantQueued(t, "planned", "james assignment:C report", "elliot assignment:A export")
	x.finish(t, x.want(t, "james", "assignment")) // james takes C later (it rests: the run end re-wakes it)
	x.wantQueued(t, "james ended", "elliot assignment:A export", "james continue:C report")

	// elliot works A and ends its run with D not taken: the run end wakes
	// it once more for D (its queue), so no lead wake.
	el := x.want(t, "elliot", "assignment")
	el.c.Do("POST", x.path(ka)+"/claim", nil).Expect(t, http.StatusOK)
	x.patch(t, el.c, ka, map[string]any{"status": "needs_review", "reviewer": "@dennis"})
	x.finish(t, el)
	x.wantQueued(t, "elliot idle, D left", "james continue:C report", "dennis status:A export", "elliot continue:D docs")
	// Then D, on top of A (same coder, under review). Its run ends with
	// both under review: nothing ready and no run, and B waits
	// unassigned: the lead is woken for it.
	jm := x.want(t, "james", "continue")
	dvA := x.want(t, "dennis", "status") // dennis takes up A's review
	el = x.want(t, "elliot", "continue")
	if *el.Run.TaskID != kd.ID {
		t.Fatalf("elliot's run is on %s, want D", *el.Run.TaskID)
	}
	el.c.Do("POST", x.path(kd)+"/claim", nil).Expect(t, http.StatusOK)
	x.patch(t, el.c, kd, map[string]any{"status": "needs_review", "reviewer": "@dennis"})
	x.finish(t, el)
	x.wantQueued(t, "elliot's queue dry", "dennis status:D docs", "gideon queue")
	if why := x.leadWhy(t); !strings.Contains(why, "@elliot's queue is empty") || !strings.Contains(why, "1 unassigned") {
		t.Fatalf("lead's request %q", why)
	}
	// dennis takes up A's review; the lead's wake runs meanwhile, and its
	// board shows elliot idle.
	gd = x.want(t, "gideon", "queue")
	if b := gd.Run.Trigger.Body; !strings.Contains(b, "@elliot's queue is empty") || !strings.Contains(b, "**Free coders:** elliot.") ||
		!strings.Contains(b, "- elliot: 2 under review") || !strings.Contains(b, "- **B import**") {
		t.Fatalf("the board:\n%s", b)
	}
	x.finish(t, gd) // the lead keeps B back for now
	// Changes asked on A once: the coder only. D is approved; it rests
	// until A is done.
	x.patch(t, dvA.c, ka, map[string]any{"status": "in_review"})
	x.patch(t, dvA.c, ka, map[string]any{"status": "changes_requested"})
	x.wantQueued(t, "changes once", "dennis status:D docs", "elliot status:A export")
	x.finish(t, dvA)
	dvD := x.want(t, "dennis", "status")
	x.patch(t, dvD.c, kd, map[string]any{"status": "in_review"})
	x.patch(t, dvD.c, kd, map[string]any{"status": "approved"})
	x.finish(t, dvD)
	el = x.want(t, "elliot", "status")
	x.patch(t, el.c, ka, map[string]any{"status": "needs_review"})
	x.finish(t, el)
	// Its queue is dry again, but the lead saw it idle and B hasn't
	// changed: not woken again.
	x.wantQueued(t, "dry again, seen", "dennis status:A export")
	// A second time: the lead too.
	dv := x.want(t, "dennis", "status")
	x.patch(t, dv.c, ka, map[string]any{"status": "in_review"})
	x.patch(t, dv.c, ka, map[string]any{"status": "changes_requested"})
	x.wantQueued(t, "changes twice", "elliot status:A export", "gideon queue")
	if why := x.leadWhy(t); !strings.Contains(why, `Review asked for changes again on task "A export"`) {
		t.Fatalf("lead's request %q", why)
	}
	x.finish(t, dv)
	el = x.want(t, "elliot", "status") // fixes A below
	x.finish(t, x.want(t, "gideon", "queue"))

	// A task blocked: the lead.
	jm.c.Do("POST", x.path(kc)+"/claim", nil).Expect(t, http.StatusOK)
	x.patch(t, jm.c, kc, map[string]any{"status": "blocked", "status_note": "Needs the staging key."})
	x.wantQueued(t, "blocked", "gideon queue")
	x.finish(t, jm)
	gd = x.want(t, "gideon", "queue")
	if b := gd.Run.Trigger.Body; !strings.Contains(b, `Task "C report"`) || !strings.Contains(b, "Blocked (") || !strings.Contains(b, "Needs the staging key.") {
		t.Fatalf("the board:\n%s", b)
	}
	x.finish(t, gd)

	// elliot fixes A; dennis approves A and D; elliot merges both: done
	// wakes nobody (B and C are unfinished), and neither does its dry
	// queue (told already).
	x.patch(t, el.c, ka, map[string]any{"status": "needs_review"})
	x.finish(t, el)
	dv = x.want(t, "dennis", "status")
	x.patch(t, dv.c, ka, map[string]any{"status": "in_review"})
	x.patch(t, dv.c, ka, map[string]any{"status": "approved"})
	x.wantQueued(t, "approved", "elliot status:A export")
	x.finish(t, dv)
	el = x.want(t, "elliot", "status")
	x.patch(t, el.c, ka, map[string]any{"status": "done"})
	x.patch(t, el.c, kd, map[string]any{"status": "done"})
	x.wantQueued(t, "done, others unfinished")
	x.finish(t, el)
	x.wantQueued(t, "elliot's run ended")
	// The board shows it: elliot's queue empty, two done.
	q, err := x.e.Store.TeamLeadQueue(context.Background(), x.team.ID)
	if err != nil {
		t.Fatal(err)
	}
	if b := api.QueueBody(q, ""); !strings.Contains(b, "**Free coders:** elliot, james.") || !strings.Contains(b, "done 2") || !strings.Contains(b, "- elliot: queue empty") {
		t.Fatalf("the board:\n%s", b)
	}
	ke := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "E lead's own", "assignee": "@gideon"})
	lead := x.want(t, "gideon", "assignment")
	// The lead cancels B and finishes its own E: nobody (C is still
	// blocked anyway, and they are its own changes).
	x.patch(t, lead.c, kb, map[string]any{"status": "cancelled"})
	x.patch(t, lead.c, ke, map[string]any{"status": "done"})
	x.finish(t, lead)
	x.wantQueued(t, "lead cancelled")

	// The last unfinished task finished (by the owner): the lead, once, to
	// close out.
	x.patch(t, x.b, kc, map[string]any{"status": "cancelled", "note": "Dropped: no staging key this week."})
	x.wantQueued(t, "project finished", "gideon queue")
	gd = x.want(t, "gideon", "queue")
	if b := gd.Run.Trigger.Body; !strings.Contains(b, store.WhyFinished) || !strings.Contains(b, "Unfinished tasks: 0") {
		t.Fatalf("the close-out board:\n%s", b)
	}
	x.finish(t, gd)
	x.wantQueued(t, "closed out")
}
