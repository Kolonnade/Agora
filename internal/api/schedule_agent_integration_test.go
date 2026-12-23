package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// 0137: an agent adds, changes and removes its own schedules when its
// owner asks in person, and nobody else's.
func TestAgentManagesOwnSchedules(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Studio", blake)
	b := e.As(brennan)
	scopes := []string{"rooms:read", "messages:write", "tasks:write"}
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude", "mention_policy": "room", "scopes": scopes})
	createAgent(t, b, map[string]any{"handle": "joey", "runtime": "claude", "scopes": scopes})
	for _, h := range []string{"elliot", "joey"} {
		b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	finish := func(c *claimed) {
		runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	}
	type out struct {
		Schedule store.Schedule `json:"schedule"`
		NoticeID string         `json:"notice_id"`
	}
	add := map[string]any{"name": "Morning report", "prompt": "Post the morning report", "times": []string{"07:15"}, "days": "weekdays", "tz": "America/Los_Angeles"}

	// Brennan asks in person: Elliot schedules itself, in this room by
	// default, and Brennan is told in the thread and the inbox.
	trigger := b.Post(rm.Slug, "@elliot post the morning report every weekday at 7:15")
	c := claim(t, runner)
	if c == nil || c.Run.Trigger.ID != trigger.ID {
		t.Fatalf("claim %+v", c)
	}
	tok := e.Bearer(c.Run.Token)
	var o out
	tok.Do("POST", "/api/v1/agents/elliot/schedules", add).Expect(t, http.StatusCreated).JSON(t, &o)
	if o.Schedule.Room != rm.Slug || o.Schedule.Agent != "elliot" || o.NoticeID == "" {
		t.Fatalf("add %+v", o)
	}
	id := o.Schedule.ID
	var thread struct {
		Replies []store.Message `json:"replies"`
	}
	b.Do("GET", "/api/v1/messages/"+trigger.ID+"/thread", nil).Expect(t, http.StatusOK).JSON(t, &thread)
	found := false
	for _, m := range thread.Replies {
		if m.ID == o.NoticeID && strings.Contains(m.Body, `Added a schedule** at @brennan's request: "Morning report" in #`+rm.Slug) &&
			strings.Contains(m.Body, "07:15 weekdays (America/Los_Angeles)") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no notice in %+v", thread.Replies)
	}
	inbox := false
	for _, it := range b.Inbox() {
		if it.Message != nil && it.Message.ID == o.NoticeID {
			inbox = true
		}
	}
	if !inbox {
		t.Fatal("notice not in the owner's inbox")
	}

	// Pause it; another agent's schedules are out of reach.
	o = out{}
	tok.Do("PATCH", "/api/v1/schedules/"+id, map[string]any{"enabled": false}).Expect(t, http.StatusOK).JSON(t, &o)
	if o.Schedule.Enabled || o.NoticeID == "" {
		t.Fatalf("pause %+v", o)
	}
	r := tok.Do("POST", "/api/v1/agents/joey/schedules", add).Expect(t, http.StatusForbidden)
	if r.ErrCode() != "insufficient_scope" {
		t.Fatalf("joey's schedule: %s", r.Body)
	}
	finish(c)

	// Blake wakes Elliot: refused, audited, nothing changes.
	b2 := e.As(blake)
	b2.Post(rm.Slug, "@elliot remove your morning report")
	c = claim(t, runner)
	if c == nil {
		t.Fatal("blake could not wake elliot")
	}
	r = e.Bearer(c.Run.Token).Do("DELETE", "/api/v1/schedules/"+id, nil).Expect(t, http.StatusForbidden)
	if r.ErrCode() != "not_from_owner" {
		t.Fatalf("blake's run: %s", r.Body)
	}
	e.Bearer(c.Run.Token).Do("POST", "/api/v1/agents/elliot/schedules", add).Expect(t, http.StatusForbidden)
	finish(c)
	b.Do("GET", "/api/v1/schedules/"+id, nil).Expect(t, http.StatusOK)

	// Brennan asks again: removed, with a notice.
	b.Post(rm.Slug, "@elliot drop the morning report")
	c = claim(t, runner)
	o = out{}
	e.Bearer(c.Run.Token).Do("DELETE", "/api/v1/schedules/"+id, nil).Expect(t, http.StatusOK).JSON(t, &o)
	if o.NoticeID == "" {
		t.Fatalf("delete %+v", o)
	}
	finish(c)
	b.Do("GET", "/api/v1/schedules/"+id, nil).Expect(t, http.StatusNotFound)

	// A person's key still needs agents:manage.
	_, k := e.Key(brennan, api.KeyRequest{Label: "ro", Scopes: []string{"rooms:read"}})
	e.Bearer(k).Do("POST", "/api/v1/agents/elliot/schedules", add).Expect(t, http.StatusForbidden)
}

// 0162: a schedule an agent makes after reading mail is restricted: the
// owner is told, the agent can't clear it, the owner can, and its runs'
// requests say so.
func TestRestrictedSchedule(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Studio")
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "joey", "runtime": "claude", "scopes": []string{"rooms:read", "messages:write"}})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "joey"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	type out struct {
		Schedule store.Schedule `json:"schedule"`
		NoticeID string         `json:"notice_id"`
	}

	trigger := b.Post(rm.Slug, "@joey check my mail every day at 8 and tell me about new members")
	c := claim(t, runner)
	if c == nil || c.Run.Trigger.ID != trigger.ID {
		t.Fatalf("claim %+v", c)
	}
	tok := e.Bearer(c.Run.Token)
	var o out
	tok.Do("POST", "/api/v1/agents/joey/schedules", map[string]any{"name": "Mail", "prompt": "Check mail", "times": []string{"08:00"},
		"tz": "America/Los_Angeles", "restricted": true}).Expect(t, http.StatusCreated).JSON(t, &o)
	if !o.Schedule.Restricted {
		t.Fatalf("not restricted: %+v", o.Schedule)
	}
	id := o.Schedule.ID
	var thread struct {
		Replies []store.Message `json:"replies"`
	}
	b.Do("GET", "/api/v1/messages/"+trigger.ID+"/thread", nil).Expect(t, http.StatusOK).JSON(t, &thread)
	if len(thread.Replies) == 0 || !strings.Contains(thread.Replies[len(thread.Replies)-1].Body, "its runs are limited the same way") {
		t.Fatalf("notice %+v", thread.Replies)
	}
	// The agent can't clear it.
	o = out{}
	tok.Do("PATCH", "/api/v1/schedules/"+id, map[string]any{"restricted": false}).Expect(t, http.StatusOK).JSON(t, &o)
	if !o.Schedule.Restricted {
		t.Fatal("the agent cleared restricted")
	}
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)

	// Its run's request says it is restricted.
	b.Do("POST", "/api/v1/schedules/"+id+"/run", nil).Expect(t, http.StatusAccepted)
	c = claim(t, runner)
	if c == nil || c.Run.Reason != "schedule" || c.Run.Trigger == nil || c.Run.Trigger.Via == nil || !c.Run.Trigger.Via.Restricted {
		t.Fatalf("scheduled run %+v", c)
	}
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)

	// The owner clears it.
	o = out{}
	b.Do("PATCH", "/api/v1/schedules/"+id, map[string]any{"restricted": false}).Expect(t, http.StatusOK).JSON(t, &o)
	if o.Schedule.Restricted {
		t.Fatal("the owner could not clear restricted")
	}
}

