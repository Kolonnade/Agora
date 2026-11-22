package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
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
	if err != nil || rm.AgentHops == nil || *rm.AgentHops != 2 || rm.AgentBudget != nil || !rm.RouteAgentMessages || rm.AgentHopsCheck {
		t.Fatalf("room %+v %v", rm, err)
	}
	// System 1 at the hop limit: off by default, the owner turns it on, and
	// members who can't change it are told.
	body = expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, `name="hops_check"`, "never past twice the limit (2 × 2")
	if strings.Contains(body, `name="hops_check" value="1" checked`) {
		t.Error("the hop-limit check is on by default")
	}
	if w := e.post("/r/"+slug+"/settings", e.alex, url.Values{"section": {"agents"}, "hops": {"2"}, "hops_check": {"1"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("hops check: %d %s", w.Code, clip(w.Body.String()))
	}
	if rm, _ = e.st.RoomFor(context.Background(), slug, e.alex.ID); !rm.AgentHopsCheck || rm.RouteAgentMessages {
		t.Fatalf("room %+v", rm)
	}
	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, `name="hops_check" value="1" checked`)
	expect(t, e.get("/r/"+slug+"/settings", e.mina), 200, "at the limit System 1 may let a hand-off that brings new work go on, up to twice that")
	expect(t, e.post("/r/"+slug+"/settings", e.alex, url.Values{"section": {"agents"}, "hops": {"99"}}), 422, "Agent messages in a row must be between 0 and 10.")
	expect(t, e.post("/r/"+slug+"/settings", e.alex, url.Values{"section": {"agents"}, "hops": {"two"}}), 422, "whole numbers")
	expect(t, e.post("/r/"+slug+"/settings", e.mina, url.Values{"section": {"agents"}, "hops": {"5"}}), 403)
}

// A message whose agent wake was held shows Continue to the people who can
// release it, and the button wakes the agent.
func TestContinueHeldButton(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	slug := e.createRoom(e.alex, "loop")
	e.addMember(slug, e.alex, e.mina)
	for _, h := range []string{"fizz", "buzz"} {
		if w := e.post("/agents", e.mina, url.Values{"name": {h}, "handle": {h}, "runtime": {"opencode"}, "scopes": {"rooms:read", "messages:write"}}); w.Code != http.StatusSeeOther {
			t.Fatalf("create %s: %d", h, w.Code)
		}
		if w := e.post("/r/"+slug+"/members", e.mina, url.Values{"kind": {"agent"}, "member": {h}, "wake": {"room"}}); w.Code != http.StatusSeeOther {
			t.Fatalf("add %s: %d", h, w.Code)
		}
	}
	fizz, _ := e.st.MemberByHandleOrEmail(ctx, "fizz")
	buzz, _ := e.st.MemberByHandleOrEmail(ctx, "buzz")
	rm, err := e.st.RoomFor(ctx, slug, e.alex.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Fizz hands to Buzz, and the guard held it as going in circles.
	m, err := e.st.PostMessage(ctx, store.Post{RoomID: rm.ID, AuthorID: fizz.ID, Body: "@buzz over to you",
		Hold: map[string]bool{buzz.ID: true}, HoldReason: "going in circles"}, store.DefaultLimits)
	if err != nil || !m.NeedsHuman || len(m.Held) != 1 || m.Held[0] != "buzz" {
		t.Fatalf("held post %+v %v", m, err)
	}
	action := "/r/" + slug + "/m/" + m.ID + "/continue"
	// Mina owns Buzz and Alex owns the room: both see Continue.
	expect(t, e.get("/r/"+slug, e.mina), 200, "Agents paused: going in circles, so @buzz was not woken", `action="`+action+`"`)
	expect(t, e.get("/r/"+slug, e.alex), 200, `action="`+action+`"`)
	if w := e.post(action, e.mina, url.Values{}); w.Code != http.StatusSeeOther {
		t.Fatalf("continue: %d %s", w.Code, clip(w.Body.String()))
	}
	body := expect(t, e.get("/r/"+slug, e.mina), 200)
	if strings.Contains(body, "Agents paused") || strings.Contains(body, action) {
		t.Error("the notice stayed after Continue")
	}
	runs, err := e.st.RunsForAgent(ctx, buzz.ID, 10)
	if err != nil || len(runs) != 1 || runs[0].Status != "queued" {
		t.Fatalf("buzz runs %+v %v", runs, err)
	}
}

// A person's send key is saved in Settings → Profile and reaches every
// composer.
func TestSendKeySetting(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "keys")
	expect(t, e.get("/r/"+slug, e.alex), 200, `data-send-key="mod" data-send-key-touch="button"`)
	expect(t, e.get("/settings/profile", e.alex), 200, "Sending messages", `name="send_key" value="mod" checked`)
	if w := e.post("/settings/profile/prefs", e.alex, url.Values{"send_key": {"enter"}, "send_key_touch": {"enter"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/settings/profile?done=prefs", e.alex), 200, "Saved.", `name="send_key" value="enter" checked`, `name="send_key_touch" value="enter" checked`)
	expect(t, e.get("/r/"+slug, e.alex), 200, `data-send-key="enter" data-send-key-touch="enter"`)
	// Someone else keeps the default.
	e.addMember(slug, e.alex, e.mina)
	expect(t, e.get("/r/"+slug, e.mina), 200, `data-send-key="mod"`)
	// Nonsense is refused.
	if w := e.post("/settings/profile/prefs", e.alex, url.Values{"send_key": {"space"}, "send_key_touch": {"enter"}}); w.Code < 400 {
		t.Fatalf("bad key saved: %d", w.Code)
	}
}
