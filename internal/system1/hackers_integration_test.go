package system1_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// hackersLaya answers as Laya did in #hackers on 2026-11-22 (0084): every
// hand-off reads P(handoff) 0.52 (under the 0.56 bar) and every exchange
// P(circles) 0.60 (on the stop bar), which stalled the roll call. People's
// messages are requests; an agent is "a coder" or "an engineer" when its
// role says Engineer or coder; topics match the role's first word.
func hackersLaya(t *testing.T) *httptest.Server {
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
				set := func(yes, no string, p float64) { a.Probabilities[yes], a.Probabilities[no] = p, 1-p }
				switch {
				case name == "handoff":
					set("handoff", "close", 0.52)
				case name == "circles":
					set("circles", "progress", 0.60)
				case name == "member":
					p := 0.1
					if strings.Contains(st, "engineer") || strings.Contains(st, "coder") {
						p = 0.9
					}
					set("yes", "no", p)
				case q.Criteria["request"] != "":
					set("request", "statement", 0.9)
				default:
					word := strings.ToLower(strings.Trim(strings.Fields(q.Criteria["yes"])[0], ",:."))
					p := 0.1
					if strings.Contains(st, word) {
						p = 0.9
					}
					set("yes", "no", p)
				}
				out[k+"."+name] = a
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"answers": out})
	}))
}

