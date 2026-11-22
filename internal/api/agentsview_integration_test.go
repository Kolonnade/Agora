package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// The Agents page's view is a pref (0039): list by default, saved and read
// back, refused when bad, and among the settings an agent with prefs:write
// may change for its owner when the owner asks (0016).
func TestAgentsViewPref(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Studio")
	b := e.As(brennan)

	var got prefsOut
	b.Do("GET", "/api/v1/me/prefs", nil).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Prefs.AgentsView != "list" {
		t.Fatalf("default %+v", got.Prefs)
	}
	var setting *store.PrefSetting
	for i := range got.Settings {
		if got.Settings[i].Key == "agents_view" {
			setting = &got.Settings[i]
		}
	}
	if setting == nil || setting.Default != "list" || len(setting.Values) != 2 || setting.Values[1].Value != "grid" {
		t.Fatalf("agents_view setting %+v", setting)
	}
	r := b.Do("PATCH", "/api/v1/me/prefs", map[string]string{"agents_view": "cards"}).Expect(t, http.StatusBadRequest)
	if !strings.Contains(string(r.Body), "list|grid") {
		t.Fatalf("bad value error %s", r.Body)
	}
	var out prefsOut
	b.Do("PATCH", "/api/v1/me/prefs", map[string]string{"agents_view": "grid"}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Prefs.AgentsView != "grid" || out.Prefs.Theme != "phosphor" || len(out.Changed) != 1 {
		t.Fatalf("set %+v", out)
	}
	if p := prefsOf(t, b); p.AgentsView != "grid" {
		t.Fatalf("read back %+v", p)
	}
	// Changing another setting keeps it.
	b.Do("PATCH", "/api/v1/me/prefs", map[string]string{"theme": "amber"}).Expect(t, http.StatusOK)
	if p := prefsOf(t, b); p.AgentsView != "grid" || p.Theme != "amber" {
		t.Fatalf("after a theme change %+v", p)
	}

	// An agent with prefs:write switches it back when its owner asks.
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude", "scopes": agentScopesWithPrefs})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	b.Post(rm.Slug, "@elliot show my agents as a list again")
	c := claim(t, e.Bearer(rs))
	if c == nil {
		t.Fatal("no run")
	}
	out = prefsOut{}
	e.Bearer(c.Run.Token).Do("PATCH", "/api/v1/me/prefs", map[string]string{"agents_view": "list"}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Prefs.AgentsView != "list" || len(out.Changed) != 1 || out.Changed[0] != (store.PrefChange{Key: "agents_view", From: "grid", To: "list"}) {
		t.Fatalf("agent set %+v", out)
	}
}
