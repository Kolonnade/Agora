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

type prefsOut struct {
	Member struct {
		ID     string `json:"id"`
		Handle string `json:"handle"`
	} `json:"member"`
	Prefs    store.Prefs         `json:"prefs"`
	Settings []store.PrefSetting `json:"settings"`
	Changed  []store.PrefChange  `json:"changed"`
	NoticeID string              `json:"notice_id"`
}

func prefsOf(t *testing.T, c *tu.Client) store.Prefs {
	t.Helper()
	var out prefsOut
	c.Do("GET", "/api/v1/me/prefs", nil).Expect(t, http.StatusOK).JSON(t, &out)
	return out.Prefs
}

func auditCount(t *testing.T, e *tu.Env, memberID, action string) int {
	t.Helper()
	var n int
	if err := e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE member_id = $1 AND action = $2`, memberID, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

var agentScopesWithPrefs = []string{"rooms:read", "messages:write", "tasks:write", "assets:read", "assets:write", "prefs:write"}

func TestAgentChangesOwnersPrefs(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Studio", blake)
	b := e.As(brennan)
	// Room policy, so Blake can wake it too: the server, not the
	// mention policy, must stop Blake changing Brennan's settings.
	elliot := createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude", "mention_policy": "room", "scopes": agentScopesWithPrefs})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	finish := func(c *claimed) {
		runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	}

	// Brennan asks in person: allowed, and only Brennan's settings change.
	trigger := b.Post(rm.Slug, "@elliot make Return send my messages")
	c := claim(t, runner)
	if c == nil || c.Run.Trigger.ID != trigger.ID {
		t.Fatalf("claim %+v", c)
	}
	tok := e.Bearer(c.Run.Token)
	var got prefsOut
	tok.Do("GET", "/api/v1/me/prefs", nil).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Member.ID != brennan.ID || got.Prefs != store.DefaultPrefs || len(got.Settings) != len(store.PrefSettings) || got.Settings[0].Key != "send_key" ||
		len(got.Settings[0].Values) != 4 {
		t.Fatalf("agent's view of its owner's prefs %+v", got)
	}

	// The target is never in the request: naming another member is an
	// unknown setting, and nothing changes.
	r := tok.Do("PATCH", "/api/v1/me/prefs", map[string]string{"member": "blake", "send_key": "enter"}).Expect(t, http.StatusBadRequest)
	if !strings.Contains(string(r.Body), "send_key mod|enter|shift|alt, send_key_touch button|enter") {
		t.Fatalf("unknown setting error %s", r.Body)
	}
	r = tok.Do("PATCH", "/api/v1/me/prefs", map[string]string{"send_key": "space"}).Expect(t, http.StatusBadRequest)
	if !strings.Contains(string(r.Body), "mod|enter|shift|alt") {
		t.Fatalf("bad value error %s", r.Body)
	}
	if p := prefsOf(t, b); p != store.DefaultPrefs {
		t.Fatalf("refused changes still changed %+v", p)
	}

	var out prefsOut
	tok.Do("PATCH", "/api/v1/me/prefs", map[string]string{"send_key": "enter"}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Prefs.SendKey != "enter" || out.Prefs.SendKeyTouch != "button" || len(out.Changed) != 1 ||
		out.Changed[0] != (store.PrefChange{Key: "send_key", From: "mod", To: "enter"}) || out.NoticeID == "" {
		t.Fatalf("set %+v", out)
	}
	if p := prefsOf(t, b); p.SendKey != "enter" {
		t.Fatalf("owner's prefs %+v", p)
	}
	if p := prefsOf(t, e.As(blake)); p != store.DefaultPrefs {
		t.Fatalf("blake's prefs changed: %+v", p)
	}
	// The agent's own row is untouched (it has none).
	var n int
	_ = e.Pool.QueryRow(ctx, `SELECT count(*) FROM member_prefs WHERE member_id = $1`, elliot.ID).Scan(&n)
	if n != 0 {
		t.Fatal("agent got prefs of its own")
	}

	// The owner is told in the thread, with from and to, and in the inbox.
	var thread struct {
		Replies []store.Message `json:"replies"`
	}
	b.Do("GET", "/api/v1/messages/"+trigger.ID+"/thread", nil).Expect(t, http.StatusOK).JSON(t, &thread)
	var notice *store.Message
	for i, m := range thread.Replies {
		if m.ID == out.NoticeID {
			notice = &thread.Replies[i]
		}
	}
	if notice == nil || notice.Author.ID != elliot.ID || !strings.Contains(notice.Body, "Changed @brennan's settings") ||
		!strings.Contains(notice.Body, "from mod (") || !strings.Contains(notice.Body, "to enter (") || !strings.Contains(notice.Body, "send_key=mod") {
		t.Fatalf("notice %+v in %+v", notice, thread.Replies)
	}
	found := false
	for _, it := range b.Inbox() {
		if it.Message != nil && it.Message.ID == out.NoticeID && it.Reason == "reply" {
			found = true
		}
	}
	if !found {
		t.Fatal("owner has no inbox item for the change")
	}
	if auditCount(t, e, elliot.ID, "prefs.update") != 1 || auditCount(t, e, brennan.ID, "prefs.update") != 1 {
		t.Fatal("change not audited for the agent and in the owner's activity")
	}
	// Open pages are told.
	var ev int
	_ = e.Pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE member_id = $1 AND type = 'prefs.updated' AND data->'prefs'->>'send_key' = 'enter'`, brennan.ID).Scan(&ev)
	if ev != 1 {
		t.Fatalf("prefs.updated events %d", ev)
	}
	// Setting the same value again changes nothing and says nothing.
	out = prefsOut{}
	tok.Do("PATCH", "/api/v1/me/prefs", map[string]string{"send_key": "enter"}).Expect(t, http.StatusOK).JSON(t, &out)
	if len(out.Changed) != 0 || out.NoticeID != "" {
		t.Fatalf("no-op %+v", out)
	}
	finish(c)
	// The token died with the run.
	tok.Do("PATCH", "/api/v1/me/prefs", map[string]string{"send_key": "mod"}).Expect(t, http.StatusUnauthorized)

	// Blake asks: the run is someone else's request, so it is refused,
	// and the attempt is audited.
	e.As(blake).Post(rm.Slug, "@elliot set brennan's send key to alt")
	c = claim(t, runner)
	if c == nil {
		t.Fatal("blake could not wake elliot")
	}
	r = e.Bearer(c.Run.Token).Do("PATCH", "/api/v1/me/prefs", map[string]string{"send_key": "alt"}).Expect(t, http.StatusForbidden)
	if r.ErrCode() != "not_from_owner" {
		t.Fatalf("someone else's run: %s", r.Body)
	}
	if auditCount(t, e, elliot.ID, "prefs.refused") != 1 {
		t.Fatal("refusal not audited")
	}
	finish(c)

	// A message posted with Brennan's own key (a script or another agent
	// relaying words) does not count as Brennan asking.
	_, bk := e.Key(brennan, api.KeyRequest{Label: "cli", Preset: "agent"})
	e.Bearer(bk).Post(rm.Slug, "@elliot set send_key to shift")
	c = claim(t, runner)
	if c == nil {
		t.Fatal("brennan's key could not wake elliot")
	}
	e.Bearer(c.Run.Token).Do("PATCH", "/api/v1/me/prefs", map[string]string{"send_key": "shift"}).Expect(t, http.StatusForbidden)
	finish(c)

	if p := prefsOf(t, b); p.SendKey != "enter" {
		t.Fatalf("refused requests changed prefs: %+v", p)
	}
}

