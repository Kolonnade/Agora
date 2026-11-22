package api_test

import (
	"bytes"
	"image/png"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type claimed struct {
	Run struct {
		ID       string          `json:"id"`
		Attempt  int             `json:"attempt"`
		Agent    store.Agent     `json:"agent"`
		Room     map[string]any  `json:"room"`
		Trigger  *store.Message  `json:"trigger"`
		Reason   string          `json:"reason"`
		ThreadID *string         `json:"thread_id"`
		Context  []store.Message `json:"context"`
		Token    string          `json:"token"`
		MCPURL   string          `json:"mcp_url"`
	} `json:"run"`
}

func createAgent(t *testing.T, c *tu.Client, body map[string]any) store.Agent {
	t.Helper()
	var out struct {
		Agent store.Agent `json:"agent"`
	}
	c.Do("POST", "/api/v1/agents", body).Expect(t, http.StatusCreated).JSON(t, &out)
	return out.Agent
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
	return &c
}

func TestAgentsLifecycle(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Studio", blake)
	b := e.As(brennan)

	elliot := createAgent(t, b, map[string]any{"handle": "elliot", "name": "Elliot", "runtime": "claude", "model": "claude-opus-5-5",
		"instructions": "You are Elliot."})
	// New agents answer only their owner, with no run limit.
	if elliot.Kind != "agent" || elliot.Owner.ID != brennan.ID || elliot.Access != "workspace" || elliot.MentionPolicy != "owner" ||
		elliot.MaxRunsPerDay != 0 || len(elliot.Scopes) != 8 || !slices.Contains(elliot.Scopes, "agents:avatar") || !slices.Contains(elliot.Scopes, "artifacts:write") {
		t.Fatalf("elliot %+v", elliot)
	}
	// This test has Blake wake Elliot, so Brennan opens him to the room.
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"mention_policy": "room"}).Expect(t, http.StatusOK)
	// Handles are one namespace with people; bad settings are refused.
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "blake", "runtime": "claude"}).Expect(t, http.StatusConflict)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "x", "runtime": "gpt"}).Expect(t, http.StatusBadRequest)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "x", "runtime": "codex", "effort": "ultra-max"}).Expect(t, http.StatusBadRequest)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "x", "runtime": "claude", "model": "opus; rm -rf /"}).Expect(t, http.StatusBadRequest)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "x", "runtime": "claude", "scopes": []string{"agents:run"}}).Expect(t, http.StatusBadRequest)

	// Blake cannot see or change Brennan's private agent, nor add it to a room.
	e.As(blake).Do("GET", "/api/v1/agents/elliot", nil).Expect(t, http.StatusNotFound)
	e.As(blake).Do("PATCH", "/api/v1/agents/elliot", map[string]any{"model": "haiku"}).Expect(t, http.StatusNotFound)
	e.As(blake).Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusForbidden)

	// Settings are adjustable; empty model means the runtime default.
	var up struct {
		Agent store.Agent `json:"agent"`
	}
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"effort": "high", "model": ""}).Expect(t, http.StatusOK).JSON(t, &up)
	if up.Agent.Effort != "high" || up.Agent.Model != "" || up.Agent.Instructions != "You are Elliot." {
		t.Fatalf("patched %+v", up.Agent)
	}

	// Mentioning an agent that is not in the room does nothing.
	b.Post(rm.Slug, "@elliot are you there?")
	_, runnerSecret := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(runnerSecret)
	if c := claim(t, runner); c != nil {
		t.Fatalf("claimed a run for an agent outside the room: %+v", c.Run)
	}

	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "@elliot"}).Expect(t, http.StatusOK)
	// The runner reports in, and the agent shows it online.
	var hb struct {
		Agents []store.Agent `json:"agents"`
	}
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "hostname": "mac.local",
		"runtimes": map[string]any{"claude": map[string]any{"version": "2", "models": []string{"claude-opus-5-5", "custom-model"}}}}).
		Expect(t, http.StatusOK).JSON(t, &hb)
	if len(hb.Agents) != 1 || hb.Agents[0].Handle != "elliot" {
		t.Fatalf("heartbeat agents %+v", hb.Agents)
	}
	var got struct {
		Agent store.Agent `json:"agent"`
	}
	b.Do("GET", "/api/v1/agents/elliot", nil).Expect(t, http.StatusOK).JSON(t, &got)
	if !got.Agent.Runner.Online || len(got.Agent.Rooms) != 1 || got.Agent.Rooms[0].Slug != rm.Slug {
		t.Fatalf("agent %+v", got.Agent)
	}
	var rts struct {
		Runtimes []api.Runtime `json:"runtimes"`
	}
	b.Do("GET", "/api/v1/agents/runtimes", nil).Expect(t, http.StatusOK).JSON(t, &rts)
	if !strings.Contains(strings.Join(rts.Runtimes[0].Models, ","), "custom-model") {
		t.Fatalf("runner models not merged: %+v", rts.Runtimes[0])
	}

	// Blake (any room member) mentions Elliot: a run is queued.
	trigger := e.As(blake).Post(rm.Slug, "@elliot what is 2+2?")
	c := claim(t, runner)
	if c == nil || c.Run.Agent.Handle != "elliot" || c.Run.Trigger == nil || c.Run.Trigger.ID != trigger.ID || c.Run.Reason != "mention" ||
		c.Run.ThreadID != nil || c.Run.Token == "" || !strings.HasSuffix(c.Run.MCPURL, "/mcp") || len(c.Run.Context) < 2 {
		t.Fatalf("claim %+v", c)
	}
	// One run at a time per agent; nothing else queued.
	if again := claim(t, runner); again != nil {
		t.Fatal("claimed twice")
	}
	// The run token acts as the agent.
	tok := e.Bearer(c.Run.Token)
	var me struct {
		Member store.Member `json:"member"`
	}
	tok.Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK).JSON(t, &me)
	if me.Member.ID != elliot.ID || me.Member.Kind != "agent" {
		t.Fatalf("token is %+v", me.Member)
	}
	tok.Do("POST", "/api/v1/agents", map[string]any{"handle": "y", "runtime": "claude"}).Expect(t, http.StatusForbidden) // no agents:manage
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/heartbeat", nil).Expect(t, http.StatusOK)
	reply := tok.Post(rm.Slug, "4. Also, @elliot talks to himself.")
	if reply.Author.ID != elliot.ID || reply.Author.Kind != "agent" {
		t.Fatalf("reply %+v", reply.Author)
	}
	var fin struct {
		Run store.Run `json:"run"`
	}
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done", "reply_message_id": reply.ID}).
		Expect(t, http.StatusOK).JSON(t, &fin)
	if fin.Run.Status != "done" || fin.Run.ReplyMessageID == nil || *fin.Run.ReplyMessageID != reply.ID {
		t.Fatalf("finish %+v", fin.Run)
	}
	// The token died with the run; finishing twice conflicts.
	tok.Do("GET", "/api/v1/me", nil).Expect(t, http.StatusUnauthorized)
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusConflict)
	// The agent mentioning itself queued nothing.
	if c := claim(t, runner); c != nil {
		t.Fatalf("self-mention woke the agent: %+v", c.Run)
	}

	// A reply in a thread the agent started wakes it, with the thread as context.
	e.As(blake).Post(rm.Slug, "thanks!", map[string]any{"thread_id": reply.ID})
	c = claim(t, runner)
	if c == nil || c.Run.Reason != "reply" || c.Run.ThreadID == nil || *c.Run.ThreadID != reply.ID || len(c.Run.Context) != 2 {
		t.Fatalf("thread claim %+v", c)
	}
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "failed", "error": "boom"}).Expect(t, http.StatusOK)

	var runs struct {
		Runs []store.Run `json:"runs"`
	}
	b.Do("GET", "/api/v1/agents/elliot/runs", nil).Expect(t, http.StatusOK).JSON(t, &runs)
	if len(runs.Runs) != 2 || runs.Runs[0].Status != "failed" || runs.Runs[0].Error != "boom" {
		t.Fatalf("runs %+v", runs.Runs)
	}

	// Only agents:run keys of a person reach the runner endpoints.
	e.Bearer(mustAgentKey(e, brennan)).Do("POST", "/api/v1/runner/claim", map[string]any{}).Expect(t, http.StatusForbidden)
	b.Do("POST", "/api/v1/runner/claim", map[string]any{}).Expect(t, http.StatusForbidden)
}

