package system1_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// guardLaya is a fake Laya for agent exchanges: a message "asks" (a
// question mark or a request word) is a handoff; a state saying "This
// repeats" is going in circles. Routing questions answer as keywordLaya.
func guardLaya(t *testing.T) *httptest.Server {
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
			st := strings.ToLower(p.State)
			for name, q := range p.Questions {
				a := system1.Answer{Type: "choice", Probabilities: map[string]float64{}}
				hi := func(yes, no string, cond bool) {
					p := 0.1
					if cond {
						p = 0.9
					}
					a.Probabilities[yes], a.Probabilities[no] = p, 1-p
				}
				switch {
				case name == "handoff":
					hi("handoff", "close", strings.Contains(st, " asks agent "))
				case name == "circles":
					hi("circles", "progress", strings.Contains(st, "this repeats"))
				case q.Criteria["request"] != "":
					hi("request", "statement", !strings.Contains(st, "fyi"))
				default:
					word := strings.ToLower(strings.Trim(strings.Fields(q.Criteria["yes"])[0], ",:."))
					hi("yes", "no", strings.Contains(st, word))
				}
				out[k+"."+name] = a
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"answers": out})
	}))
}

// openClaim claims a run and leaves it running, so its token can post.
func openClaim(t *testing.T, runner *tu.Client) *claimed {
	t.Helper()
	r := runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0})
	if r.Status == http.StatusNoContent {
		return nil
	}
	r.Expect(t, http.StatusOK)
	var c claimed
	r.JSON(t, &c)
	return &c
}

func finish(runner *tu.Client, c *claimed) {
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"})
}

func guardSetup(t *testing.T, laya string) (*tu.Env, *system1.Service, store.Member, store.Member, store.Room, *tu.Client) {
	t.Helper()
	svc := &system1.Service{Limits: store.DefaultLimits, Burst: 3, Router: &system1.Router{Ask: system1.NewClient(laya, "", 4)}}
	e := tu.NewEnv(t, tu.Options{Posted: func(m store.Message) { svc.Posted(m) }, Routes: func(ctx context.Context, p store.Post) bool { return svc.Routes(ctx, p) }, Guard: func(ctx context.Context, p store.Post) store.Post { return svc.GuardPost(ctx, p) }})
	svc.Store = e.Store
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Hack Room", blake)
	b := e.As(brennan)
	for _, a := range []map[string]any{
		{"handle": "elliot", "runtime": "claude", "role": "Code, bugs and tests."},
		{"handle": "tyrell", "runtime": "codex", "role": "Design, images and icons."},
	} {
		b.Do("POST", "/api/v1/agents", a).Expect(t, http.StatusCreated) // mention_policy owner (the default)
		b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": a["handle"].(string), "wake": "room"}).Expect(t, http.StatusOK)
	}
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	heartbeat(t, runner, "claude", "codex")
	return e, svc, brennan, blake, rm, runner
}

func TestWakePolicyPerRoom(t *testing.T) {
	laya := guardLaya(t)
	defer laya.Close()
	e, svc, brennan, blake, rm, runner := guardSetup(t, laya.URL)
	b := e.As(brennan)
	// Added with wake=room: Blake (another person) wakes Brennan's
	// owner-only agent in this room.
	e.As(blake).Post(rm.Slug, "@elliot what does the retry endpoint return?")
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("room wake: %+v", c)
	}
	var ms struct {
		Members []store.RoomMember `json:"members"`
	}
	b.Do("GET", "/api/v1/rooms/"+rm.Slug+"/members", nil).Expect(t, http.StatusOK).JSON(t, &ms)
	found := false
	for _, m := range ms.Members {
		if m.Handle == "elliot" {
			found = m.WakePolicy != nil && *m.WakePolicy == "room"
		}
	}
	if !found {
		t.Fatalf("members %+v", ms.Members)
	}
	// The owner narrows it to "only me"; Blake can no longer wake it.
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot", "wake": "owner"}).Expect(t, http.StatusOK)
	e.As(blake).Post(rm.Slug, "@elliot are you there?")
	svc.Wait()
	if c := claim(t, runner); c != nil {
		t.Fatalf("owner-only in this room, but Blake woke %s", c.Run.Agent.Handle)
	}
	b.Post(rm.Slug, "@elliot are you there?")
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("owner: %+v", c)
	}
	// Bad values, and people who are not the agent's owner, are refused.
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot", "wake": "everyone"}).Expect(t, http.StatusBadRequest)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "blake", "wake": "room"}).Expect(t, http.StatusBadRequest)
}