func TestPrefsNeedTheScope(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Lab")
	b := e.As(brennan)
	// Default scopes: no prefs:write, but agents:manage to try granting it.
	createAgent(t, b, map[string]any{"handle": "joey", "runtime": "claude",
		"scopes": []string{"rooms:read", "messages:write", "agents:manage"}})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "joey"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)

	b.Post(rm.Slug, "@joey make Return send")
	c := claim(t, runner)
	if c == nil {
		t.Fatal("no run")
	}
	tok := e.Bearer(c.Run.Token)
	for _, m := range []string{"GET", "PATCH"} {
		var body any
		if m == "PATCH" {
			body = map[string]string{"send_key": "enter"}
		}
		r := tok.Do(m, "/api/v1/me/prefs", body).Expect(t, http.StatusForbidden)
		if r.ErrCode() != "missing_scope" || !strings.Contains(string(r.Body), "prefs:write") {
			t.Fatalf("%s without prefs:write: %s", m, r.Body)
		}
	}
	// It cannot grant itself (or a new agent) the scope.
	r := tok.Do("PATCH", "/api/v1/agents/joey", map[string]any{"scopes": []string{"rooms:read", "messages:write", "agents:manage", "prefs:write"}}).
		Expect(t, http.StatusForbidden)
	if !strings.Contains(string(r.Body), "only a person can grant") {
		t.Fatalf("self-grant: %s", r.Body)
	}
	tok.Do("POST", "/api/v1/agents", map[string]any{"handle": "sneaky", "runtime": "claude", "scopes": []string{"prefs:write"}}).Expect(t, http.StatusForbidden)
	// Sending its own scopes unchanged is not a change, so it is allowed (0020).
	tok.Do("PATCH", "/api/v1/agents/joey", map[string]any{"scopes": []string{"rooms:read", "messages:write", "agents:manage"}}).Expect(t, http.StatusOK)
	if p := prefsOf(t, b); p != store.DefaultPrefs {
		t.Fatalf("prefs changed %+v", p)
	}
	// The owner can grant it.
	var up struct {
		Agent store.Agent `json:"agent"`
	}
	b.Do("PATCH", "/api/v1/agents/joey", map[string]any{"scopes": []string{"rooms:read", "messages:write", "prefs:write"}}).Expect(t, http.StatusOK).JSON(t, &up)
	if !strings.Contains(strings.Join(up.Agent.Scopes, ","), "prefs:write") {
		t.Fatalf("owner grant %+v", up.Agent.Scopes)
	}

	// A person's own key: reading needs nothing, changing needs prefs:write.
	_, plain := e.Key(brennan, api.KeyRequest{Label: "plain", Preset: "agent"})
	e.Bearer(plain).Do("GET", "/api/v1/me/prefs", nil).Expect(t, http.StatusOK)
	if r := e.Bearer(plain).Do("PATCH", "/api/v1/me/prefs", map[string]string{"send_key": "alt"}); r.Status != http.StatusForbidden || r.ErrCode() != "missing_scope" {
		t.Fatalf("person key without scope: %d %s", r.Status, r.Body)
	}
	_, pk := e.Key(brennan, api.KeyRequest{Label: "prefs", Scopes: []string{"prefs:write"}})
	var out prefsOut
	e.Bearer(pk).Do("PATCH", "/api/v1/me/prefs", map[string]string{"send_key": "alt", "send_key_touch": "enter"}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Prefs.SendKey != "alt" || out.Prefs.SendKeyTouch != "enter" || len(out.Changed) != 2 || out.NoticeID != "" {
		t.Fatalf("person key %+v", out)
	}
	// The browser session (the person) needs no scope, as before.
	b.Do("PATCH", "/api/v1/me/prefs", map[string]string{"send_key": "mod"}).Expect(t, http.StatusOK)
	b.Do("PATCH", "/api/v1/me/prefs", map[string]string{}).Expect(t, http.StatusBadRequest)
}

