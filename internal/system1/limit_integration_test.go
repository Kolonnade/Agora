package system1_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// limitLaya is guardLaya with the hop-limit question answered P(next) =
// next, and asked counts how often it was asked. next < 0: the server is
// down.
type limitLaya struct {
	mu    sync.Mutex
	next  float64
	asked int
}

func (l *limitLaya) set(p float64) {
	l.mu.Lock()
	l.next = p
	l.mu.Unlock()
}

func (l *limitLaya) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asked
}

func (l *limitLaya) server(t *testing.T) *httptest.Server {
	guard := guardLaya(t)
	t.Cleanup(guard.Close)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.Write([]byte(`{"ok": true}`))
			return
		}
		l.mu.Lock()
		next := l.next
		l.mu.Unlock()
		if next < 0 {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		var in struct {
			Batch map[string]system1.Prompt `json:"batch"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		// The guard's own questions go to guardLaya.
		lim, ok := in.Batch["limit"]
		delete(in.Batch, "limit")
		b, _ := json.Marshal(in)
		res, err := http.Post(guard.URL+r.URL.Path, "application/json", strings.NewReader(string(b)))
		if err != nil {
			t.Error(err)
			return
		}
		defer res.Body.Close()
		var out struct {
			Answers map[string]system1.Answer `json:"answers"`
		}
		json.NewDecoder(res.Body).Decode(&out)
		if ok {
			if !strings.Contains(lim.State, "Latest first:") {
				t.Errorf("limit state %q", lim.State)
			}
			l.mu.Lock()
			l.asked++
			l.mu.Unlock()
			out.Answers["limit.next"] = system1.Answer{Type: "choice", Probabilities: map[string]float64{"yes": next, "no": 1 - next}}
		}
		json.NewEncoder(w).Encode(out)
	}))
}

// TestHopLimitCheck: a room with a hop limit of 1 and the check on. A
// review hand-off with new work at hop 2 is judged and, when System 1 is
// confident, delivered; past the ceiling (2) it is held whatever System 1
// says; unsure, down, nothing new, or the check off keep today's hold.
func TestHopLimitCheck(t *testing.T) {
	ll := &limitLaya{next: 0.9}
	laya := ll.server(t)
	defer laya.Close()
	e, svc, brennan, _, rm, runner := guardSetup(t, laya.URL)
	b := e.As(brennan)
	var out struct {
		Room store.Room `json:"room"`
	}
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_hops": 1}).Expect(t, http.StatusOK).JSON(t, &out)
	if !out.Room.AgentHopsCheck {
		t.Fatal("the check is off by default (0104: on)")
	}
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_hops_check": true}).Expect(t, http.StatusOK).JSON(t, &out)
	if !out.Room.AgentHopsCheck || out.Room.AgentHops == nil || *out.Room.AgentHops != 1 {
		t.Fatalf("room %+v", out.Room)
	}

	// chain starts a chain: Brennan asks Elliot, Elliot hands off to Tyrell
	// (hop 1), and Tyrell's run is left open to post hop 2.
	chain := func(ask string) *claimed {
		t.Helper()
		b.Post(rm.Slug, ask)
		c := openClaim(t, runner)
		if c == nil || c.Run.Agent.Handle != "elliot" {
			t.Fatalf("no elliot run: %+v", c)
		}
		e.Bearer(c.Run.Token).Post(rm.Slug, "@tyrell plan is in plan.md: can you design the retry button?")
		finish(runner, c)
		c2 := openClaim(t, runner)
		if c2 == nil || c2.Run.Agent.Handle != "tyrell" {
			t.Fatalf("hop 1: %+v", c2)
		}
		return c2
	}

	// Hop 2 is past the limit of 1 and at the ceiling of 2: judged, new
	// work, confident → delivered.
	c := chain("@elliot plan the retry button, then get tyrell to design it")
	m := e.Bearer(c.Run.Token).Post(rm.Slug, "@elliot designs are in retry-states.png: can you implement them?")
	finish(runner, c)
	if m.NeedsHuman || m.Hop != 2 || ll.count() != 1 {
		t.Fatalf("hop 2 not let through: %+v (asked %d)", m, ll.count())
	}
	c = openClaim(t, runner)
	if c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("hop 2 woke nobody: %+v", c)
	}
	// Hop 3 is past the ceiling: held for a person, and the model is not
	// asked.
	m = e.Bearer(c.Run.Token).Post(rm.Slug, "@tyrell implemented in commit 1a2b3c4: can you review it?")
	finish(runner, c)
	if !m.NeedsHuman || m.Hop != 3 || !strings.Contains(m.HeldReason, "3 agent turns in a row") || ll.count() != 1 {
		t.Fatalf("hop 3 past the ceiling: %+v (asked %d)", m, ll.count())
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("woke past the ceiling: %s", c.Run.Agent.Handle)
	}

	// held runs a fresh chain to hop 2 with Laya answering next and checks
	// the hand-off is held, asking the model `asks` more times.
	held := func(name string, next float64, body string, asks int) {
		t.Helper()
		ll.set(0.9)
		c := chain("@elliot " + name + ": plan it, then get tyrell to design it")
		ll.set(next)
		before := ll.count()
		m := e.Bearer(c.Run.Token).Post(rm.Slug, body)
		finish(runner, c)
		svc.Wait()
		if !m.NeedsHuman || m.Hop != 2 {
			t.Errorf("%s: not held: %+v", name, m)
		}
		if n := ll.count() - before; n != asks {
			t.Errorf("%s: asked %d times, want %d", name, n, asks)
		}
		if c := claim(t, runner); c != nil {
			t.Errorf("%s: woke %s", name, c.Run.Agent.Handle)
		}
	}
	held("unsure", 0.6, "@elliot designs are in retry-v2.png: can you implement them?", 1)
	// Saying back nearly what the other agent said, with nothing new: code
	// holds it without asking the model (which would say yes).
	held("repeat", 0.99, "@elliot plan is in plan.md: can you design the retry button?", 0)
	// The check off: today's hold, no judgment.
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_hops_check": false}).Expect(t, http.StatusOK)
	held("check off", 0.99, "@elliot designs are in retry-v4.png: can you implement them?", 0)
	// Laya down (last: the client then stops asking for a while).
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_hops_check": true}).Expect(t, http.StatusOK)
	held("down", -1, "@elliot designs are in retry-v3.png: can you implement them?", 0)
}

// TestHopCeilingInStore: the store enforces the ceiling and the room's
// setting whatever a guard claims. A guard that approves every hop gets
// hop 2 through (limit 1, ceiling 2) only with the check on, and never hop 3.
func TestHopCeilingInStore(t *testing.T) {
	// A guard that approves any hop past the limit.
	var st *store.Store
	e2 := tu.NewEnv(t, tu.Options{Guard: func(ctx context.Context, p store.Post) store.Post {
		if info, err := st.NextHop(ctx, p, store.DefaultLimits); err == nil {
			p.PastLimitHop = info.Hop
		}
		return p
	}})
	st = e2.Store
	brennan := e2.Member("brennan")
	rm := e2.Room(brennan, "Ceiling Room")
	b := e2.As(brennan)
	for _, h := range []string{"elliot", "tyrell"} {
		b.Do("POST", "/api/v1/agents", map[string]any{"handle": h, "runtime": "claude"}).Expect(t, http.StatusCreated)
		b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": h, "wake": "room"}).Expect(t, http.StatusOK)
	}
	_, rs := e2.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e2.Bearer(rs)
	heartbeat(t, runner, "claude")
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_hops": 1, "agent_hops_check": false}).Expect(t, http.StatusOK)
	b.Post(rm.Slug, "@elliot plan the retry button")
	c := openClaim(t, runner)
	e2.Bearer(c.Run.Token).Post(rm.Slug, "@tyrell can you design it?")
	finish(runner, c)
	c = openClaim(t, runner)
	// Check off: the approval is ignored.
	m := e2.Bearer(c.Run.Token).Post(rm.Slug, "@elliot can you implement it?")
	if !m.NeedsHuman {
		t.Fatalf("approved with the check off: %+v", m)
	}
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_hops_check": true}).Expect(t, http.StatusOK)
	m = e2.Bearer(c.Run.Token).Post(rm.Slug, "@elliot can you implement it now?")
	finish(runner, c)
	if m.NeedsHuman || m.Hop != 2 {
		t.Fatalf("hop 2 at the ceiling: %+v", m)
	}
	c = openClaim(t, runner)
	if c == nil || c.Run.Agent.Handle != "elliot" {
		t.Fatalf("hop 2 woke nobody: %+v", c)
	}
	m = e2.Bearer(c.Run.Token).Post(rm.Slug, "@tyrell can you review it?")
	finish(runner, c)
	if !m.NeedsHuman || m.Hop != 3 {
		t.Fatalf("hop 3 past the ceiling: %+v", m)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("woke past the ceiling: %s", c.Run.Agent.Handle)
	}
}
