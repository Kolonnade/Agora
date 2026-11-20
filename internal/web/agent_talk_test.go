package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestAgentWakeAndAgentTalkSettings(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "hack")
	e.addMember(slug, e.alex, e.mina)
	if w := e.post("/agents", e.mina, url.Values{"name": {"Fizz"}, "handle": {"fizz"}, "runtime": {"opencode"}, "scopes": {"rooms:read", "messages:write"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", w.Code, clip(w.Body.String()))
	}
	// Adding asks who may wake it, "anyone in this room" first, with the
	// trade-off spelled out.
	expect(t, e.get("/r/"+slug+"/settings", e.mina), 200, "Who can wake your agents in this room", `name="wake" value="room" checked`, "your Claude Code, Codex or OpenCode subscription")
	if w := e.post("/r/"+slug+"/members", e.mina, url.Values{"kind": {"agent"}, "member": {"fizz"}, "wake": {"room"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("add: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/r/"+slug+"/settings", e.mina), 200, "anyone here, people and agents, can wake it", `id="wake-fizz"`)
	// Alex sees the setting but cannot change it.
	body := expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, "anyone here, people and agents, can wake it")
	if strings.Contains(body, `id="wake-fizz"`) {
		t.Error("the room's owner can change another person's agent's wake setting")
	}
	// Mina narrows it.
	if w := e.post("/r/"+slug+"/members", e.mina, url.Values{"kind": {"wake"}, "member": {"fizz"}, "wake": {"owner"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("wake: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/r/"+slug+"/settings", e.mina), 200, "only its owner can wake it here")

	// The owner sets the room's agent limits; blank means the default.
	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, "Agents talking to agents", `name="hops"`)
	if w := e.post("/r/"+slug+"/settings", e.alex, url.Values{"section": {"agents"}, "hops": {"2"}, "budget": {""}, "route_agents": {"1"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("limits: %d %s", w.Code, clip(w.Body.String()))
	}
	rm, err := e.st.RoomFor(context.Background(), slug, e.alex.ID)
	if err != nil || rm.AgentHops == nil || *rm.AgentHops != 2 || rm.AgentBudget != nil || !rm.RouteAgentMessages {
		t.Fatalf("room %+v %v", rm, err)
	}
	expect(t, e.post("/r/"+slug+"/settings", e.alex, url.Values{"section": {"agents"}, "hops": {"99"}}), 422, "Agent messages in a row must be between 0 and 10.")
	expect(t, e.post("/r/"+slug+"/settings", e.alex, url.Values{"section": {"agents"}, "hops": {"two"}}), 422, "whole numbers")
	expect(t, e.post("/r/"+slug+"/settings", e.mina, url.Values{"section": {"agents"}, "hops": {"5"}}), 403)
}