func mustAgentKey(e *tu.Env, m store.Member) string {
	_, s := e.AgentKey(m, "bot")
	return s
}

func TestAgentsTalkingToAgentsStopAtTheHopLimit(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Lab")
	b := e.As(brennan)
	for _, h := range []string{"elliot", "tyrell"} {
		createAgent(t, b, map[string]any{"handle": h, "runtime": "claude", "mention_policy": "room"})
		b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)

	b.Post(rm.Slug, "@elliot ask @tyrell for a picture")
	// Both are mentioned: two runs.
	first, second := claim(t, runner), claim(t, runner)
	if first == nil || second == nil {
		t.Fatal("expected two runs")
	}
	finish := func(c *claimed) {
		runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"})
	}
	finish(second)
	// Agents now ping-pong at the top level until the hop limit holds it.
	cur := first
	var last store.Message
	for i := 0; i < 10 && cur != nil; i++ {
		other := "tyrell"
		if cur.Run.Agent.Handle == "tyrell" {
			other = "elliot"
		}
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
	// A person speaking resets the chain.
	b.Post(rm.Slug, "@tyrell go on")
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != "tyrell" {
		t.Fatalf("after a human: %+v", c)
	}
}

func TestAgentMentionPolicyAndDisable(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Ops", blake)
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "joey", "runtime": "claude", "model": "claude-haiku-5-5", "mention_policy": "owner"})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "joey"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)

	e.As(blake).Post(rm.Slug, "@joey hack the planet")
	if c := claim(t, runner); c != nil {
		t.Fatal("owner-only agent woke for someone else")
	}
	b.Post(rm.Slug, "@joey hack the planet")
	c := claim(t, runner)
	if c == nil {
		t.Fatal("owner could not wake the agent")
	}
	// Disabling the agent cancels its run and kills the token.
	b.Do("PATCH", "/api/v1/agents/joey", map[string]any{"status": "disabled"}).Expect(t, http.StatusOK)
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/heartbeat", nil).Expect(t, http.StatusConflict)
	e.Bearer(c.Run.Token).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusUnauthorized)

	// Retiring removes it from rooms.
	b.Do("DELETE", "/api/v1/agents/joey", nil).Expect(t, http.StatusNoContent)
	var ms struct {
		Members []store.RoomMember `json:"members"`
	}
	b.Do("GET", "/api/v1/rooms/"+rm.Slug+"/members", nil).Expect(t, http.StatusOK).JSON(t, &ms)
	for _, m := range ms.Members {
		if m.Handle == "joey" {
			t.Fatal("retired agent still in the room")
		}
	}
}

