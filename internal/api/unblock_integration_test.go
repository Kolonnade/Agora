package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// A task its coder blocked on the task it waits on goes back to claimed
// when that task is done, with a status note naming it, and its coder is
// woken with reason continue (0191) — also while the coder's queue run is
// running in the room: a live runner gets the wake as the next turn of
// that session.
func TestBlockedWaiterUnblocked(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	// B: Dennis's #0005 (the UI-test runner).
	kb := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "#0005 UI test runner", "assignee": "@dennis", "issue": "0005"})
	dn := x.want(t, "dennis", "assignment")
	dn.c.Do("POST", x.path(kb)+"/claim", nil).Expect(t, http.StatusOK)
	// A: James's #0017, waiting on B. C: another task of James's in the
	// room, so a queue run of his can run while A is unblocked.
	ka := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "#0017 Playwright check", "assignee": "@james"})
	kc := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "#0018 Docs", "assignee": "@james"})
	jm := x.want(t, "james", "assignment")
	jm.c.Do("POST", x.path(ka)+"/claim", nil).Expect(t, http.StatusOK)
	x.patch(t, jm.c, ka, map[string]any{"waits_on": []string{kb.ID}})
	got := x.patch(t, jm.c, ka, map[string]any{"status": "blocked", "status_note": "Playwright check waits on #0005 runner"})
	if got.Status != "blocked" {
		t.Fatalf("A: %s", got.Status)
	}
	var bw bool
	var wo []string
	if err := x.e.Pool.QueryRow(context.Background(), `SELECT blocked_waiting, waits_on::text[] FROM tasks WHERE id = $1`, ka.ID).Scan(&bw, &wo); err != nil || !bw {
		t.Fatalf("A blocked on B: blocked_waiting %v, waits_on %v (%v)", bw, wo, err)
	}
	x.finish(t, jm)

	// The block woke the lead (as before).
	gd := x.want(t, "gideon", "queue")
	x.finish(t, gd)
	// James works C (its assignment queued no run of its own while his
	// queue run was there, 0192; the run end woke him for it): his queue
	// run is running in the room when B is done.
	jc := x.want(t, "james", "continue")
	if jc.Run.TaskID == nil || *jc.Run.TaskID != kc.ID {
		t.Fatalf("james's run is not on C: %v", jc.Run.TaskID)
	}
	jc.c.Do("POST", x.path(kc)+"/claim", nil).Expect(t, http.StatusOK)

	x.patch(t, dn.c, kb, map[string]any{"status": "done", "status_note": "make ui-test passes in Tart"})
	a := x.task(t, ka.ID)
	if a.Status != "claimed" || !strings.Contains(a.StatusNote, "Unblocked") || !strings.Contains(a.StatusNote, "#0005 UI test runner") || !strings.Contains(a.StatusNote, kb.ID[:8]) {
		t.Fatalf("A after B done: %s %q", a.Status, a.StatusNote)
	}
	x.wantQueued(t, "B done, James's queue run running", "james continue:#0017 Playwright check")
	if c := x.claim(t); c != nil {
		t.Fatalf("a runner without live runtimes got @%s's %s run while james runs", c.Run.Agent.Handle, c.Run.Reason)
	}
	w := x.claimLive(t)
	if w == nil || w.Run.Agent.Handle != "james" || w.Run.Reason != "continue" {
		t.Fatalf("a live runner should get James's wake for delivery into his running session: %+v", w)
	}
	wantTaskRun(t, w, ka, "was blocked on it and is claimed again")
	x.finish(t, w)
	x.finish(t, jc)
	x.finish(t, dn)
}

// A blocked task whose block is not the dependency (it was blocked before
// it waited on anything) keeps its status when the dependency is done; its
// coder is told, to decide (0191). An unclaimed task blocked on its
// dependency goes back to open.
func TestBlockedOtherReasonTold(t *testing.T) {
	x := newSDEnv(t, tu.Options{})
	kb := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Runner", "assignee": "@dennis"})
	dn := x.want(t, "dennis", "assignment")
	dn.c.Do("POST", x.path(kb)+"/claim", nil).Expect(t, http.StatusOK)
	ka := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Check", "assignee": "@james"})
	jm := x.want(t, "james", "assignment")
	jm.c.Do("POST", x.path(ka)+"/claim", nil).Expect(t, http.StatusOK)
	// Blocked for a missing tool; the dependency is added afterwards.
	x.patch(t, jm.c, ka, map[string]any{"status": "blocked", "status_note": "No Playwright on this runner"})
	x.patch(t, jm.c, ka, map[string]any{"waits_on": []string{kb.ID}})
	// D, unclaimed, assigned to Elliot, blocked by the owner on B.
	kd := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Report", "assignee": "@elliot"})
	x.patch(t, x.b, kd, map[string]any{"status": "blocked", "status_note": "needs the runner", "waits_on": []string{kb.ID}})
	x.finish(t, jm)
	for _, c := range drain(t, x) {
		x.finish(t, c)
	}

	x.patch(t, dn.c, kb, map[string]any{"status": "done"})
	if a := x.task(t, ka.ID); a.Status != "blocked" || a.StatusNote != "No Playwright on this runner" {
		t.Errorf("A (blocked for another reason): %s %q", a.Status, a.StatusNote)
	}
	if d := x.task(t, kd.ID); d.Status != "open" || !strings.Contains(d.StatusNote, "Unblocked") {
		t.Errorf("D (blocked on B, never claimed): %s %q", d.Status, d.StatusNote)
	}
	x.wantQueued(t, "B done", "james continue:Check", "elliot continue:Report")
	jw := x.want(t, "james", "continue")
	wantTaskRun(t, jw, ka, "stays blocked for its own reason (status note: No Playwright on this runner)")
	ew := x.want(t, "elliot", "continue")
	wantTaskRun(t, ew, kd, "was blocked on it and is open again")
}

// drain claims every queued run.
func drain(t *testing.T, x *sdEnv) []*sdClaim {
	t.Helper()
	var out []*sdClaim
	for {
		c := x.claim(t)
		if c == nil {
			return out
		}
		out = append(out, c)
	}
}
