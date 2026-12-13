package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// Watch links (0182): the runner sends a run's Belfry terminal as watch_url
// with the run heartbeat. A bad one is not stored and doesn't fail the
// heartbeat. Only the agent's owner, as a person, gets it on the room's
// status entry, while the run is running; the room's owner, other members
// and the agent itself never see it in any API response, and it clears
// when the run ends.
func TestWatchURLVisibilityAndLifetime(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, mina, carlos := e.Member("brennan"), e.Member("mina"), e.Member("carlos")
	// Mina owns Lab; Brennan owns @elliot and turns share_steps on, so the
	// link is shown to the owner alone even when steps are shared.
	lab := e.Room(mina, "Lab", brennan, carlos)
	b, m, ca := e.As(brennan), e.As(mina), e.As(carlos)
	createAgent(t, b, map[string]any{"handle": "elliot", "name": "Elliot", "runtime": "claude", "mention_policy": "room", "share_steps": true})
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"share_steps": true}).Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/rooms/"+lab.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)

	_, rsec := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rsec)
	beat(t, runner, 2)
	b.Post(lab.Slug, "@elliot check the build")
	cl := claim(t, runner)
	if cl == nil {
		t.Fatal("no run claimed")
	}
	runID := cl.Run.ID
	hb := func(body map[string]any) map[string]any {
		t.Helper()
		return runner.Do("POST", "/api/v1/runner/runs/"+runID+"/heartbeat", body).Expect(t, http.StatusOK).Map(t)
	}
	stored := func() string {
		t.Helper()
		var u string
		if err := e.Pool.QueryRow(context.Background(), `SELECT watch_url FROM agent_runs WHERE id = $1`, runID).Scan(&u); err != nil {
			t.Fatal(err)
		}
		return u
	}

	// A bad link: the heartbeat still extends the lease, says why, and
	// stores nothing.
	for _, bad := range []string{"javascript:alert(1)", "https://example.com/#/t/a/observer", "https://gordon.tail1.ts.net/" + strings.Repeat("a", 600)} {
		out := hb(map[string]any{"budget_seconds": 600, "watch_url": bad})
		if out["ok"] != true || out["watch_url_error"] == nil {
			t.Fatalf("bad watch_url %q: %v", bad, out)
		}
		if stored() != "" {
			t.Fatalf("bad watch_url %q was stored", bad)
		}
	}
	// A heartbeat without the field leaves things as they are.
	if out := hb(map[string]any{"budget_seconds": 600}); out["watch_url_error"] != nil {
		t.Fatalf("heartbeat without watch_url: %v", out)
	}

	const watch = "https://gordon.tail1234.ts.net:8443/#/t/kolo-elliot-lab/observer"
	if out := hb(map[string]any{"watch_url": watch}); out["watch_url_error"] != nil {
		t.Fatalf("good watch_url refused: %v", out)
	}
	if stored() != watch {
		t.Fatalf("stored = %q", stored())
	}
	// Leaving it out keeps it.
	hb(map[string]any{"budget_seconds": 600})
	if stored() != watch {
		t.Fatalf("a heartbeat without watch_url cleared it: %q", stored())
	}

	// The owner sees it on the running entry.
	bEntries, _ := roomStatusEntries(t, b, lab.Slug)
	if len(bEntries) != 1 || bEntries[0].State != "running" || bEntries[0].WatchURL != watch {
		t.Fatalf("owner entry = %+v", bEntries)
	}
	// The owner's own personal API key is the owner too.
	_, psec := e.Key(brennan, api.KeyRequest{Label: "laptop", Preset: "agent"})
	if es, _ := roomStatusEntries(t, e.Bearer(psec), lab.Slug); len(es) != 1 || es[0].WatchURL != watch {
		t.Fatalf("owner's key entry = %+v", es)
	}

	// No one else sees the link or the URL anywhere: the room's owner, a
	// member, and the agent itself (its run token).
	others := map[string]*tu.Client{"mina (room owner)": m, "carlos (member)": ca, "elliot (agent)": e.Bearer(cl.Run.Token)}
	paths := []string{
		"/api/v1/rooms/" + lab.Slug + "/status",
		"/api/v1/rooms/" + lab.Slug + "/runs",
		"/api/v1/rooms/" + lab.Slug + "/runs?active=1",
	}
	for name, c := range others {
		for _, p := range paths {
			r := c.Do("GET", p, nil)
			if r.Status != http.StatusOK {
				continue // the agent's token may lack a scope; nothing leaks in a refusal either
			}
			if strings.Contains(string(r.Body), "gordon.tail1234") || strings.Contains(string(r.Body), "watch_url") {
				t.Fatalf("%s got the watch link from %s: %s", name, p, r.Body)
			}
		}
	}
	// Carlos still sees the shared steps state, just not the link.
	if es, _ := roomStatusEntries(t, ca, lab.Slug); len(es) != 1 || !es[0].CanSeeSteps || es[0].WatchURL != "" {
		t.Fatalf("carlos entry = %+v", es)
	}
	// Run listings carry no watch link, not even for the owner (the status
	// entry is its one place).
	for _, p := range []string{"/api/v1/rooms/" + lab.Slug + "/runs", "/api/v1/agents/elliot/runs", "/api/v1/agents/activity"} {
		if r := b.Do("GET", p, nil).Expect(t, http.StatusOK); strings.Contains(string(r.Body), "gordon.tail1234") {
			t.Fatalf("%s carries the watch link: %s", p, r.Body)
		}
	}

	// "" clears it, and a new link replaces it.
	hb(map[string]any{"watch_url": ""})
	if bEntries, _ = roomStatusEntries(t, b, lab.Slug); stored() != "" || bEntries[0].WatchURL != "" {
		t.Fatalf("empty watch_url didn't clear it: %q %+v", stored(), bEntries[0])
	}
	hb(map[string]any{"watch_url": watch})

	// The run ends: the entry goes, and the stored link is cleared.
	runner.Do("POST", "/api/v1/runner/runs/"+runID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	if stored() != "" {
		t.Fatalf("watch_url kept after the run finished: %q", stored())
	}
	if bEntries, _ = roomStatusEntries(t, b, lab.Slug); len(bEntries) != 0 {
		t.Fatalf("entries after done = %+v", bEntries)
	}
	// A heartbeat for a finished run is refused (stop), link or not.
	runner.Do("POST", "/api/v1/runner/runs/"+runID+"/heartbeat", map[string]any{"watch_url": watch}).Expect(t, http.StatusConflict)

	// A stopped run: the settled entry shows no link, to the owner either.
	b.Post(lab.Slug, "@elliot again")
	cl = claim(t, runner)
	runID = cl.Run.ID
	hb(map[string]any{"watch_url": watch})
	if bEntries, _ = roomStatusEntries(t, b, lab.Slug); len(bEntries) != 1 || bEntries[0].WatchURL != watch {
		t.Fatalf("owner entry on the second run = %+v", bEntries)
	}
	m.Do("POST", "/api/v1/runs/"+runID+"/cancel", nil).Expect(t, http.StatusOK)
	if stored() != "" {
		t.Fatalf("watch_url kept after the run was stopped: %q", stored())
	}
	bEntries, _ = roomStatusEntries(t, b, lab.Slug)
	if len(bEntries) != 1 || bEntries[0].State != "stopped" || bEntries[0].WatchURL != "" {
		t.Fatalf("stopped entry = %+v", bEntries)
	}
}