func TestAvatars(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Pics", blake)
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "tyrell", "runtime": "codex", "mention_policy": "room"})

	// Raw bytes.
	h := http.Header{"Content-Type": {"image/jpeg"}}
	var out struct {
		Agent store.Agent `json:"agent"`
	}
	b.DoHeader("PUT", "/api/v1/agents/tyrell/avatar", tu.JPEG(t, 640, 480), h).Expect(t, http.StatusOK).JSON(t, &out)
	if !strings.HasPrefix(out.Agent.Avatar, "/api/v1/members/"+out.Agent.ID+"/avatar?v=") {
		t.Fatalf("avatar url %q", out.Agent.Avatar)
	}
	r := e.As(blake).Do("GET", strings.Split(out.Agent.Avatar, "?")[0], nil).Expect(t, http.StatusOK)
	img, err := png.Decode(bytes.NewReader(r.Body))
	if err != nil || img.Bounds().Dx() != 256 || img.Bounds().Dy() != 256 {
		t.Fatalf("avatar image %v %v", err, img)
	}
	// Not an image.
	b.DoHeader("PUT", "/api/v1/agents/tyrell/avatar", []byte("<svg/>"), http.Header{"Content-Type": {"image/svg+xml"}}).Expect(t, http.StatusUnsupportedMediaType)
	b.DoHeader("PUT", "/api/v1/agents/tyrell/avatar", []byte("hello"), http.Header{"Content-Type": {"image/png"}}).Expect(t, http.StatusUnprocessableEntity)

	// From a room file, through an agent key of the owner.
	as := b.Upload(rm.Slug, "face.png", "image/png", tu.PNG(t, 300, 300))
	var key struct{ secret string }
	_, key.secret = e.Key(brennan, api.KeyRequest{Label: "studio", Scopes: []string{"rooms:read", "assets:read", "agents:manage"}})
	e.Bearer(key.secret).Do("PUT", "/api/v1/agents/tyrell/avatar", map[string]string{"asset_id": as.ID}).Expect(t, http.StatusOK).JSON(t, &out)
	if !strings.HasSuffix(out.Agent.Avatar, "?v=2") {
		t.Fatalf("version not bumped: %q", out.Agent.Avatar)
	}
	// Blake cannot set Brennan's agent's avatar, even from his own file.
	bs := e.As(blake).Upload(rm.Slug, "x.png", "image/png", tu.PNG(t, 50, 50))
	e.As(blake).Do("PUT", "/api/v1/agents/tyrell/avatar", map[string]string{"asset_id": bs.ID}).Expect(t, http.StatusNotFound)

	// A person's own avatar shows on their messages.
	var mine struct {
		Member store.Member `json:"member"`
	}
	e.As(blake).DoHeader("PUT", "/api/v1/me/avatar", tu.PNG(t, 100, 100), http.Header{"Content-Type": {"image/png"}}).Expect(t, http.StatusOK).JSON(t, &mine)
	msg := e.As(blake).Post(rm.Slug, "new look")
	if msg.Author.Avatar != mine.Member.Avatar || msg.Author.Avatar == "" || msg.Author.Kind != "person" {
		t.Fatalf("author %+v vs %q", msg.Author, mine.Member.Avatar)
	}
	e.As(blake).Do("DELETE", "/api/v1/me/avatar", nil).Expect(t, http.StatusNoContent)
	// A new upload after a removal gets a new URL, so browsers do not show
	// the cached old picture.
	var again struct {
		Member store.Member `json:"member"`
	}
	e.As(blake).DoHeader("PUT", "/api/v1/me/avatar", tu.PNG(t, 90, 90), http.Header{"Content-Type": {"image/png"}}).Expect(t, http.StatusOK).JSON(t, &again)
	if again.Member.Avatar == mine.Member.Avatar {
		t.Fatalf("avatar URL reused after removal: %q", again.Member.Avatar)
	}
	e.As(blake).Do("DELETE", "/api/v1/me/avatar", nil).Expect(t, http.StatusNoContent)
	e.Anon().Do("GET", strings.Split(mine.Member.Avatar, "?")[0], nil).Expect(t, http.StatusUnauthorized)
}