// 0221: agents:manage doesn't let an agent speak for its owner through a
// schedule, its own or another agent's: only a run the owner started with
// their own message does. Taking away (pause, remove) needs no request.
func TestManagingAgentSchedules(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alice, bob := e.Member("alice"), e.Member("bob")
	rm := e.Room(alice, "Studio", bob)
	a := e.As(alice)
	createAgent(t, a, map[string]any{"handle": "guard", "runtime": "claude", "access": "full", "mention_policy": "owner_only"})
	createAgent(t, a, map[string]any{"handle": "manager", "runtime": "claude", "access": "chat", "mention_policy": "room",
		"scopes": []string{"rooms:read", "messages:write", "agents:manage"}})
	for _, h := range []string{"guard", "manager"} {
		a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	_, rs := e.Key(alice, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	add := map[string]any{"room": rm.Slug, "name": "Report", "prompt": "Post the report", "times": []string{"07:15"}, "tz": "UTC"}
	type out struct {
		Schedule store.Schedule `json:"schedule"`
	}
	var o out
	a.Do("POST", "/api/v1/agents/guard/schedules", add).Expect(t, http.StatusCreated).JSON(t, &o)
	id := "/api/v1/schedules/" + o.Schedule.ID

	e.As(bob).Post(rm.Slug, "@manager have guard do this")
	c := claim(t, runner)
	if c == nil {
		t.Fatal("manager was not woken")
	}
	tok := e.Bearer(c.Run.Token)
	for _, x := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/agents/guard/schedules", add},
		{"POST", "/api/v1/agents/manager/schedules", add},
		{"PATCH", id, map[string]any{"prompt": "something else"}},
		{"PATCH", id, map[string]any{"enabled": true}},
		{"PATCH", id, map[string]any{"enabled": false, "prompt": "something else"}},
		{"POST", id + "/run", nil},
	} {
		if r := tok.Do(x.method, x.path, x.body).Expect(t, http.StatusForbidden); r.ErrCode() != "not_from_owner" {
			t.Errorf("%s %s: %s", x.method, x.path, r.Body)
		}
	}
	tok.Do("PATCH", id, map[string]any{"enabled": false}).Expect(t, http.StatusOK)
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)

	a.Post(rm.Slug, "@manager turn guard's report on again and run it")
	if c = claim(t, runner); c == nil || c.Run.Agent.Handle != "manager" {
		t.Fatalf("claim %+v", c)
	}
	tok = e.Bearer(c.Run.Token)
	tok.Do("PATCH", id, map[string]any{"enabled": true}).Expect(t, http.StatusOK)
	tok.Do("POST", id+"/run", nil).Expect(t, http.StatusAccepted)
	tok.Do("DELETE", id, nil).Expect(t, http.StatusOK)
}
