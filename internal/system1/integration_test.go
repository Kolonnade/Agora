package system1_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// keywordLaya is a fake laya-server: a message is a request unless it
// starts with "FYI", and it fits an agent when it contains the first word
// of the agent's role.
func keywordLaya(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.Write([]byte(`{"ok": true}`))
			return
		}
		var in struct {
			Batch map[string]system1.Prompt `json:"batch"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		out := map[string]system1.Answer{}
		for k, p := range in.Batch {
			state := strings.ToLower(p.State)
			for name, q := range p.Questions {
				a := system1.Answer{Type: "choice", Probabilities: map[string]float64{}}
				switch {
				case q.Criteria["request"] != "":
					pr := 0.9
					if strings.Contains(state, "fyi") {
						pr = 0.1
					}
					a.Probabilities["request"], a.Probabilities["statement"] = pr, 1-pr
				default:
					word := strings.ToLower(strings.Fields(q.Criteria["yes"])[0])
					py := 0.1
					if strings.Contains(state, strings.Trim(word, ",:.")) {
						py = 0.9
					}
					a.Probabilities["yes"], a.Probabilities["no"] = py, 1-py
				}
				out[k+"."+name] = a
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"answers": out})
	}))
}

type claimed struct {
	Run struct {
		ID       string         `json:"id"`
		Agent    store.Agent    `json:"agent"`
		Trigger  *store.Message `json:"trigger"`
		Reason   string         `json:"reason"`
		ThreadID *string        `json:"thread_id"`
		Token    string         `json:"token"`
	} `json:"run"`
}

func claim(t *testing.T, runner *tu.Client) *claimed {
	t.Helper()
	r := runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0})
	if r.Status == http.StatusNoContent {
		return nil
	}
	r.Expect(t, http.StatusOK)
	var c claimed
	r.JSON(t, &c)
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	return &c
}

func setup(t *testing.T, laya string) (*tu.Env, *system1.Service, store.Member, store.Member, store.Room, *tu.Client) {
	t.Helper()
	svc := &system1.Service{Limits: store.DefaultLimits, Burst: 3,
		Router: &system1.Router{Ask: system1.NewClient(laya, "", 4)}}
	e := tu.NewEnv(t, tu.Options{Posted: func(m store.Message) { svc.Posted(m) }, Routes: func(ctx context.Context, p store.Post) bool { return svc.Routes(ctx, p) }})
	svc.Store = e.Store
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Red Room", blake)
	b := e.As(brennan)
	for _, a := range []map[string]any{
		{"handle": "elliot", "runtime": "claude", "role": "Code, bugs and tests.", "mention_policy": "room"},
		{"handle": "tyrell", "runtime": "codex", "role": "Design, images and icons.", "mention_policy": "room"},
	} {
		b.Do("POST", "/api/v1/agents", a).Expect(t, http.StatusCreated)
		b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": a["handle"].(string)}).Expect(t, http.StatusOK)
	}
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	// The router only picks agents whose runner is online.
	heartbeat(t, runner, "claude", "codex")
	return e, svc, brennan, blake, rm, runner
}

// heartbeat reports the runner online with these runtimes.
func heartbeat(t *testing.T, runner *tu.Client, runtimes ...string) {
	t.Helper()
	rts := map[string]any{}
	for _, r := range runtimes {
		rts[r] = map[string]any{"version": "1"}
	}
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": rts}).Expect(t, http.StatusOK)
}

func TestRoutingSkipsOfflineAndSpentAgents(t *testing.T) {
	laya := keywordLaya(t)
	defer laya.Close()
	e, svc, brennan, _, rm, runner := setup(t, laya.URL)
	ctx := context.Background()
	b := e.As(brennan)

	// The runner now offers only codex: Elliot (claude) is offline, so a
	// code question is not left waiting for him; the router picks among the
	// agents that can answer (Tyrell, the only one).
	heartbeat(t, runner, "codex")
	msg := b.Post(rm.Slug, "the code deadlocks on startup, can someone look?")
	svc.Wait()
	if c := claim(t, runner); c != nil && c.Run.Agent.Handle == "elliot" {
		t.Fatal("routed to Elliot with his runner offline")
	}
	rc, err := e.Store.RoutingContext(ctx, msg)
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.Agents) != 1 || rc.Agents[0].Handle != "tyrell" {
		t.Fatalf("routing context agents %+v", rc.Agents)
	}
	elliot, _ := e.Store.AgentByRef(ctx, "elliot")
	if got, err := e.Store.RouteRuns(ctx, msg, []string{elliot.ID}, store.DefaultLimits, 0); err != nil || len(got) != 0 {
		t.Fatalf("store routed to an offline agent: %v %v", got, err)
	}
	// A mention still queues: the runner may come back.
	b.Post(rm.Slug, "@elliot are you there?")
	heartbeat(t, runner, "claude", "codex")
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "elliot" || c.Run.Reason != "mention" {
		t.Fatalf("mention after reconnect: %+v", c)
	}

	// An agent that used its daily runs is not routed to either.
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"max_runs_per_day": 1}).Expect(t, http.StatusOK)
	b.Post(rm.Slug, "more code: the build is slow, why?")
	svc.Wait()
	if c := claim(t, runner); c != nil && c.Run.Agent.Handle == "elliot" {
		t.Fatalf("routed past the daily limit to Elliot (%s)", c.Run.Reason)
	}
}

func TestRoutedRuns(t *testing.T) {
	laya := keywordLaya(t)
	defer laya.Close()
	e, svc, brennan, blake, rm, runner := setup(t, laya.URL)
	b := e.As(brennan)

	// The role is stored and returned.
	var ag struct {
		Agent store.Agent `json:"agent"`
	}
	b.Do("GET", "/api/v1/agents/elliot", nil).Expect(t, http.StatusOK).JSON(t, &ag)
	if ag.Agent.Role != "Code, bugs and tests." {
		t.Fatalf("role %q", ag.Agent.Role)
	}
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"role": strings.Repeat("x", 121)}).Expect(t, http.StatusBadRequest)
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"role": "two\nlines"}).Expect(t, http.StatusBadRequest)

	// An unmentioned request goes to the agent whose role fits.
	msg := b.Post(rm.Slug, "the code deadlocks on startup, can someone look?")
	svc.Wait()
	c := claim(t, runner)
	if c == nil || c.Run.Agent.Handle != "elliot" || c.Run.Reason != "routed" || c.Run.Trigger.ID != msg.ID || c.Run.ThreadID != nil {
		t.Fatalf("routed run %+v", c)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("one responder only, got %s too", c.Run.Agent.Handle)
	}
	var runs struct {
		Runs []store.RoomRun `json:"runs"`
	}
	b.Do("GET", "/api/v1/rooms/"+rm.Slug+"/runs", nil).Expect(t, http.StatusOK).JSON(t, &runs)
	if len(runs.Runs) == 0 || runs.Runs[0].Reason != "routed" {
		t.Fatalf("room runs %+v", runs.Runs)
	}

	// Updates and thanks go to nobody.
	b.Post(rm.Slug, "FYI the design review moved to 3")
	b.Post(rm.Slug, "thanks!")
	svc.Wait()
	if c := claim(t, runner); c != nil {
		t.Fatalf("routed an update or thanks to %s", c.Run.Agent.Handle)
	}

	// A mention is authoritative: only the mentioned agent runs.
	b.Post(rm.Slug, "@tyrell the code for the icons is in the repo")
	svc.Wait()
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "tyrell" || c.Run.Reason != "mention" {
		t.Fatalf("mention %+v", c)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("routed besides the mention: %s %s", c.Run.Agent.Handle, c.Run.Reason)
	}

	// A follow-up right after Elliot answered is routed to him again.
	b.Post(rm.Slug, "more code questions: why is the test slow?")
	svc.Wait()
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "elliot" || c.Run.Reason != "routed" {
		t.Fatalf("follow-up: %+v", c)
	}
	// While Elliot's run is still queued, another message does not queue a
	// second one.
	b.Post(rm.Slug, "the code test is still slow")
	b.Post(rm.Slug, "the code test is really slow")
	svc.Wait()
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("queued: %+v", c)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("a second queued run for %s", c.Run.Agent.Handle)
	}
	// Three routed runs in a minute is the burst limit.
	b.Post(rm.Slug, "one more code question")
	svc.Wait()
	if c := claim(t, runner); c != nil {
		t.Fatalf("past the burst limit: %s", c.Run.Agent.Handle)
	}

	// Another agent is free: a design request in a thread goes to Tyrell,
	// into the thread.
	root := e.As(blake).Post(rm.Slug, "new landing page draft")
	reply := e.As(blake).Post(rm.Slug, "can you make the design icons sharper?", map[string]any{"thread_id": root.ID})
	svc.Wait()
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "tyrell" || c.Run.Reason != "routed" || c.Run.ThreadID == nil ||
		*c.Run.ThreadID != root.ID || c.Run.Trigger.ID != reply.ID {
		t.Fatalf("thread routing %+v", c)
	}
	_ = msg

	// Messages written by agents, or through a person's API key, are never
	// routed.
	_, keySecret := e.Key(brennan, api.KeyRequest{Label: "script", Preset: "agent"})
	e.Bearer(keySecret).Post(rm.Slug, "design images and icons please")
	svc.Wait()
	if c := claim(t, runner); c != nil {
		t.Fatalf("routed a key-posted message to %s", c.Run.Agent.Handle)
	}
}

func TestRoutingRespectsOwnerPolicy(t *testing.T) {
	laya := keywordLaya(t)
	defer laya.Close()
	e, svc, brennan, blake, rm, runner := setup(t, laya.URL)
	e.As(brennan).Do("PATCH", "/api/v1/agents/elliot", map[string]any{"mention_policy": "owner"}).Expect(t, http.StatusOK)

	// Blake cannot wake Elliot; the router picks among the agents Blake
	// may wake (Tyrell, the only one, gets the request).
	bm := e.As(blake).Post(rm.Slug, "the code is broken, can you fix it?")
	svc.Wait()
	if c := claim(t, runner); c != nil && c.Run.Agent.Handle == "elliot" {
		t.Fatal("Blake woke Brennan's owner-only agent")
	}
	// The store checks the policy again, whatever the router asked for.
	elliot, _ := e.Store.AgentByRef(context.Background(), "elliot")
	if got, err := e.Store.RouteRuns(context.Background(), bm, []string{elliot.ID}, store.DefaultLimits, 0); err != nil || len(got) != 0 {
		t.Fatalf("store let Blake wake Elliot: %v %v", got, err)
	}
	e.As(brennan).Post(rm.Slug, "the code is broken, can you fix it?")
	svc.Wait()
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("owner: %+v", c)
	}
}

func TestRouteRunsAppliesLimits(t *testing.T) {
	laya := keywordLaya(t)
	defer laya.Close()
	e, svc, brennan, _, rm, runner := setup(t, laya.URL)
	ctx := context.Background()
	elliot, err := e.Store.AgentByRef(ctx, "elliot")
	if err != nil {
		t.Fatal(err)
	}
	// An agent's message past the hop limit, or over the room budget,
	// starts nothing even when asked to directly. (A person's own key is
	// the person speaking, 0105: its messages start no chain.)
	e.As(brennan).Post(rm.Slug, "@tyrell ask elliot for code")
	var c claimed
	runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c)
	m := e.Bearer(c.Run.Token).Post(rm.Slug, "code please")
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	if got, err := e.Store.RouteRuns(ctx, m, []string{elliot.ID}, store.Limits{MaxHops: 0, RoomBudget: 30}, 3); err != nil || len(got) != 0 {
		t.Fatalf("hop limit: %v %v", got, err)
	}
	if got, err := e.Store.RouteRuns(ctx, m, []string{elliot.ID}, store.Limits{MaxHops: 3, RoomBudget: 0}, 3); err != nil || len(got) != 0 {
		t.Fatalf("budget: %v %v", got, err)
	}
	// A message that already woke someone (a mention) is left alone.
	mm := e.As(brennan).Post(rm.Slug, "@tyrell hi")
	if got, err := e.Store.RouteRuns(ctx, mm, []string{elliot.ID}, store.DefaultLimits, 3); err != nil || len(got) != 0 {
		t.Fatalf("mentioned message: %v %v", got, err)
	}
	claim(t, runner)
	// The author is never woken, and an agent outside the room neither.
	if got, err := e.Store.RouteRuns(ctx, store.Message{ID: m.ID, RoomID: rm.ID, Author: store.Author{ID: elliot.ID}}, []string{elliot.ID}, store.DefaultLimits, 3); err != nil || len(got) != 0 {
		t.Fatalf("author: %v %v", got, err)
	}
	_ = svc
}

func TestRoutingFallsBackWhenLayaIsDown(t *testing.T) {
	laya := keywordLaya(t)
	url := laya.URL
	laya.Close()
	e, svc, brennan, _, rm, runner := setup(t, url)
	e.As(brennan).Post(rm.Slug, "the code deadlocks, can someone look?")
	svc.Wait()
	if c := claim(t, runner); c != nil {
		t.Fatalf("routed with Laya down: %+v", c)
	}
	// Mentions still work.
	e.As(brennan).Post(rm.Slug, "@elliot the code deadlocks")
	if c := claim(t, runner); c == nil || c.Run.Reason != "mention" {
		t.Fatalf("mention with Laya down: %+v", c)
	}
}

func TestRoutingContinuesTheAuthorsConversation(t *testing.T) {
	laya := keywordLaya(t)
	defer laya.Close()
	e, svc, brennan, _, rm, runner := setup(t, laya.URL)
	b := e.As(brennan)
	b.Post(rm.Slug, "@tyrell draw the crew as foxes, starting with Elliot")
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "tyrell" {
		t.Fatalf("mention: %+v", c)
	}
	// "And Elliot: …" continues the list for Tyrell; Elliot is the topic.
	b.Post(rm.Slug, "And Elliot: hunched, black hoodie, hood up")
	svc.Wait()
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "tyrell" || c.Run.Reason != "routed" {
		t.Fatalf("continuation: %+v", c)
	}
}
