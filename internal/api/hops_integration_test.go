package api_test

import (
	"net/http"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// Hops count turns between speakers: an agent that posts several messages
// and tasks in one run, then hands off, is one hop.
func TestHopsCountTurnsNotMessages(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Lab")
	b := e.As(brennan)
	for _, h := range []string{"elliot", "tyrell", "joey"} {
		createAgent(t, b, map[string]any{"handle": h, "runtime": "claude"})
		b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	e.Team(brennan, rm)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	finish := func(c *claimed) {
		runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"})
	}

	b.Post(rm.Slug, "@elliot break the launch into tasks, then hand off")
	c := claim(t, runner)
	if c == nil {
		t.Fatal("no run")
	}
	el := e.Bearer(c.Run.Token)
	// Six messages and tasks in one run.
	for i, title := range []string{"Design the icon", "Write the API", "Test uploads"} {
		var out struct {
			Message store.Message `json:"message"`
		}
		el.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": title}).Expect(t, http.StatusCreated).JSON(t, &out)
		if out.Message.Hop > 1 {
			t.Fatalf("task %d burned a hop: %d", i, out.Message.Hop)
		}
		if m := el.Post(rm.Slug, "Planned: "+title); m.Hop != 1 {
			t.Fatalf("message %d in the same turn is hop %d", i, m.Hop)
		}
	}
	m := el.Post(rm.Slug, "@tyrell please design the icon, and @joey please test uploads")
	finish(c)
	if m.Hop != 1 || m.NeedsHuman {
		t.Fatalf("handoff after several messages: hop %d needs_human %v", m.Hop, m.NeedsHuman)
	}
	got := map[string]bool{}
	for _, c := range []*claimed{claim(t, runner), claim(t, runner)} {
		if c == nil {
			t.Fatal("the handoff did not wake both agents")
		}
		got[c.Run.Agent.Handle] = true
		finish(c)
	}
	if !got["tyrell"] || !got["joey"] {
		t.Fatalf("woke %v", got)
	}

	// A real ping-pong between two agents still stops at the hop limit,
	// even when each turn has two messages.
	b.Post(rm.Slug, "@elliot talk it over with @tyrell")
	var cur *claimed
	for i := 0; i < 2; i++ { // two runs from this message: elliot and tyrell
		if x := claim(t, runner); x != nil && x.Run.Agent.Handle == "elliot" {
			cur = x
		} else if x != nil {
			finish(x)
		}
	}
	if cur == nil {
		t.Fatal("no elliot run")
	}
	var last store.Message
	for i := 0; i < 10 && cur != nil; i++ {
		other := "tyrell"
		if cur.Run.Agent.Handle == "tyrell" {
			other = "elliot"
		}
		e.Bearer(cur.Run.Token).Post(rm.Slug, "thinking out loud")
		last = e.Bearer(cur.Run.Token).Post(rm.Slug, "over to you @"+other)
		finish(cur)
		cur = claim(t, runner)
	}
	if cur != nil {
		t.Fatal("agents never stopped")
	}
	if !last.NeedsHuman || last.Hop <= store.DefaultLimits.MaxHops {
		t.Fatalf("last message hop %d needs_human %v", last.Hop, last.NeedsHuman)
	}
}
