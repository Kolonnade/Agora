package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type fireAnswer struct {
	Run    bool   `json:"run"`
	RunID  string `json:"run_id"`
	Reason string `json:"reason"`
	Remove bool   `json:"remove"`
	Sync   bool   `json:"sync"`
}

type schedHistory struct {
	History []store.ScheduleFire `json:"history"`
}

// TestSchedules covers 0126: schedules managed through the API, fired by
// the owner's runners (the first eligible one wins the slot and runs it),
// a scheduled run with no trigger message, its labelled reply, and the
// history with successes, failures and missed slots.
func TestSchedules(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	brennan := e.Member("brennan")
	homelab := e.Room(brennan, "Homelab")
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+homelab.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)

	runnerWith := func(name string, runtimes ...string) *tu.Client {
		_, secret := e.Key(brennan, api.KeyRequest{Label: name, Preset: "runner"})
		c := e.Bearer(secret)
		rts := map[string]any{}
		for _, rt := range runtimes {
			rts[rt] = map[string]any{"version": "1"}
		}
		c.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": name, "runtimes": rts}).Expect(t, http.StatusOK)
		return c
	}
	mac := runnerWith("mac", "claude")
	mini := runnerWith("mini", "claude")
	pi := runnerWith("pi", "opencode")

	// A slot due now: this minute, in UTC.
	now := time.Now().UTC()
	at := now.Format("15:04")
	var made struct {
		Schedule store.Schedule `json:"schedule"`
	}
	b.Do("POST", "/api/v1/agents/elliot/schedules", map[string]any{
		"room": homelab.Slug, "name": "Morning report", "prompt": "Report on the homelab's health.", "times": []string{at}, "tz": "UTC",
	}).Expect(t, http.StatusCreated).JSON(t, &made)
	sc := made.Schedule
	if sc.Agent != "elliot" || sc.Room != homelab.Slug || sc.Days != "daily" || !sc.Enabled || sc.NextAt == nil {
		t.Fatalf("created %+v", sc)
	}
	// Bad input is the caller's to fix.
	if r := b.Do("POST", "/api/v1/agents/elliot/schedules", map[string]any{"room": homelab.Slug, "name": "x", "prompt": "y", "times": []string{"25:00"}, "tz": "UTC"}); r.Status != http.StatusBadRequest {
		t.Fatalf("bad time: %d", r.Status)
	}
	if r := b.Do("POST", "/api/v1/agents/elliot/schedules", map[string]any{"room": "nowhere", "name": "x", "prompt": "y", "times": []string{"07:00"}, "tz": "UTC"}); r.Status != http.StatusBadRequest {
		t.Fatalf("room the agent isn't in: %d", r.Status)
	}

	// Runners learn the schedules from their heartbeat and fetch them.
	var hb struct {
		Version string `json:"schedules_version"`
	}
	mac.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "1"}}}).
		Expect(t, http.StatusOK).JSON(t, &hb)
	var jobs struct {
		Schedules []map[string]any `json:"schedules"`
		Version   string           `json:"version"`
	}
	mac.Do("GET", "/api/v1/runner/schedules", nil).Expect(t, http.StatusOK).JSON(t, &jobs)
	if len(jobs.Schedules) != 1 || jobs.Version == "" || jobs.Version != hb.Version {
		t.Fatalf("runner schedules %+v, heartbeat version %q", jobs, hb.Version)
	}
	// Not for people's keys or agents.
	if r := b.Do("POST", "/api/v1/runner/schedules/"+sc.ID+"/fire", map[string]any{}); r.Status != http.StatusForbidden {
		t.Fatalf("a person fired: %d", r.Status)
	}

	fire := func(c *tu.Client) fireAnswer {
		t.Helper()
		var d fireAnswer
		c.Do("POST", "/api/v1/runner/schedules/"+sc.ID+"/fire", map[string]any{}).Expect(t, http.StatusOK).JSON(t, &d)
		return d
	}
	// The Pi lacks the agent's runtime: told no, and the slot stays open.
	if d := fire(pi); d.Run || !strings.Contains(d.Reason, "claude") {
		t.Fatalf("pi: %+v", d)
	}
	// The Mac wins the slot; the mini, and the Mac again, are told no.
	d := fire(mac)
	if !d.Run || d.RunID == "" {
		t.Fatalf("mac: %+v", d)
	}
	for _, c := range []*tu.Client{mini, mac} {
		if d := fire(c); d.Run || !strings.Contains(d.Reason, "already fired") {
			t.Fatalf("second fire: %+v", d)
		}
	}

	// The run is the Mac's alone.
	if r := mini.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}); r.Status != http.StatusNoContent {
		t.Fatalf("mini claimed the mac's scheduled run: %d", r.Status)
	}
	var c endClaim
	mac.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c)
	if c.Run.ID != d.RunID || c.Run.Reason != "schedule" || c.Run.Trigger == nil || c.Run.ThreadID != nil {
		t.Fatalf("claim %+v", c.Run)
	}
	tr := c.Run.Trigger
	if tr.ID != "" || tr.Body != "Report on the homelab's health." || tr.Author.Handle != "brennan" || tr.Via == nil || tr.Via.Label != "scheduled · Morning report" {
		t.Fatalf("trigger %+v via %+v", tr, tr.Via)
	}
	// Its reply is the agent's, labelled with the schedule.
	run := e.Bearer(c.Run.Token)
	reply := run.Post(homelab.Slug, "All hosts healthy.")
	if reply.Via == nil || reply.Via.Label != "scheduled · Morning report" || reply.Author.Handle != "elliot" {
		t.Fatalf("reply %+v via %+v", reply.Author, reply.Via)
	}
	mac.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done", "reply_message_id": reply.ID}).Expect(t, http.StatusOK)

	var h schedHistory
	h = schedHistory{}
	b.Do("GET", "/api/v1/schedules/"+sc.ID+"/history", nil).Expect(t, http.StatusOK).JSON(t, &h)
	if len(h.History) == 0 || h.History[0].Status != "success" || h.History[0].Runner != "mac" {
		t.Fatalf("history %+v", h.History)
	}

	// A fire that failed on a runner is reported and listed.
	mini.Do("POST", "/api/v1/runner/schedules/"+sc.ID+"/failed", map[string]any{"error": "kolo: operation not permitted"}).Expect(t, http.StatusNoContent)
	h = schedHistory{}
	b.Do("GET", "/api/v1/schedules/"+sc.ID+"/history", nil).Expect(t, http.StatusOK).JSON(t, &h)
	found := false
	for _, f := range h.History {
		if f.Status == "error" && strings.Contains(f.Error, "not permitted") && f.Runner == "mini" {
			found = true
			if f.RunID != nil {
				t.Errorf("a reported failure has a run: %s", *f.RunID)
			}
		}
	}
	if !found {
		t.Fatalf("reported failure missing: %+v", h.History)
	}

	// Slots nobody fired are missed: pretend it was active for two days.
	if _, err := e.Pool.Exec(ctx, `UPDATE agent_schedules SET active_since = now() - interval '2 days 1 minute' WHERE id = $1`, sc.ID); err != nil {
		t.Fatal(err)
	}
	h = schedHistory{}
	b.Do("GET", "/api/v1/schedules/"+sc.ID+"/history", nil).Expect(t, http.StatusOK).JSON(t, &h)
	missed := 0
	for _, f := range h.History {
		if f.Status == "missed" {
			missed++
		}
	}
	if missed != 2 {
		t.Fatalf("want 2 missed slots, got %d: %+v", missed, h.History)
	}
	// A runner turned away from the slot (here the Pi, without the agent's
	// runtime) explains a missed slot; it is not an outcome of its own
	// (0133).
	var missedAt time.Time
	for _, f := range h.History {
		if f.Status == "missed" {
			missedAt = f.SlotAt
			break
		}
	}
	if _, err := e.Pool.Exec(ctx, `INSERT INTO schedule_fires (schedule_id, slot_at, runner, error) VALUES ($1, $2, 'pi', 'turned away: this runner''s last heartbeat didn''t report claude, @elliot''s runtime')`, sc.ID, missedAt); err != nil {
		t.Fatal(err)
	}
	h = schedHistory{}
	b.Do("GET", "/api/v1/schedules/"+sc.ID+"/history", nil).Expect(t, http.StatusOK).JSON(t, &h)
	explained := false
	for _, f := range h.History {
		if strings.HasPrefix(f.Error, "turned away") {
			t.Errorf("turned-away fire listed on its own: %+v", f)
		}
		if f.Status == "missed" && f.SlotAt.Equal(missedAt) && strings.Contains(f.Error, "fired, but no runner could run it: pi: this runner's last heartbeat didn't report claude") {
			explained = true
		}
	}
	if !explained {
		t.Fatalf("missed slot not explained: %+v", h.History)
	}

	// Paused: no run, and the slot isn't taken.
	b.Do("PATCH", "/api/v1/schedules/"+sc.ID, map[string]any{"enabled": false}).Expect(t, http.StatusOK)
	if d := fire(mini); d.Run || !strings.Contains(d.Reason, "paused") {
		t.Fatalf("paused: %+v", d)
	}
	// Retimed away from now: the runner's copy is stale.
	other := now.Add(6 * time.Hour).Format("15:04")
	b.Do("PATCH", "/api/v1/schedules/"+sc.ID, map[string]any{"enabled": true, "times": []string{other}}).Expect(t, http.StatusOK)
	if d := fire(mini); d.Run || !d.Sync {
		t.Fatalf("retimed: %+v", d)
	}

	// Run now: any runner may take it, and it's in the history.
	var rn struct {
		RunID string `json:"run_id"`
	}
	b.Do("POST", "/api/v1/schedules/"+sc.ID+"/run", map[string]any{}).Expect(t, http.StatusAccepted).JSON(t, &rn)
	var c2 endClaim
	mini.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c2)
	if c2.Run.ID != rn.RunID || c2.Run.Reason != "schedule" {
		t.Fatalf("run now: %+v", c2.Run)
	}

	// Listing, and someone else can't see it.
	var list struct {
		Schedules []store.Schedule `json:"schedules"`
	}
	b.Do("GET", "/api/v1/schedules?agent=elliot", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Schedules) != 1 || list.Schedules[0].LastFire == nil {
		t.Fatalf("list %+v", list.Schedules)
	}
	sam := e.As(e.Member("sam"))
	sam.Do("GET", "/api/v1/schedules/"+sc.ID, nil).Expect(t, http.StatusNotFound)

	// Removed: a runner's fire tells it to remove its job.
	b.Do("DELETE", "/api/v1/schedules/"+sc.ID, nil).Expect(t, http.StatusNoContent)
	if d := fire(mac); d.Run || !d.Remove {
		t.Fatalf("removed: %+v", d)
	}

	// Audited.
	var n int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action LIKE 'agent.schedule.%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n < 5 {
		t.Fatalf("want schedule audit entries, got %d", n)
	}
}