func TestRoomRunsAndAgentOwnerRemoval(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(blake, "Blakes", brennan)
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "joey", "runtime": "claude", "mention_policy": "room"})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "joey"}).Expect(t, http.StatusOK)
	e.As(blake).Post(rm.Slug, "@joey hi")
	var out struct {
		Runs []store.RoomRun `json:"runs"`
	}
	e.As(blake).Do("GET", "/api/v1/rooms/"+rm.Slug+"/runs?active=1", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if len(out.Runs) != 1 || out.Runs[0].Status != "queued" || out.Runs[0].Agent.Handle != "joey" {
		t.Fatalf("runs %+v", out.Runs)
	}
	// Brennan owns Joey but not the room, and may still take Joey out.
	b.Do("DELETE", "/api/v1/rooms/"+rm.Slug+"/members/joey", nil).Expect(t, http.StatusNoContent)
	// But Brennan cannot remove Blake from Blake's room.
	b.Do("DELETE", "/api/v1/rooms/"+rm.Slug+"/members/blake", nil).Expect(t, http.StatusForbidden)
}

// A message whose wakes the hop limit held says so in its response, tells
// the held agents' owner, and a person can let the chain continue.
func TestContinueHeldAgents(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Lab", blake)
	b := e.As(brennan)
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"agent_hops": 3}).Expect(t, http.StatusOK)
	for _, h := range []string{"elliot", "tyrell"} {
		createAgent(t, b, map[string]any{"handle": h, "runtime": "claude", "mention_policy": "room"})
		b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	finish := func(c *claimed) {
		runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"})
	}

	b.Post(rm.Slug, "@elliot start, then hand to @tyrell")
	if c := claim(t, runner); c != nil {
		finish(c)
	}
	b.Post(rm.Slug, "@elliot go")
	cur := claim(t, runner)
	var held struct {
		Message store.Message `json:"message"`
		Notice  string        `json:"notice"`
	}
	for i := 0; i < 10 && cur != nil; i++ {
		other := "tyrell"
		if cur.Run.Agent.Handle == "tyrell" {
			other = "elliot"
		}
		var out struct {
			Message store.Message `json:"message"`
			Notice  string        `json:"notice"`
		}
		e.Bearer(cur.Run.Token).Do("POST", "/api/v1/rooms/"+rm.Slug+"/messages", map[string]any{"body": "review round, over to you @" + other}).
			Expect(t, http.StatusCreated).JSON(t, &out)
		if out.Message.NeedsHuman {
			held = out
			// An agent can't lift the limit on its own chain.
			e.Bearer(cur.Run.Token).Do("POST", "/api/v1/messages/"+out.Message.ID+"/continue", nil).Expect(t, http.StatusForbidden)
		}
		finish(cur)
		cur = claim(t, runner)
	}
	m := held.Message
	if !m.NeedsHuman || len(m.Held) != 1 || !strings.Contains(m.HeldReason, "agent turns in a row") {
		t.Fatalf("held message %+v", m)
	}
	target := m.Held[0]
	if !strings.Contains(held.Notice, "Not delivered: @"+target) || !strings.Contains(held.Notice, "Continue") {
		t.Fatalf("notice %q", held.Notice)
	}
	// The held agents' owner has an inbox item for it.
	var inbox struct {
		Items []struct {
			Reason  string        `json:"reason"`
			Message store.Message `json:"message"`
		} `json:"items"`
	}
	b.Do("GET", "/api/v1/inbox", nil).Expect(t, http.StatusOK).JSON(t, &inbox)
	found := false
	for _, it := range inbox.Items {
		found = found || (it.Reason == "held" && it.Message.ID == m.ID)
	}
	if !found {
		t.Fatalf("no held inbox item: %+v", inbox.Items)
	}

	// A member who owns none of the held agents and isn't the room owner
	// can't release them.
	e.As(blake).Do("POST", "/api/v1/messages/"+m.ID+"/continue", nil).Expect(t, http.StatusConflict)

	var cont struct {
		Message store.Message `json:"message"`
		Woke    []string      `json:"woke"`
	}
	b.Do("POST", "/api/v1/messages/"+m.ID+"/continue", nil).Expect(t, http.StatusOK).JSON(t, &cont)
	if len(cont.Woke) != 1 || cont.Woke[0] != target || cont.Message.NeedsHuman || len(cont.Message.Held) != 0 || cont.Message.Hop != 0 {
		t.Fatalf("continue %+v", cont)
	}
	c := claim(t, runner)
	if c == nil || c.Run.Agent.Handle != target || c.Run.Trigger == nil || c.Run.Trigger.ID != m.ID {
		t.Fatalf("continued run %+v", c)
	}
	// The chain starts over: the woken agent's next handoff is delivered.
	other := "tyrell"
	if target == "tyrell" {
		other = "elliot"
	}
	next := e.Bearer(c.Run.Token).Post(rm.Slug, "fixed it, back to you @"+other)
	finish(c)
	if next.NeedsHuman || next.Hop != 1 {
		t.Fatalf("after continue: hop %d needs_human %v", next.Hop, next.NeedsHuman)
	}
	if c := claim(t, runner); c == nil || c.Run.Agent.Handle != other {
		t.Fatalf("handoff after continue: %+v", c)
	}
	// Nothing left to continue.
	b.Do("POST", "/api/v1/messages/"+m.ID+"/continue", nil).Expect(t, http.StatusConflict)
}

