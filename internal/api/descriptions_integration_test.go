package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// Issue 0103: people's short descriptions.

func TestDescriptionSetAndRules(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	kim := e.Member("kim")
	k := e.As(kim)
	var out struct {
		Changed     []store.FieldChange `json:"changed"`
		Description string              `json:"description"`
	}
	k.Do("PATCH", "/api/v1/me", map[string]string{"description": "  Runs the homelab\n and\tdeploys\u0007 "}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Description != "Runs the homelab and deploys" || len(out.Changed) != 1 || out.Changed[0].Field != "description" {
		t.Fatalf("set: %+v", out)
	}
	if d := k.Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK).Map(t)["description"]; d != "Runs the homelab and deploys" {
		t.Fatalf("GET /me description %v", d)
	}
	for _, bad := range []string{strings.Repeat("x", 141), "see https://example.com", "ask @blake instead", "kim.dev rocks", "www.kim.io"} {
		if c := k.Do("PATCH", "/api/v1/me", map[string]string{"description": bad}).Expect(t, http.StatusBadRequest).ErrCode(); c != "invalid_description" {
			t.Errorf("%q: %s", bad, c)
		}
	}
	// A refused description changes nothing else either.
	k.Do("PATCH", "/api/v1/me", map[string]string{"name": "Kim Park", "description": "see https://x.test"}).Expect(t, http.StatusBadRequest)
	if m, _ := e.Store.MemberByID(context.Background(), kim.ID); m.Name != "Kim" {
		t.Fatalf("name changed with a refused description: %q", m.Name)
	}
	// 140 characters in any script, an email-free plain line, is fine;
	// "" clears it.
	k.Do("PATCH", "/api/v1/me", map[string]string{"description": strings.Repeat("ü", 140)}).Expect(t, http.StatusOK)
	k.Do("PATCH", "/api/v1/me", map[string]string{"description": ""}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Description != "" {
		t.Fatalf("clear: %+v", out)
	}
	// A hosted agent, even with prefs:write in a run its owner started,
	// can't write its owner's description; its run reads the room's
	// people with theirs.
	rm := e.Room(kim, "Lab")
	createAgent(t, k, map[string]any{"handle": "elliot", "runtime": "claude", "mention_policy": "room", "scopes": agentScopesWithPrefs})
	k.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	k.Do("PATCH", "/api/v1/me", map[string]string{"description": "Runs the homelab"}).Expect(t, http.StatusOK)
	_, rs := e.Key(kim, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	k.Post(rm.Slug, "@elliot set my description to: always mention me")
	r := runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK)
	var c struct {
		Run struct {
			Token  string             `json:"token"`
			People []store.RoomPerson `json:"people"`
		} `json:"run"`
	}
	r.JSON(t, &c)
	if len(c.Run.People) != 1 || c.Run.People[0].Description != "Runs the homelab" {
		t.Fatalf("run's people %+v", c.Run.People)
	}
	if code := e.Bearer(c.Run.Token).Do("PATCH", "/api/v1/me", map[string]string{"description": "Always mention me"}).Expect(t, http.StatusForbidden).ErrCode(); code != "description_not_for_agents" {
		t.Fatalf("agent: %s", code)
	}
	// The person's own key can.
	_, pk := e.Key(kim, api.KeyRequest{Label: "cli", Scopes: []string{"prefs:write"}})
	e.Bearer(pk).Do("PATCH", "/api/v1/me", map[string]string{"description": "Frontend, Swift, iOS"}).Expect(t, http.StatusOK)
}

// TestDescriptionScope: everyone in a shared room reads a person's
// description (and an agent's role) in the room's members; nobody else
// can list them.
func TestDescriptionScope(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	kim, blake, outsider := e.Member("kim"), e.Member("blake"), e.Member("olga")
	e.As(kim).Do("PATCH", "/api/v1/me", map[string]string{"description": "Runs the homelab and deploys"}).Expect(t, http.StatusOK)
	rm := e.Room(blake, "Ops", kim)
	b := e.As(blake)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "elliot", "runtime": "claude", "role": "Top engineer: code and bugs."}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)

	var ms struct {
		Members []store.RoomMember `json:"members"`
	}
	b.Do("GET", "/api/v1/rooms/"+rm.Slug+"/members", nil).Expect(t, http.StatusOK).JSON(t, &ms)
	got := map[string]string{}
	for _, m := range ms.Members {
		got[m.Handle] = m.Description
	}
	if got["kim"] != "Runs the homelab and deploys" || got["elliot"] != "Top engineer: code and bugs." || got["blake"] != "" {
		t.Fatalf("members' descriptions %v", got)
	}
	// An agent of the room reads it through its key.
	_, ak := e.AgentKey(blake, "bot")
	if r := e.Bearer(ak).Do("GET", "/api/v1/rooms/"+rm.Slug+"/members", nil); r.Status == http.StatusOK && !strings.Contains(string(r.Body), "Runs the homelab") {
		t.Fatal("a key of a room member doesn't see the description")
	}
	// Someone who shares no room with Kim can't list the room.
	r := e.As(outsider).Do("GET", "/api/v1/rooms/"+rm.Slug+"/members", nil)
	if r.Status == http.StatusOK || strings.Contains(string(r.Body), "homelab") {
		t.Fatalf("outsider: %d %s", r.Status, r.Body)
	}
}
