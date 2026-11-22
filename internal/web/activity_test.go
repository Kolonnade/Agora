package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/keys"
	"github.com/Kolonnade/Agora/internal/store"
)

// The agents activity page (0038): running, queued and idle agents, the
// runner's slots and its draining worker, the busy badge on the Agents
// list, and cancelling a run without JavaScript.
func TestAgentActivityPage(t *testing.T) {
	e := newEnvWith(t, envOpts{AllowShared: true})
	ctx := context.Background()
	slug := e.createRoom(e.alex, "studio")
	e.addMember(slug, e.alex, e.mina)
	rm, _ := e.st.RoomFor(ctx, slug, e.alex.ID)
	for _, h := range []string{"elliot", "fizz"} {
		form := url.Values{"name": {strings.ToUpper(h[:1]) + h[1:]}, "handle": {h}, "runtime": {"claude"}, "access": {"chat"}, "mention_policy": {"owner"}, "scopes": {"rooms:read"}}
		if h == "elliot" {
			form.Set("shared", "1")
		}
		if w := e.post("/agents", e.alex, form); w.Code != http.StatusSeeOther {
			t.Fatalf("create %s: %d %s", h, w.Code, clip(w.Body.String()))
		}
		if w := e.post("/agents/"+h+"/rooms", e.alex, url.Values{"room": {rm.ID}}); w.Code != http.StatusSeeOther {
			t.Fatalf("add %s: %d", h, w.Code)
		}
	}

	// No runner yet. The tabs link the three agents pages.
	expect(t, e.get("/agents/activity", e.alex), 200, `<a class="tab" href="/agents/activity" aria-current="page">Activity</a>`,
		`data-page="agent-activity"`, `id="agent-activity"`, "No runner has reported in yet.", "Your agents · 2",
		`<span class="pill pill-offline">offline</span>`, "0 running · 0 queued · 0 idle · 2 offline", "no runs in progress")
	expect(t, e.get("/agents", e.alex), 200, `<a class="tab" href="/agents" aria-current="page">Agents</a>`, `href="/agents/activity">Activity</a>`)
	expect(t, e.get("/agents/runners", e.alex), 200, `<a class="tab" href="/agents/runners" aria-current="page">Runners</a>`)

	// A runner with one slot, mid-reload: an old worker draining.
	e.post("/agents/runners/key", e.alex, url.Values{})
	ks, _ := e.st.ListKeys(ctx, e.alex.ID)
	var keyID string
	for _, k := range ks {
		if k.Label == "runner" {
			keyID = k.ID
		}
	}
	report := func(runs ...string) {
		t.Helper()
		if runs == nil {
			runs = []string{}
		}
		err := e.st.RunnerReport(ctx, keyID, e.alex.ID, "studio-mac", "studio-mac.lan", "kolo v1.2.4", []byte(`{"claude":{"version":"2.1"}}`),
			store.RunnerLoad{Concurrency: 1, Workers: []store.RunnerWorker{
				{Pid: 4812, Version: "kolo v1.2.4", State: "active", Concurrency: 1, Runs: []string{}},
				{Pid: 4410, Version: "kolo v1.2.3", State: "draining", Concurrency: 1, Runs: runs},
			}})
		if err != nil {
			t.Fatal(err)
		}
	}
	report()
	e.post("/r/"+slug+"/messages", e.alex, url.Values{"body": {"@elliot fix the build"}})
	e.post("/r/"+slug+"/messages", e.alex, url.Values{"body": {"@fizz check the docs"}})
	_, hash, hint, _ := keys.New()
	c, err := e.st.ClaimRun(ctx, keyID, e.alex.ID, []string{"claude"}, store.RunToken{Label: "run-test", Hash: hash, Hint: hint})
	if err != nil || c == nil || c.Agent.Handle != "elliot" {
		t.Fatalf("claim %+v %v", c, err)
	}
	report(c.Run.ID)

	body := expect(t, e.get("/agents/activity", e.alex), 200,
		"1 of 1 slots in use on <strong>studio-mac</strong>", `<span class="pill pill-queued">full</span>`,
		`worker <span class="mono">4410</span> <span class="pill pill-draining">draining</span>`, "1 run in progress",
		`data-agent="elliot" data-state="running"`, `<span class="pill pill-running">running</span>`, `href="/r/studio">#studio</a>`,
		"<code>mention</code>", "on <strong>studio-mac</strong>", `<span class="pill pill-draining">draining worker 4410</span>`,
		`data-agent="fizz" data-state="queued"`, "no free slot: the runner is at its cap",
		`action="/agents/runs/`+c.Run.ID+`/cancel"`, "1 running · 1 queued · 0 idle")
	if strings.Contains(body, "no runs in progress") {
		t.Error("says no runs in progress while one runs")
	}
	// The busy badges on the Agents list.
	expect(t, e.get("/agents", e.alex), 200, `<a class="pill pill-running busy-badge" href="/agents/activity">running in #studio</a>`,
		`<a class="pill pill-queued busy-badge" href="/agents/activity">queued</a>`,
		// and on the grid's cards (0039), inside the card's one link
		`aria-label="Elliot, @elliot, running in #studio, runner online, active, shared">`, `<span class="pill pill-running">running in #studio</span>`)
	// And the draining worker on the Runners page.
	expect(t, e.get("/agents/runners", e.alex), 200, "up to 1 at once", `worker <span class="mono">4410</span> draining`)

	// Mina sees the shared Elliot as busy, with no runs, runners or actions.
	body = expect(t, e.get("/agents/activity", e.mina), 200, "Shared with you · 1", `data-agent="elliot" data-state="busy"`, "owned by <span class=\"mono\">@alex",
		`in <a class="mono" href="/r/studio">#studio</a>`)
	for _, s := range []string{"studio-mac", "/cancel", "fizz", "<code>mention</code>"} {
		if strings.Contains(body, s) {
			t.Errorf("mina's activity page shows %q", s)
		}
	}
	expect(t, e.get("/agents", e.mina), 200, `<a class="pill pill-busy busy-badge" href="/agents/activity">busy in #studio</a>`)
	// Nor may she cancel the run.
	expect(t, e.post("/agents/runs/"+c.Run.ID+"/cancel", e.mina, url.Values{}), 404)

	// Alex cancels the run, without JavaScript.
	w := e.post("/agents/runs/"+c.Run.ID+"/cancel", e.alex, url.Values{})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/agents/activity?done=cancelled" {
		t.Fatalf("cancel: %d %s", w.Code, w.Header().Get("Location"))
	}
	report()
	expect(t, e.get("/agents/activity?done=cancelled", e.alex), 200, "Run cancelled.", `data-agent="elliot" data-state="idle"`, "<code>cancelled</code>",
		"0 of 1 slots in use")
	// Again: it has already finished.
	w = e.post("/agents/runs/"+c.Run.ID+"/cancel", e.alex, url.Values{})
	if w.Header().Get("Location") != "/agents/activity?done=finished" {
		t.Fatalf("cancel again: %d %s", w.Code, w.Header().Get("Location"))
	}
}

// A task run's end shows its next step and what Agora did, with why
// (0060).
func TestActivityRunEnd(t *testing.T) {
	v := runView(store.ActivityRun{Status: "done", Result: "done", NextStep: "continue", EndAction: "continue", EndBy: "agent",
		EndReason: "the agent's next step: continue"}, time.Now())
	if v.Next != "continue" || v.Decision != "queued a continue run (its next step: the agent's next step: continue)" {
		t.Fatalf("view %+v", v)
	}
	v = runView(store.ActivityRun{Status: "done", EndAction: "wake_pm", EndBy: "fallback", EndReason: "no next step, and Laya is not available"}, time.Now())
	if v.Decision != "woke the lead (fallback: no next step, and Laya is not available)" {
		t.Fatalf("decision %q", v.Decision)
	}
	if v := runView(store.ActivityRun{Status: "done", EndAction: "none"}, time.Now()); v.Decision != "" {
		t.Fatalf("none: %q", v.Decision)
	}
}