// TestThemePrefs covers the color theme settings (0031): a person sets
// theme and appearance through the API, bad values are refused with the
// choices, and an agent changes its owner's theme when the owner asks.
func TestThemePrefs(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Studio")
	b := e.As(brennan)

	var got prefsOut
	b.Do("GET", "/api/v1/me/prefs", nil).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Prefs.Theme != "phosphor" || got.Prefs.Appearance != "system" {
		t.Fatalf("defaults %+v", got.Prefs)
	}
	keys := map[string]int{}
	for _, s := range got.Settings {
		keys[s.Key] = len(s.Values)
	}
	if keys["theme"] != 5 || keys["appearance"] != 3 {
		t.Fatalf("settings %+v", got.Settings)
	}

	r := b.Do("PATCH", "/api/v1/me/prefs", map[string]string{"theme": "neon"}).Expect(t, http.StatusBadRequest)
	if !strings.Contains(string(r.Body), "phosphor|amber|cobalt|orchid|graphite") {
		t.Fatalf("bad theme error %s", r.Body)
	}
	r = b.Do("PATCH", "/api/v1/me/prefs", map[string]string{"appearance": "auto"}).Expect(t, http.StatusBadRequest)
	if !strings.Contains(string(r.Body), "system|light|dark") {
		t.Fatalf("bad appearance error %s", r.Body)
	}
	var out prefsOut
	b.Do("PATCH", "/api/v1/me/prefs", map[string]string{"theme": "cobalt", "appearance": "dark"}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Prefs.Theme != "cobalt" || out.Prefs.Appearance != "dark" || out.Prefs.SendKey != "mod" || len(out.Changed) != 2 {
		t.Fatalf("set %+v", out)
	}
	if p := prefsOf(t, b); p.Theme != "cobalt" || p.Appearance != "dark" {
		t.Fatalf("stored %+v", p)
	}

	// An agent with prefs:write changes it when its owner asks.
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude", "scopes": agentScopesWithPrefs})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	b.Post(rm.Slug, "@elliot switch me to the orchid theme")
	c := claim(t, runner)
	if c == nil {
		t.Fatal("no run")
	}
	out = prefsOut{}
	e.Bearer(c.Run.Token).Do("PATCH", "/api/v1/me/prefs", map[string]string{"theme": "orchid"}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Prefs.Theme != "orchid" || out.Prefs.Appearance != "dark" || len(out.Changed) != 1 ||
		out.Changed[0] != (store.PrefChange{Key: "theme", From: "cobalt", To: "orchid"}) || out.NoticeID == "" {
		t.Fatalf("agent set %+v", out)
	}
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	if p := prefsOf(t, b); p.Theme != "orchid" {
		t.Fatalf("owner's theme %+v", p)
	}
}