func TestRoomAgentLimits(t *testing.T) {
	laya := guardLaya(t)
	defer laya.Close()
	e, _, brennan, blake, rm, _ := guardSetup(t, laya.URL)
	b := e.As(brennan)
	var out struct {
		Room store.Room `json:"room"`
	}
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_hops": 1, "agent_budget": 5, "route_agent_messages": true}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Room.AgentHops == nil || *out.Room.AgentHops != 1 || *out.Room.AgentBudget != 5 || !out.Room.RouteAgentMessages {
		t.Fatalf("room %+v", out.Room)
	}
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_hops": 11}).Expect(t, http.StatusBadRequest)
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_budget": -1}).Expect(t, http.StatusBadRequest)
	e.As(blake).Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_hops": 5}).Expect(t, http.StatusForbidden)
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_hops": nil}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Room.AgentHops != nil || out.Room.AgentBudget == nil || out.Room.Name != rm.Name {
		t.Fatalf("reset %+v", out.Room)
	}
}

func TestRoomHopLimitHoldsAgentChains(t *testing.T) {
	laya := guardLaya(t)
	defer laya.Close()
	e, _, brennan, _, rm, runner := guardSetup(t, laya.URL)
	b := e.As(brennan)
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_hops": 1}).Expect(t, http.StatusOK)
	b.Post(rm.Slug, "@elliot plan the retry button")
	c := openClaim(t, runner)
	if c == nil {
		t.Fatal("no run")
	}
	// Hop 1: allowed. The guard sees a real handoff.
	e.Bearer(c.Run.Token).Post(rm.Slug, "@tyrell can you design the retry button?")
	finish(runner, c)
	c2 := openClaim(t, runner)
	if c2 == nil || c2.Run.Agent.Handle != "tyrell" {
		t.Fatalf("handoff: %+v", c2)
	}
	// Hop 2 is past this room's limit of 1: held for a person.
	m := e.Bearer(c2.Run.Token).Post(rm.Slug, "@elliot can you implement it now?")
	finish(runner, c2)
	if !m.NeedsHuman {
		t.Fatalf("hop 2 not held: %+v", m)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("woke past the room's hop limit: %s", c.Run.Agent.Handle)
	}
}

func TestGuardStopsWrapUpsAndLoops(t *testing.T) {
	laya := guardLaya(t)
	defer laya.Close()
	e, _, brennan, _, rm, runner := guardSetup(t, laya.URL)
	b := e.As(brennan)
	b.Post(rm.Slug, "@elliot plan the retry button with tyrell")
	c := openClaim(t, runner)
	// A handoff wakes Tyrell.
	e.Bearer(c.Run.Token).Post(rm.Slug, "@tyrell can you design the retry button?")
	finish(runner, c)
	c = openClaim(t, runner)
	if c == nil || c.Run.Agent.Handle != "tyrell" {
		t.Fatalf("handoff: %+v", c)
	}
	// Thanks wakes nobody and is not flagged: the conversation just ends.
	m := e.Bearer(c.Run.Token).Post(rm.Slug, "Thanks @elliot, glad to help!")
	finish(runner, c)
	if m.NeedsHuman {
		t.Fatalf("a wrap-up was flagged: %+v", m)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("thanks woke %s", c.Run.Agent.Handle)
	}

	// A loop: the agents keep asking each other the same thing.
	b.Post(rm.Slug, "@elliot pick the button color with tyrell")
	c = openClaim(t, runner)
	e.Bearer(c.Run.Token).Post(rm.Slug, "@tyrell which color should the retry button be?")
	finish(runner, c)
	c = openClaim(t, runner)
	if c == nil || c.Run.Agent.Handle != "tyrell" {
		t.Fatalf("first question: %+v", c)
	}
	e.Bearer(c.Run.Token).Post(rm.Slug, "@elliot do you prefer red or blue?")
	finish(runner, c)
	c = openClaim(t, runner)
	if c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("second question: %+v", c)
	}
	m = e.Bearer(c.Run.Token).Post(rm.Slug, "@tyrell which color should the retry button be, what do you want?")
	finish(runner, c)
	if !m.NeedsHuman || m.HeldReason != system1.HoldReason {
		t.Fatalf("loop not stopped: needs_human %v reason %q", m.NeedsHuman, m.HeldReason)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("a loop woke %s", c.Run.Agent.Handle)
	}
	// A person speaking starts a fresh exchange.
	b.Post(rm.Slug, "@tyrell use red")
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "tyrell" {
		t.Fatalf("after a person: %+v", c)
	}
}