// TestHackersRollCall reproduces #hackers (0084) end to end with a fake
// Laya: the person's roll call runs through every agent once, in order,
// with no hold, even past the room's hop limit; "Dade?" reaches Dade; a
// message to everyone, or to all coders, wakes each of them once, and their
// replies wake nobody.
func TestHackersRollCall(t *testing.T) {
	laya := hackersLaya(t)
	defer laya.Close()
	svc := &system1.Service{Limits: store.DefaultLimits, Burst: 3, Router: &system1.Router{Ask: system1.NewClient(laya.URL, "", 4)}}
	e := tu.NewEnv(t, tu.Options{Posted: func(m store.Message) { svc.Posted(m) }, Routes: func(ctx context.Context, p store.Post) bool { return svc.Routes(ctx, p) }, Guard: func(ctx context.Context, p store.Post) store.Post { return svc.GuardPost(ctx, p) }})
	svc.Store = e.Store
	offwhite := e.Member("offwhite")
	rm := e.Room(offwhite, "Hackers")
	o := e.As(offwhite)
	crew := []map[string]any{
		{"handle": "crashoveride", "name": "Dade Murphy", "role": "Engineer: fast hands-on coding, systems internals, reverse engineering, debugging and performance."},
		{"handle": "cereal", "name": "Emmanuel Goldstein", "role": "Budget coder: quick fixes, small features, scripts, tests and code lookups."},
		{"handle": "joey", "name": "Joey Pardella", "role": "Errands: quick answers, looking things up, summaries, lists and small tasks.", "mention_policy": "room"},
		{"handle": "acidburn", "name": "Kate Libby", "role": "Engineer and security expert: secure code, security reviews, threat models, auth, hardening and fast coding."},
		{"handle": "nikon", "name": "Paul Cook", "role": "Engineer with total recall: codebase archaeology, docs, specs, git history, code search and research."},
		{"handle": "phreak", "name": "Ramon Sanchez", "role": "Engineer: networking, protocols, telephony, APIs and integrations, plus scripting and automation."},
	}
	for _, a := range crew {
		a["runtime"] = "claude"
		o.Do("POST", "/api/v1/agents", a).Expect(t, http.StatusCreated) // mention_policy owner, but joey
		o.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": a["handle"].(string)}).Expect(t, http.StatusOK)
	}
	_, rs := e.Key(offwhite, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	heartbeat(t, runner, "claude")
	// A hop limit below the number of agents: the sequence goes past it.
	o.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_hops": 3}).Expect(t, http.StatusOK)

	// 1. The roll call, as offwhite wrote it. Each agent introduces itself
	// and calls on the next, the way they did in #hackers.
	o.Post(rm.Slug, "Everyone introduce yourself. Start with @joey then call on the next agent.")
	steps := []struct{ agent, body string }{
		{"joey", "Hi all, I'm Joey, the crew's errand runner: quick answers, lookups, summaries and lists. Next up: @cereal, introduce yourself!"},
		{"cereal", "Hey, I'm Emmanuel (Cereal), the crew's budget coder: quick fixes, small features, scripts and tests. Passing it to @acidburn."},
		{"acidburn", "I'm Kate, the crew's security engineer: secure code, reviews, threat models and hardening. Over to you, @phreak."},
		{"phreak", "Ramon here, the crew's networking and protocols engineer: APIs, integrations, telephony and automation. @nikon, you're up."},
		{"nikon", "I'm Paul, the crew's engineer with total recall: codebase archaeology, docs, specs, git history and research. Last but not least: @crashoveride (Dade), bring it home."},
		{"crashoveride", "I'm Dade, the crew's hands-on engineer: systems internals, reverse engineering, debugging and performance. That's the whole crew. Back to you, @joey, roll call done."},
	}
	for i, s := range steps {
		c := openClaim(t, runner)
		if c == nil || c.Run.Agent.Handle != s.agent {
			t.Fatalf("step %d: want %s to run, got %+v", i+1, s.agent, c)
		}
		m := e.Bearer(c.Run.Token).Post(rm.Slug, s.body)
		finish(runner, c)
		if m.NeedsHuman || len(m.Held) > 0 {
			t.Fatalf("step %d (%s): held for a person: %q %v", i+1, s.agent, m.HeldReason, m.Held)
		}
	}
	svc.Wait()
	if c := claim(t, runner); c != nil {
		t.Fatalf("the roll call went round again: %s", c.Run.Agent.Handle)
	}

	// 2. A name reaches its agent.
	o.Post(rm.Slug, "Dade?")
	svc.Wait()
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "crashoveride" || c.Run.Reason != "routed" {
		t.Fatalf("Dade?: %+v", c)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("Dade? also woke %s", c.Run.Agent.Handle)
	}

	// 3. Everyone, and their replies wake nobody.
	fanOut := func(body string, want []string) {
		t.Helper()
		o.Post(rm.Slug, body)
		svc.Wait()
		var runs []*claimed
		for {
			c := openClaim(t, runner)
			if c == nil {
				break
			}
			runs = append(runs, c)
		}
		var got []string
		for _, c := range runs {
			got = append(got, c.Run.Agent.Handle)
			if c.Run.Reason != "routed" {
				t.Errorf("%q: %s woken by %s", body, c.Run.Agent.Handle, c.Run.Reason)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("%q woke %v, want %v", body, got, want)
		}
		for i, c := range runs {
			next := runs[(i+1)%len(runs)].Run.Agent.Handle
			m := e.Bearer(c.Run.Token).Post(rm.Slug, "Here's mine. Nice to meet you, @"+next+", what are you on?")
			finish(runner, c)
			if m.NeedsHuman {
				t.Errorf("%q: %s's reply was held for a person", body, c.Run.Agent.Handle)
			}
		}
		svc.Wait()
		if c := claim(t, runner); c != nil {
			t.Fatalf("%q: a reply woke %s", body, c.Run.Agent.Handle)
		}
	}
	fanOut("everyone introduce yourself", []string{"acidburn", "cereal", "crashoveride", "joey", "nikon", "phreak"})
	fanOut("All coders, report your progress", []string{"acidburn", "cereal", "crashoveride", "nikon", "phreak"})

	// 4. A thread three of the crew have answered in (0104): a mention
	// wakes only whom it names, and an unmentioned reply only whom Laya
	// picks among them, never all three.
	root := o.Post(rm.Slug, "@joey @cereal @phreak what's the status of the login fix?")
	for range 3 {
		c := openClaim(t, runner)
		if c == nil {
			t.Fatal("thread: fewer than three runs")
		}
		e.Bearer(c.Run.Token).Post(rm.Slug, "On it, nearly done.", map[string]any{"thread_id": root.ID})
		finish(runner, c)
	}
	svc.Wait()
	if c := claim(t, runner); c != nil {
		t.Fatalf("thread replies woke %s", c.Run.Agent.Handle)
	}
	o.Post(rm.Slug, "@cereal review it", map[string]any{"thread_id": root.ID})
	svc.Wait()
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "cereal" || c.Run.Reason != "mention" {
		t.Fatalf("thread mention: %+v", c)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("thread mention also woke %s", c.Run.Agent.Handle)
	}
	o.Post(rm.Slug, "Ramon?", map[string]any{"thread_id": root.ID})
	svc.Wait()
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "phreak" || c.Run.Reason != "routed" {
		t.Fatalf("thread reply by name: %+v", c)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("thread reply by name also woke %s", c.Run.Agent.Handle)
	}
}
