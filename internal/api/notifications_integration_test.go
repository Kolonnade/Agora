package api_test

// Away notifications (issue 0027): items only while away and only at the
// person's level, muted rooms, deletion, Clear, settings, agents.

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// clock is the store's injectable clock (the server reads it from its own
// goroutines, hence atomic).
type clock struct{ ns atomic.Int64 }

func (c *clock) now() time.Time      { return time.Unix(0, c.ns.Load()) }
func (c *clock) add(d time.Duration) { c.ns.Add(int64(d)) }
func withClock(e *tu.Env) *clock {
	c := &clock{}
	c.ns.Store(time.Now().UnixNano())
	e.Store.Clock = c.now
	return c
}

func pendingFor(t *testing.T, e *tu.Env, m store.Member) []store.NotificationItem {
	t.Helper()
	items, err := e.Store.PendingNotifications(context.Background(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func setLevel(t *testing.T, e *tu.Env, m store.Member, level string) {
	t.Helper()
	e.As(m).Do("PATCH", "/api/v1/me/notifications", map[string]string{"notify_level": level}).Expect(t, http.StatusOK)
}

func TestNotificationItemsOnlyWhileAwayAndAtLevel(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	clk := withClock(e)
	alex, blake, casey := e.Member("alex"), e.Member("blake"), e.Member("casey")
	rm := e.Room(alex, "Studio", blake, casey)
	a := e.As(alex)

	// Default level (mentions and DMs): a plain message notifies nobody; a
	// mention notifies the person mentioned, who is away.
	a.Post(rm.Slug, "morning all")
	if n := len(pendingFor(t, e, blake)); n != 0 {
		t.Fatalf("plain message at default level: %d items", n)
	}
	m := a.Post(rm.Slug, "@blake can you look?")
	items := pendingFor(t, e, blake)
	if len(items) != 1 || items[0].MessageID != m.ID || items[0].RoomID != rm.ID {
		t.Fatalf("mention while away: %+v", items)
	}
	if n := len(pendingFor(t, e, alex)); n != 0 {
		t.Fatalf("the author got %d items for their own messages", n)
	}

	// Active (a visible page seen just now): no item.
	if err := e.Store.SetPresence(ctx, store.NewUUID(), blake.ID, true); err != nil {
		t.Fatal(err)
	}
	a.Post(rm.Slug, "@blake again")
	if n := len(pendingFor(t, e, blake)); n != 1 {
		t.Fatalf("mention while active: %d items, want still 1", n)
	}
	// The heartbeat window passes without a report: away again.
	clk.add(store.PresenceTTL + time.Second)
	a.Post(rm.Slug, "@blake third time")
	if n := len(pendingFor(t, e, blake)); n != 2 {
		t.Fatalf("mention after a missed heartbeat: %d items, want 2", n)
	}

	// Level "all": every message; "none": nothing, not even mentions.
	setLevel(t, e, casey, "all")
	a.Post(rm.Slug, "plain message for everyone")
	if n := len(pendingFor(t, e, casey)); n != 1 {
		t.Fatalf("level all: %d items, want 1", n)
	}
	setLevel(t, e, blake, "none")
	a.Post(rm.Slug, "@blake are you there?")
	if n := len(pendingFor(t, e, blake)); n != 2 {
		t.Fatalf("level none got a new item: %d", n)
	}

	// A reply in a person's thread is theirs too.
	setLevel(t, e, blake, "mentions_and_dms")
	root := e.As(blake).Post(rm.Slug, "my thread")
	a.Post(rm.Slug, "a reply", map[string]any{"thread_id": root.ID})
	if n := len(pendingFor(t, e, blake)); n != 3 {
		t.Fatalf("reply in their thread: %d items, want 3", n)
	}

	// A message sent with the person's own key is still their own.
	_, sec := e.AgentKey(alex, "cli")
	e.Bearer(sec).Post(rm.Slug, "posted by alex's script")
	for _, it := range pendingFor(t, e, alex) {
		t.Fatalf("own key message notified its author: %+v", it)
	}
}

func TestNotificationsMutedRoomsKeepMentions(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	withClock(e)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	b, a := e.As(blake), e.As(alex)
	setLevel(t, e, blake, "all")
	b.Do("PUT", "/api/v1/rooms/"+rm.Slug+"/mute", map[string]bool{"muted": true}).Expect(t, http.StatusOK)
	var got struct {
		Muted bool `json:"muted"`
	}
	b.Do("GET", "/api/v1/rooms/"+rm.Slug+"/mute", nil).Expect(t, http.StatusOK).JSON(t, &got)
	if !got.Muted {
		t.Fatal("mute not stored")
	}
	a.Post(rm.Slug, "plain message in a muted room")
	if n := len(pendingFor(t, e, blake)); n != 0 {
		t.Fatalf("muted room created %d items", n)
	}
	m := a.Post(rm.Slug, "@blake this one matters")
	if items := pendingFor(t, e, blake); len(items) != 1 || items[0].MessageID != m.ID {
		t.Fatalf("mention in a muted room: %+v", items)
	}
	// Someone else's room stays out of reach.
	other := e.Room(alex, "Private")
	b.Do("PUT", "/api/v1/rooms/"+other.Slug+"/mute", map[string]bool{"muted": true}).Expect(t, http.StatusNotFound)
	b.Do("PUT", "/api/v1/rooms/"+rm.Slug+"/mute", map[string]bool{"muted": false}).Expect(t, http.StatusOK)
	a.Post(rm.Slug, "unmuted again")
	if n := len(pendingFor(t, e, blake)); n != 2 {
		t.Fatalf("after unmute: %d items, want 2", n)
	}
}

func TestNotificationsTaskAssignment(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	withClock(e)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.TeamRoom(alex, "Work", blake)
	e.As(alex).Do("POST", "/api/v1/tasks", map[string]string{"room": rm.Slug, "title": "Ship it", "assignee": "@blake"}).Expect(t, http.StatusCreated)
	if items := pendingFor(t, e, blake); len(items) != 1 {
		t.Fatalf("assignment while away: %+v", items)
	}
}

func TestNotificationsDeleteRemovesUnsentItems(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	withClock(e)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	a := e.As(alex)
	m1 := a.Post(rm.Slug, "@blake first")
	m2 := a.Post(rm.Slug, "@blake second")
	// m2's item was already pushed (0028): it stays as the record of that.
	if _, err := e.Pool.Exec(ctx, `UPDATE notification_items SET pushed_at = now() WHERE message_id = $1`, m2.ID); err != nil {
		t.Fatal(err)
	}
	a.Do("DELETE", "/api/v1/messages/"+m1.ID, nil).Expect(t, http.StatusNoContent)
	a.Do("DELETE", "/api/v1/messages/"+m2.ID, nil).Expect(t, http.StatusNoContent)
	items := pendingFor(t, e, blake)
	if len(items) != 1 || items[0].MessageID != m2.ID {
		t.Fatalf("after deleting: %+v", items)
	}
}

func TestNotificationsClear(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	withClock(e)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	a, b := e.As(alex), e.As(blake)
	a.Post(rm.Slug, "@blake one")
	a.Post(rm.Slug, "@blake two")
	// A push is scheduled and in cooldown (0028's fields).
	if _, err := e.Pool.Exec(ctx, `INSERT INTO member_notification_state (member_id, push_due_at, last_push_at) VALUES ($1, now(), now())`, blake.ID); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Cleared int64 `json:"cleared"`
	}
	b.Do("POST", "/api/v1/notifications/clear", map[string]string{"timezone": "America/Los_Angeles"}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Cleared != 2 || len(pendingFor(t, e, blake)) != 0 {
		t.Fatalf("clear: %+v, pending %d", out, len(pendingFor(t, e, blake)))
	}
	var due, last, cleared *time.Time
	var tz string
	if err := e.Pool.QueryRow(ctx, `SELECT push_due_at, last_push_at, last_cleared_at, timezone FROM member_notification_state WHERE member_id = $1`, blake.ID).
		Scan(&due, &last, &cleared, &tz); err != nil {
		t.Fatal(err)
	}
	if due != nil || last != nil || cleared == nil || tz != "America/Los_Angeles" {
		t.Fatalf("state after clear: due %v last %v cleared %v tz %q", due, last, cleared, tz)
	}
	// The other devices hear it: an event for Blake alone.
	var n int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE type = 'notifications.cleared' AND member_id = $1`, blake.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("notifications.cleared events %d %v", n, err)
	}
	// A bogus zone from a page is ignored, not stored.
	b.Do("POST", "/api/v1/notifications/clear", map[string]string{"timezone": "Mars/Olympus"}).Expect(t, http.StatusOK)
	s, _ := e.Store.NotifySettingsFor(ctx, blake.ID)
	if s.Timezone != "America/Los_Angeles" {
		t.Fatalf("timezone overwritten with %q", s.Timezone)
	}
	// Later messages notify again.
	a.Post(rm.Slug, "@blake three")
	if n := len(pendingFor(t, e, blake)); n != 1 {
		t.Fatalf("after clear: %d items", n)
	}
}

func TestNotificationSettings(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	a := e.As(alex)
	var out struct {
		Settings store.NotifySettings `json:"settings"`
		Levels   []string             `json:"levels"`
	}
	a.Do("GET", "/api/v1/me/notifications", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Settings != store.DefaultNotifySettings || out.Settings.NotifyLevel != "mentions_and_dms" || out.Settings.EmailHour != 18 || len(out.Levels) != 3 {
		t.Fatalf("defaults %+v", out)
	}
	a.Do("PATCH", "/api/v1/me/notifications", map[string]any{"notify_level": "all", "email_hour": 7, "hide_previews": true, "timezone": "Europe/Berlin"}).
		Expect(t, http.StatusOK).JSON(t, &out)
	want := store.NotifySettings{NotifyLevel: "all", PushEnabled: true, HidePreviews: true, EmailEnabled: true, EmailHour: 7, Timezone: "Europe/Berlin"}
	if out.Settings != want {
		t.Fatalf("after patch %+v", out.Settings)
	}
	for _, body := range []map[string]any{{"notify_level": "loud"}, {"email_hour": 24}, {"timezone": "Not/AZone"}, {"color": "red"}} {
		a.Do("PATCH", "/api/v1/me/notifications", body).Expect(t, http.StatusBadRequest)
	}
	// The person's own key: reads with any scope, changes with prefs:write.
	_, plain := e.Key(alex, api.KeyRequest{Label: "ro", Scopes: []string{"rooms:read"}})
	e.Bearer(plain).Do("GET", "/api/v1/me/notifications", nil).Expect(t, http.StatusOK)
	e.Bearer(plain).Do("PATCH", "/api/v1/me/notifications", map[string]any{"email_hour": 9}).Expect(t, http.StatusForbidden)
	_, pw := e.Key(alex, api.KeyRequest{Label: "pw", Scopes: []string{"rooms:read", "prefs:write"}})
	e.Bearer(pw).Do("PATCH", "/api/v1/me/notifications", map[string]any{"email_hour": 9}).Expect(t, http.StatusOK)
}

func TestNotificationsAgents(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	withClock(e)
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Studio", blake)
	b := e.As(brennan)
	elliot := createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude", "scopes": agentScopesWithPrefs})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	// Even with an "all" row forced in, an agent gets no items.
	if _, err := e.Pool.Exec(ctx, `INSERT INTO member_notification_state (member_id, notify_level) VALUES ($1, 'all')`, elliot.ID); err != nil {
		t.Fatal(err)
	}
	b.Post(rm.Slug, "@elliot please summarize")
	b.Post(rm.Slug, "and a plain one")
	var n int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM notification_items WHERE member_id = $1`, elliot.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("agent items %d %v", n, err)
	}
	// A hosted agent can't read or change its owner's notification settings,
	// or clear them, even with prefs:write.
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	c := claim(t, e.Bearer(rs))
	if c == nil {
		t.Fatal("no run")
	}
	tok := e.Bearer(c.Run.Token)
	for _, r := range []struct{ method, path, code string }{
		{"GET", "/api/v1/me/notifications", "people_only"}, {"PATCH", "/api/v1/me/notifications", "people_only"},
		{"POST", "/api/v1/notifications/clear", "session_required"}, {"PUT", "/api/v1/rooms/" + rm.Slug + "/mute", "people_only"},
	} {
		if code := tok.Do(r.method, r.path, map[string]any{}).Expect(t, http.StatusForbidden).ErrCode(); code != r.code {
			t.Fatalf("%s %s: %s, want %s", r.method, r.path, code, r.code)
		}
	}
}

// Clear means the person is back on a page. No API key may do it, not even
// the person's own with every scope: it would hide their notifications and
// drop them from tonight's digest without them seeing anything (0027 review).
func TestNotificationsClearIsSessionOnly(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	withClock(e)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	e.As(alex).Post(rm.Slug, "@blake are you there?")
	_, minimal := e.Key(blake, api.KeyRequest{Label: "cli", Scopes: []string{"rooms:read"}})
	_, full := e.Key(blake, api.KeyRequest{Label: "all", Scopes: []string{"rooms:read", "messages:write", "prefs:write"}})
	for _, sec := range []string{minimal, full} {
		code := e.Bearer(sec).Do("POST", "/api/v1/notifications/clear", map[string]string{"timezone": "Asia/Tokyo"}).Expect(t, http.StatusForbidden).ErrCode()
		if code != "session_required" {
			t.Fatalf("key clear: %s", code)
		}
	}
	if n := len(pendingFor(t, e, blake)); n != 1 {
		t.Fatalf("a key cleared items: %d pending, want 1", n)
	}
	s, err := e.Store.NotifySettingsFor(ctx, blake.ID)
	if err != nil || s.Timezone != "" {
		t.Fatalf("a key set the time zone: %q %v", s.Timezone, err)
	}
	e.As(blake).Do("POST", "/api/v1/notifications/clear", map[string]string{"timezone": "Asia/Tokyo"}).Expect(t, http.StatusOK)
	if n := len(pendingFor(t, e, blake)); n != 0 {
		t.Fatalf("the page's clear left %d items", n)
	}
}

// Retiring and un-retiring a room (0024) posts a system notice, which is
// never notifiable, even for someone at level "all"; a person can still
// mute a retired room (a setting of theirs, not of the room).
func TestNotificationsRetiredRoom(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	withClock(e)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	setLevel(t, e, blake, "all")
	a := e.As(alex)
	a.Post(rm.Slug, "before retiring")
	if n := len(pendingFor(t, e, blake)); n != 1 {
		t.Fatalf("plain message at level all: %d items, want 1", n)
	}
	a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/retire", nil).Expect(t, http.StatusOK)
	if n := len(pendingFor(t, e, blake)); n != 1 {
		t.Fatalf("the retirement notice notified: %d items, want still 1", n)
	}
	e.As(blake).Do("PUT", "/api/v1/rooms/"+rm.Slug+"/mute", map[string]bool{"muted": true}).Expect(t, http.StatusOK)
	a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/unretire", nil).Expect(t, http.StatusOK)
	if n := len(pendingFor(t, e, blake)); n != 1 {
		t.Fatalf("the un-retirement notice notified: %d items, want still 1", n)
	}
}

// A room pending deletion (0032) is hidden, and so are its items; they
// come back if the deletion is cancelled.
func TestNotificationsPendingDeletion(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	withClock(e)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	a := e.As(alex)
	a.Post(rm.Slug, "@blake have a look")
	if n := len(pendingFor(t, e, blake)); n != 1 {
		t.Fatalf("mention: %d items, want 1", n)
	}
	a.Do("DELETE", "/api/v1/rooms/"+rm.Slug+"?confirm="+rm.Slug, nil).Expect(t, http.StatusAccepted)
	if n := len(pendingFor(t, e, blake)); n != 0 {
		t.Fatalf("pending deletion: %d items, want 0", n)
	}
	a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/restore", nil).Expect(t, http.StatusOK)
	if n := len(pendingFor(t, e, blake)); n != 1 {
		t.Fatalf("restored: %d items, want 1", n)
	}
}