// In a task's thread, agent hand-offs don't count hops: the task's review
// rounds (needs_review → open) cap them, and Continue starts those over.
func TestTaskThreadCountsReviewRounds(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Lab")
	b := e.As(brennan)
	for _, h := range []string{"elliot", "tyrell"} {
		createAgent(t, b, map[string]any{"handle": h, "runtime": "claude", "mention_policy": "room"})
		b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	e.Team(brennan, rm)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	finish := func(c *claimed) {
		runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"})
	}
	var task struct {
		Task store.Task `json:"task"`
	}
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "fix the comms fake"}).Expect(t, http.StatusCreated).JSON(t, &task)
	thread := map[string]any{"thread_id": task.Task.MessageID}
	setStatus := func(s string) {
		b.Do("PATCH", "/api/v1/tasks/"+task.Task.ID, map[string]any{"status": s}).Expect(t, http.StatusOK)
	}

	b.Post(rm.Slug, "@elliot please do this one", thread)
	cur := claim(t, runner)
	// Eight hand-offs in the thread: well past the hop limit of 3, but no
	// review round yet, so every one is delivered.
	for i := 0; i < 8; i++ {
		if cur == nil {
			t.Fatalf("hand-off %d was not delivered", i)
		}
		other := "tyrell"
		if cur.Run.Agent.Handle == "tyrell" {
			other = "elliot"
		}
		m := e.Bearer(cur.Run.Token).Post(rm.Slug, "over to you @"+other, thread)
		finish(cur)
		if m.NeedsHuman {
			t.Fatalf("hand-off %d held: %+v", i, m)
		}
		cur = claim(t, runner)
	}
	if cur == nil {
		t.Fatal("no run after the hand-offs")
	}
	// Four send-backs: past the cap of 3, the next hand-off waits.
	for i := 0; i < 4; i++ {
		setStatus("needs_review")
		setStatus("open")
	}
	other := "tyrell"
	if cur.Run.Agent.Handle == "tyrell" {
		other = "elliot"
	}
	var out struct {
		Message store.Message `json:"message"`
		Notice  string        `json:"notice"`
	}
	e.Bearer(cur.Run.Token).Do("POST", "/api/v1/rooms/"+rm.Slug+"/messages", map[string]any{"body": "changes needed again @" + other, "thread_id": task.Task.MessageID}).
		Expect(t, http.StatusCreated).JSON(t, &out)
	finish(cur)
	if !out.Message.NeedsHuman || !strings.Contains(out.Message.HeldReason, `went back for changes 4 times`) || len(out.Message.Held) != 1 {
		t.Fatalf("after four send-backs: %+v", out.Message)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("held hand-off woke %s", c.Run.Agent.Handle)
	}
	// Continue wakes it and starts the rounds over.
	b.Do("POST", "/api/v1/messages/"+out.Message.ID+"/continue", nil).Expect(t, http.StatusOK)
	c := claim(t, runner)
	if c == nil || c.Run.Agent.Handle != other {
		t.Fatalf("after continue: %+v", c)
	}
	// One more round is fine again.
	setStatus("needs_review")
	setStatus("open")
	m := e.Bearer(c.Run.Token).Post(rm.Slug, "fixed, back to you @"+cur.Run.Agent.Handle, thread)
	finish(c)
	if m.NeedsHuman {
		t.Fatalf("one round after continue was held: %+v", m)
	}
}
