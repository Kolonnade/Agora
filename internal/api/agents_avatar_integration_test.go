package api_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// agents:avatar sets and removes avatars and nothing else: an agent's run
// token only its own, a person's key the agents that person owns (0047).
func TestAgentsAvatarScope(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	lab := e.Room(brennan, "Lab")
	den := e.Room(blake, "Den") // Brennan and his agents are not in it.
	b := e.As(brennan)

	createAgent(t, b, map[string]any{"handle": "painter", "runtime": "claude",
		"scopes": []string{"rooms:read", "assets:read", "agents:avatar"}})
	createAgent(t, b, map[string]any{"handle": "sibling", "runtime": "claude", "scopes": []string{"rooms:read"}})
	createAgent(t, b, map[string]any{"handle": "boss", "runtime": "claude", "scopes": []string{"rooms:read", "assets:read", "agents:manage"}})
	createAgent(t, e.As(blake), map[string]any{"handle": "rival", "runtime": "claude"})
	for _, h := range []string{"painter", "boss"} {
		b.Do("POST", "/api/v1/rooms/"+lab.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	inLab := b.Upload(lab.Slug, "face.png", "image/png", tu.PNG(t, 120, 120))
	inDen := e.As(blake).Upload(den.Slug, "secret.png", "image/png", tu.PNG(t, 80, 80))

	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	b.Post(lab.Slug, "@painter give yourself a face")
	c := claim(t, runner)
	if c == nil || c.Run.Agent.Handle != "painter" {
		t.Fatalf("claim %+v", c)
	}
	tok := e.Bearer(c.Run.Token)
	png := http.Header{"Content-Type": {"image/png"}}

	avatarOf := func(h string) string {
		t.Helper()
		var out struct {
			Agent store.Agent `json:"agent"`
		}
		b.Do("GET", "/api/v1/agents/"+h, nil).Expect(t, http.StatusOK).JSON(t, &out)
		return out.Agent.Avatar
	}
	expect := func(r *tu.Resp, status int, code string) {
		t.Helper()
		if r.Status != status || (code != "" && r.ErrCode() != code) {
			t.Fatalf("want %d %s, got %d %s", status, code, r.Status, r.Body)
		}
	}

	// The agent's own avatar: bytes, a file in its room, and removal.
	expect(tok.DoHeader("PUT", "/api/v1/agents/painter/avatar", tu.PNG(t, 200, 200), png), http.StatusOK, "")
	if avatarOf("painter") == "" {
		t.Fatal("painter has no avatar")
	}
	expect(tok.Do("PUT", "/api/v1/agents/@painter/avatar", map[string]string{"asset_id": inLab.ID}), http.StatusOK, "")
	expect(tok.Do("DELETE", "/api/v1/agents/painter/avatar", nil), http.StatusNoContent, "")
	if a := avatarOf("painter"); a != "" {
		t.Fatalf("avatar not removed: %q", a)
	}
	// A file in a room the agent isn't in is not found, and nothing changes.
	expect(tok.Do("PUT", "/api/v1/agents/painter/avatar", map[string]string{"asset_id": inDen.ID}), http.StatusNotFound, "")
	if a := avatarOf("painter"); a != "" {
		t.Fatalf("avatar set from another room's file: %q", a)
	}

	// Its owner's other agents too (widened on 2026-11-22), but never
	// another owner's agent.
	expect(tok.DoHeader("PUT", "/api/v1/agents/sibling/avatar", tu.PNG(t, 64, 64), png), http.StatusOK, "")
	if a := avatarOf("sibling"); a == "" {
		t.Fatal("sibling's avatar was not set")
	}
	expect(tok.Do("DELETE", "/api/v1/agents/sibling/avatar", nil), http.StatusNoContent, "")
	if a := avatarOf("sibling"); a != "" {
		t.Fatalf("sibling's avatar not removed: %q", a)
	}
	expect(tok.DoHeader("PUT", "/api/v1/agents/rival/avatar", tu.PNG(t, 64, 64), png), http.StatusNotFound, "")
	if a := avatarOf("rival"); a != "" {
		t.Fatalf("another owner's agent's avatar changed: %q", a)
	}

	// Nothing else: every other agent endpoint, and a person's avatar.
	for _, rq := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/agents", map[string]any{"handle": "kid", "runtime": "claude"}},
		{"PATCH", "/api/v1/agents/painter", map[string]any{"name": "Picasso"}},
		{"PATCH", "/api/v1/agents/painter", map[string]any{"scopes": []string{"rooms:read", "agents:manage"}}},
		{"DELETE", "/api/v1/agents/sibling", nil},
		{"POST", "/api/v1/agents/painter/profiles", map[string]any{"name": "B", "runtime": "codex"}},
		{"PATCH", "/api/v1/agents/painter/profiles/A", map[string]any{"model": "x"}},
		{"DELETE", "/api/v1/agents/painter/profiles/A", nil},
		{"POST", "/api/v1/runs/" + c.Run.ID + "/cancel", nil},
	} {
		r := tok.Do(rq.method, rq.path, rq.body)
		if r.Status != http.StatusForbidden || r.ErrCode() != "missing_scope" {
			t.Fatalf("%s %s: want 403 missing_scope, got %d %s", rq.method, rq.path, r.Status, r.Body)
		}
	}
	expect(tok.DoHeader("PUT", "/api/v1/me/avatar", tu.PNG(t, 64, 64), png), http.StatusForbidden, "session_required")
	expect(tok.Do("DELETE", "/api/v1/me/avatar", nil), http.StatusForbidden, "session_required")

	// A person's key with agents:avatar: the agents that person owns.
	_, ks := e.Key(brennan, api.KeyRequest{Label: "pics", Scopes: []string{"rooms:read", "assets:read", "agents:avatar"}})
	key := e.Bearer(ks)
	expect(key.DoHeader("PUT", "/api/v1/agents/sibling/avatar", tu.PNG(t, 64, 64), png), http.StatusOK, "")
	expect(key.Do("PUT", "/api/v1/agents/painter/avatar", map[string]string{"asset_id": inLab.ID}), http.StatusOK, "")
	expect(key.Do("DELETE", "/api/v1/agents/sibling/avatar", nil), http.StatusNoContent, "")
	expect(key.DoHeader("PUT", "/api/v1/agents/rival/avatar", tu.PNG(t, 64, 64), png), http.StatusNotFound, "")
	expect(key.Do("PUT", "/api/v1/agents/sibling/avatar", map[string]string{"asset_id": inDen.ID}), http.StatusNotFound, "")
	expect(key.Do("PATCH", "/api/v1/agents/sibling", map[string]any{"name": "Sib"}), http.StatusForbidden, "missing_scope")
	expect(key.DoHeader("PUT", "/api/v1/me/avatar", tu.PNG(t, 64, 64), png), http.StatusForbidden, "session_required")
	// The asset_id form still needs assets:read.
	_, ns := e.Key(brennan, api.KeyRequest{Label: "noread", Scopes: []string{"rooms:read", "agents:avatar"}})
	expect(e.Bearer(ns).Do("PUT", "/api/v1/agents/sibling/avatar", map[string]string{"asset_id": inLab.ID}), http.StatusForbidden, "missing_scope")
	// Without either scope the 403 names agents:avatar.
	_, ro := e.Key(brennan, api.KeyRequest{Label: "ro", Preset: "read-only"})
	r := e.Bearer(ro).Do("DELETE", "/api/v1/agents/sibling/avatar", nil)
	if r.Status != http.StatusForbidden || r.ErrCode() != "missing_scope" {
		t.Fatalf("read-only key: %d %s", r.Status, r.Body)
	}
	var miss struct {
		Error struct {
			Scope string `json:"scope"`
		} `json:"error"`
	}
	r.JSON(t, &miss)
	if miss.Error.Scope != "agents:avatar" {
		t.Fatalf("missing scope named %q", miss.Error.Scope)
	}

	// agents:manage still works, with today's rules: a run token with it may
	// set a sibling's avatar, and a person's key with it too.
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	b.Post(lab.Slug, "@boss tidy the faces")
	cb := claim(t, runner)
	if cb == nil || cb.Run.Agent.Handle != "boss" {
		t.Fatalf("claim %+v", cb)
	}
	boss := e.Bearer(cb.Run.Token)
	expect(boss.DoHeader("PUT", "/api/v1/agents/sibling/avatar", tu.PNG(t, 64, 64), png), http.StatusOK, "")
	expect(boss.Do("PUT", "/api/v1/agents/painter/avatar", map[string]string{"asset_id": inLab.ID}), http.StatusOK, "")
	expect(boss.Do("DELETE", "/api/v1/agents/sibling/avatar", nil), http.StatusNoContent, "")
	expect(boss.Do("PUT", "/api/v1/agents/boss/avatar", map[string]string{"asset_id": inDen.ID}), http.StatusNotFound, "")
	expect(boss.DoHeader("PUT", "/api/v1/agents/rival/avatar", tu.PNG(t, 64, 64), png), http.StatusNotFound, "")
	_, ms := e.Key(brennan, api.KeyRequest{Label: "studio", Scopes: []string{"rooms:read", "agents:manage"}})
	expect(e.Bearer(ms).DoHeader("PUT", "/api/v1/agents/painter/avatar", tu.PNG(t, 64, 64), png), http.StatusOK, "")

	// Granting (0020): agents:manage includes agents:avatar, so an agent with
	// it may give agents:avatar to a sibling or a new agent, and a new
	// agent's cut-down defaults include it.
	var out struct {
		Agent store.Agent `json:"agent"`
	}
	boss.Do("PATCH", "/api/v1/agents/sibling", map[string]any{"scopes": []string{"rooms:read", "agents:avatar"}}).Expect(t, http.StatusOK).JSON(t, &out)
	if !slices.Contains(out.Agent.Scopes, "agents:avatar") {
		t.Fatalf("sibling scopes %v", out.Agent.Scopes)
	}
	kid := createAgent(t, boss, map[string]any{"handle": "kid", "runtime": "claude"})
	if !slices.Equal(kid.Scopes, []string{"rooms:read", "assets:read", "agents:avatar"}) {
		t.Fatalf("kid's default scopes %v", kid.Scopes)
	}
	createAgent(t, boss, map[string]any{"handle": "kid2", "runtime": "claude", "scopes": []string{"agents:avatar"}})
	// It still can't hand out a scope it lacks.
	boss.Do("POST", "/api/v1/agents", map[string]any{"handle": "kid3", "runtime": "claude", "scopes": []string{"agents:avatar", "rooms:delete"}}).
		Expect(t, http.StatusForbidden)

	// A new agent's defaults include agents:avatar; the "agent" key preset
	// does not.
	if fresh := createAgent(t, b, map[string]any{"handle": "fresh", "runtime": "claude"}); !slices.Contains(fresh.Scopes, "agents:avatar") {
		t.Fatalf("default agent scopes %v", fresh.Scopes)
	}
	var kout struct {
		Key store.APIKey `json:"key"`
	}
	b.Do("POST", "/api/v1/keys", api.KeyRequest{Label: "bot", Preset: "agent"}).Expect(t, http.StatusCreated).JSON(t, &kout)
	if slices.Contains(kout.Key.Scopes, "agents:avatar") {
		t.Fatalf("agent preset %v", kout.Key.Scopes)
	}
}

// An agent that can't manage agents can't grant agents:avatar either: with
// agents:avatar alone it can't reach the create and update endpoints.
func TestAgentsAvatarCannotBeGrantedWithoutManage(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	lab := e.Room(brennan, "Lab")
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "painter", "runtime": "claude", "scopes": []string{"rooms:read", "agents:avatar"}})
	createAgent(t, b, map[string]any{"handle": "plain", "runtime": "claude", "scopes": []string{"rooms:read"}})
	b.Do("POST", "/api/v1/rooms/"+lab.Slug+"/members", map[string]string{"member": "painter"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	b.Post(lab.Slug, "@painter hi")
	c := claim(t, e.Bearer(rs))
	tok := e.Bearer(c.Run.Token)
	tok.Do("PATCH", "/api/v1/agents/plain", map[string]any{"scopes": []string{"rooms:read", "agents:avatar"}}).Expect(t, http.StatusForbidden)
	tok.Do("POST", "/api/v1/agents", map[string]any{"handle": "kid", "runtime": "claude", "scopes": []string{"agents:avatar"}}).Expect(t, http.StatusForbidden)
	var out struct {
		Agent store.Agent `json:"agent"`
	}
	b.Do("GET", "/api/v1/agents/plain", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if slices.Contains(out.Agent.Scopes, "agents:avatar") {
		t.Fatalf("plain got agents:avatar: %v", out.Agent.Scopes)
	}
}