func TestGuardFallsBackWhenLayaIsDown(t *testing.T) {
	laya := guardLaya(t)
	url := laya.URL
	laya.Close()
	e, _, brennan, _, rm, runner := guardSetup(t, url)
	e.As(brennan).Post(rm.Slug, "@elliot plan it")
	c := openClaim(t, runner)
	e.Bearer(c.Run.Token).Post(rm.Slug, "Thanks @tyrell for the help so far, can you design it?")
	finish(runner, c)
	// The model is down: the wake goes ahead (the hop limit still applies).
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "tyrell" {
		t.Fatalf("with Laya down: %+v", c)
	}
}

func TestRouteAgentMessagesWhenTheRoomAllowsIt(t *testing.T) {
	laya := guardLaya(t)
	defer laya.Close()
	e, svc, brennan, _, rm, runner := guardSetup(t, laya.URL)
	b := e.As(brennan)
	b.Post(rm.Slug, "@elliot plan the retry button")
	c := openClaim(t, runner)
	// Off by default: an agent's unmentioned request goes to nobody.
	e.Bearer(c.Run.Token).Post(rm.Slug, "Can someone design the icons for the retry button?")
	svc.Wait()
	if x := claim(t, runner); x != nil {
		t.Fatalf("routed an agent's message with routing off: %s", x.Run.Agent.Handle)
	}
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"route_agent_messages": true}).Expect(t, http.StatusOK)
	b.Post(rm.Slug, "@elliot go on")
	finish(runner, c)
	c = openClaim(t, runner)
	e.Bearer(c.Run.Token).Post(rm.Slug, "Could the designer make icons for the retry button?")
	svc.Wait()
	finish(runner, c)
	if x := claim(t, runner); x == nil || x.Run.Agent.Handle != "tyrell" || x.Run.Reason != "routed" {
		t.Fatalf("routed agent message: %+v", x)
	}
}

// A person's own key is the person speaking (0105), with or without the
// interactive session it names (0058, 0068): it wakes the mentioned agent
// like a message from the web, without asking the loop guard, and starts
// a new chain at hop 0. A hosted agent's run token still goes through the
// guard.
func TestSessionPostIsThePerson(t *testing.T) {
	inner := guardLaya(t)
	defer inner.Close()
	var guardAsks atomic.Int32
	laya := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"handoff"`)) {
			guardAsks.Add(1)
		}
		req, _ := http.NewRequest(r.Method, inner.URL+r.URL.Path, bytes.NewReader(body))
		req.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	defer laya.Close()
	e, svc, brennan, _, rm, runner := guardSetup(t, laya.URL)
	_, secret := e.AgentKey(brennan, "mini")
	k := e.Bearer(secret)
	var got struct {
		Message store.Message `json:"message"`
	}
	// Without a session (kolo post, a script): no guard, hop 0, elliot
	// woken, however unlike a hand-off it reads.
	k.Do("POST", "/api/v1/rooms/"+rm.Slug+"/messages", map[string]any{"body": "@elliot Hi! In one or two sentences: who are you and which room is this?"}).
		Expect(t, http.StatusCreated).JSON(t, &got)
	svc.Wait()
	if n := guardAsks.Load(); n != 0 {
		t.Errorf("the guard was asked about a person's key post (%d asks)", n)
	}
	if got.Message.Hop != 0 || got.Message.NeedsHuman {
		t.Errorf("key post hop = %d needs_human %v, want 0 and false", got.Message.Hop, got.Message.NeedsHuman)
	}
	c := openClaim(t, runner)
	if c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("key post did not wake elliot: %+v", c)
	}
	// The agent's reply is hop 1, through the guard; the person's next key
	// post starts over at hop 0.
	reply := e.Bearer(c.Run.Token).Post(rm.Slug, "@tyrell can you design the retry button?")
	finish(runner, c)
	if reply.Hop != 1 || guardAsks.Load() == 0 {
		t.Errorf("agent reply hop = %d, guard asks %d", reply.Hop, guardAsks.Load())
	}
	claim(t, runner)
	// From the person's Claude Code session: no guard, hop 0, elliot woken.
	before := guardAsks.Load()
	k.Do("POST", "/api/v1/rooms/"+rm.Slug+"/messages", map[string]any{"body": "@elliot and the tests for it?",
		"via_session": "claude-code::5f1c2d3e-aaaa-4bbb-8ccc-0123456789ab"}).Expect(t, http.StatusCreated).JSON(t, &got)
	svc.Wait()
	if n := guardAsks.Load(); n != before {
		t.Errorf("the guard was asked about a session post (%d asks)", n-before)
	}
	if got.Message.Hop != 0 {
		t.Errorf("session post hop = %d, want 0", got.Message.Hop)
	}
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("session post did not wake elliot: %+v", c)
	}
}
