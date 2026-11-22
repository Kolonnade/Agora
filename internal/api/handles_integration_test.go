package api_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// Issue 0046: people choose their name and handle, and can change them.

type meOut struct {
	Member   store.Member        `json:"member"`
	Changed  []store.FieldChange `json:"changed"`
	NoticeID string              `json:"notice_id"`
}

// TestNameKeptAcrossSignIns: the provider's name fills in a new person's
// name only until they finish Welcome; email and avatar keep following it.
func TestNameKeptAcrossSignIns(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	st := e.Store
	m, err := st.UpsertMember(ctx, "sub-ofw", "offwhite@example.test", "Provider Name", "")
	if err != nil {
		t.Fatal(err)
	}
	if m.Onboarded || m.Handle != "offwhite" || m.Name != "Provider Name" {
		t.Fatalf("new member %+v", m)
	}
	// Before Welcome, a new sign-in still updates the name.
	if m, _ = st.UpsertMember(ctx, "sub-ofw", "offwhite@example.test", "Provider Renamed", ""); m.Name != "Provider Renamed" {
		t.Fatalf("pre-onboarding name %q", m.Name)
	}
	m, err = st.CompleteOnboarding(ctx, m.ID, "  Off White ", "OffWhite")
	if err != nil || !m.Onboarded || m.Name != "Off White" || m.Handle != "offwhite" {
		t.Fatalf("onboarding %+v %v", m, err)
	}
	// Welcome is once.
	if _, err := st.CompleteOnboarding(ctx, m.ID, "Again", "again"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("second onboarding: %v", err)
	}
	m, err = st.UpsertMember(ctx, "sub-ofw", "new@example.test", "Provider Name", "https://example.test/a.png")
	if err != nil || m.Name != "Off White" || m.Email != "new@example.test" || m.Avatar != "https://example.test/a.png" {
		t.Fatalf("sign-in after onboarding %+v %v", m, err)
	}
	if err := st.UpdateProfile(ctx, "sub-ofw", "Pushed Name", ""); err != nil {
		t.Fatal(err)
	}
	if m, _ = st.MemberByID(ctx, m.ID); m.Name != "Off White" {
		t.Fatalf("Portiko push overwrote the name: %q", m.Name)
	}

	// Suggestions follow the rules: start with a letter, skip reserved words.
	for email, want := range map[string]string{"admin@example.test": "admin2", "42bob@example.test": "bob", "x@example.test": "member"} {
		m, err := st.UpsertMember(ctx, "sub-"+email, email, "", "")
		if err != nil || m.Handle != want || store.CheckHandle(m.Handle) != nil {
			t.Fatalf("suggestion for %s: %q %v", email, m.Handle, err)
		}
	}
}

func TestHandleRules(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	e.Member("blake")
	b := e.As(brennan)
	for _, h := range []string{"a", "1abc", "has space", "-dash", "toolong-handle-over-24-ch", "bad!", "é-accent"} {
		if c := b.Do("PATCH", "/api/v1/me", map[string]string{"handle": h}).Expect(t, http.StatusBadRequest).ErrCode(); c != "invalid_handle" {
			t.Errorf("%q: %s", h, c)
		}
	}
	for _, h := range []string{"admin", "everyone", "here", "api", "agents", "settings", "activity", "Admin"} {
		if c := b.Do("PATCH", "/api/v1/me", map[string]string{"handle": h}).Expect(t, http.StatusBadRequest).ErrCode(); c != "reserved_handle" {
			t.Errorf("%q: %s", h, c)
		}
	}
	// Taken, whatever the case.
	for _, h := range []string{"blake", "BLAKE", "@Blake"} {
		if c := b.Do("PATCH", "/api/v1/me", map[string]string{"handle": h}).Expect(t, http.StatusConflict).ErrCode(); c != "handle_taken" {
			t.Errorf("%q: %s", h, c)
		}
	}
	for _, n := range []string{"", "   ", strings.Repeat("x", 65), "evil‮gnp", "tab\there", "line\nbreak"} {
		if c := b.Do("PATCH", "/api/v1/me", map[string]string{"name": n}).Expect(t, http.StatusBadRequest).ErrCode(); c != "invalid_name" {
			t.Errorf("name %q: %s", n, c)
		}
	}
	b.Do("PATCH", "/api/v1/me", map[string]string{}).Expect(t, http.StatusBadRequest)
	b.Do("PATCH", "/api/v1/me", map[string]string{"email": "x@y"}).Expect(t, http.StatusBadRequest)
	// The live check says the same.
	ctx := context.Background()
	for h, want := range map[string]string{"blake": "handle_taken", "admin": "reserved_handle", "x": "invalid_handle", "": "invalid_handle", "Brennan": "", "fresh-one": ""} {
		c, err := e.Store.CheckHandleFor(ctx, brennan.ID, h)
		if err != nil || c.Code != want || c.Available != (want == "") {
			t.Errorf("check %q: %+v %v", h, c, err)
		}
	}
	// A name of exactly 64 characters, in any script, is fine.
	var out meOut
	b.Do("PATCH", "/api/v1/me", map[string]string{"name": strings.Repeat("ü", 64)}).Expect(t, http.StatusOK).JSON(t, &out)
	if len(out.Changed) != 1 || out.Changed[0].Field != "name" {
		t.Fatalf("64-character name %+v", out)
	}
}

// TestHandleRace: two people choosing the same handle at once, and someone
// claiming a handle while its owner changes away from it.
func TestHandleRace(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	for round := 0; round < 5; round++ {
		a, b := e.Member("ra"+string(rune('a'+round))), e.Member("rb"+string(rune('a'+round)))
		want := "prize" + string(rune('a'+round))
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, m := range []store.Member{a, b} {
			wg.Add(1)
			go func(i int, id string) {
				defer wg.Done()
				h := want
				_, _, errs[i] = e.Store.ChangeProfile(ctx, store.ProfileChange{MemberID: id, Handle: &h, ByID: id})
			}(i, m.ID)
		}
		wg.Wait()
		var pe *store.ProfileError
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("round %d: both or neither got the handle: %v", round, errs)
		}
		for _, err := range errs {
			if err != nil && (!errors.As(err, &pe) || pe.Code != "handle_taken") {
				t.Fatalf("round %d: loser's error %v", round, err)
			}
		}

		// The owner gives up a handle while someone else claims it.
		c, d := e.Member("rc"+string(rune('a'+round))), e.Member("rd"+string(rune('a'+round)))
		old, next := c.Handle, c.Handle+"-new"
		errs = make([]error, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _, errs[0] = e.Store.ChangeProfile(ctx, store.ProfileChange{MemberID: c.ID, Handle: &next, ByID: c.ID})
		}()
		go func() {
			defer wg.Done()
			_, _, errs[1] = e.Store.ChangeProfile(ctx, store.ProfileChange{MemberID: d.ID, Handle: &old, ByID: d.ID})
		}()
		wg.Wait()
		if errs[0] != nil || errs[1] == nil {
			t.Fatalf("round %d: change %v, claim %v: the old handle must stay its owner's", round, errs[0], errs[1])
		}
	}
}

func TestHandleChange(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.TeamRoom(brennan, "Studio", blake)
	b, bl := e.As(brennan), e.As(blake)
	_, macKey := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "agent", MentionPolicy: "room"})

	var out meOut
	b.Do("PATCH", "/api/v1/me", map[string]string{"handle": "@Bren", "name": "Brennan S"}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Member.Handle != "bren" || out.Member.Name != "Brennan S" || out.Member.ID != brennan.ID || len(out.Changed) != 2 {
		t.Fatalf("change %+v", out)
	}
	// Ids stay; key labels show the new handle.
	var me struct {
		Key struct {
			Mention string `json:"mention"`
		} `json:"key"`
	}
	e.Bearer(macKey).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK).JSON(t, &me)
	if me.Key.Mention != "@bren/mac" {
		t.Fatalf("key mention %q", me.Key.Mention)
	}

	// The old handle is still Brennan's: lookups, mentions, key mentions
	// and assignments find him, and nobody else can take it.
	if m, err := e.Store.MemberByHandleOrEmail(ctx, "@brennan"); err != nil || m.ID != brennan.ID {
		t.Fatalf("lookup by old handle: %+v %v", m, err)
	}
	if c := bl.Do("PATCH", "/api/v1/me", map[string]string{"handle": "brennan"}).Expect(t, http.StatusConflict).ErrCode(); c != "handle_taken" {
		t.Fatalf("someone else took the old handle: %s", c)
	}
	if c, _ := e.Store.CheckHandleFor(ctx, blake.ID, "brennan"); c.Available {
		t.Fatal("check says the old handle is free")
	}
	if r := b.Do("POST", "/api/v1/agents", map[string]any{"handle": "brennan", "runtime": "claude"}); r.Status != http.StatusConflict {
		t.Fatalf("an agent took the old handle: %d %s", r.Status, r.Body)
	}
	bl.Post(rm.Slug, "hey @brennan, and @brennan/mac")
	items := b.Inbox()
	if len(items) != 1 || items[0].Reason != "mention" {
		t.Fatalf("person mention by old handle %+v", items)
	}
	if got := e.Bearer(macKey).Inbox(); len(got) != 1 || got[0].Reason != "mention" {
		t.Fatalf("key mention by old handle %+v", got)
	}
	var task taskOut
	bl.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Old handle", "assignee": "@brennan"}).Expect(t, http.StatusCreated).JSON(t, &task)
	if task.Task.Assignee == nil || *task.Task.Assignee != "bren" {
		t.Fatalf("assignee %v", task.Task.Assignee)
	}

	// Once a day.
	r := b.Do("PATCH", "/api/v1/me", map[string]string{"handle": "brennan-s"}).Expect(t, http.StatusTooManyRequests)
	if r.ErrCode() != "handle_rate_limited" || !strings.Contains(string(r.Body), "once a day") {
		t.Fatalf("rate limit %s", r.Body)
	}
	// A name change alone is fine.
	b.Do("PATCH", "/api/v1/me", map[string]string{"name": "Brennan"}).Expect(t, http.StatusOK)

	// Audit and live update.
	var n int
	_ = e.Pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE member_id = $1 AND action = 'member.handle_changed' AND target = '@brennan → @bren'`, brennan.ID).Scan(&n)
	if n != 1 {
		t.Fatalf("handle audit entries %d", n)
	}
	_ = e.Pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE room_id = $1 AND type = 'member.updated' AND data->'member'->>'handle' = 'bren'`, rm.ID).Scan(&n)
	if n < 1 {
		t.Fatal("no member.updated event in the room")
	}
	_ = e.Pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE type = 'member.updated' AND data->'member' ? 'email'`).Scan(&n)
	if n != 0 {
		t.Fatal("member.updated carries an email address")
	}

	// A day later Brennan may change again, even back to his old handle.
	if _, err := e.Pool.Exec(ctx, `UPDATE member_handle_history SET changed_at = now() - interval '2 days' WHERE member_id = $1`, brennan.ID); err != nil {
		t.Fatal(err)
	}
	b.Do("PATCH", "/api/v1/me", map[string]string{"handle": "brennan"}).Expect(t, http.StatusOK)
	b.Do("PATCH", "/api/v1/me", map[string]string{"handle": "bren"}).Expect(t, http.StatusTooManyRequests)

	// After 30 days the old handle is free and resolves to nobody.
	if _, err := e.Pool.Exec(ctx, `UPDATE members SET handle = 'bren2' WHERE id = $1`, brennan.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Pool.Exec(ctx, `UPDATE member_handle_history SET changed_at = now() - interval '31 days', old_handle = 'brennan' WHERE member_id = $1`, brennan.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.MemberByHandleOrEmail(ctx, "brennan"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old handle after 30 days: %v", err)
	}
	bl.Do("PATCH", "/api/v1/me", map[string]string{"handle": "brennan"}).Expect(t, http.StatusOK)
	if m, _ := e.Store.MemberByHandleOrEmail(ctx, "brennan"); m.ID != blake.ID {
		t.Fatalf("handle now %+v", m)
	}
}

// TestAgentChangesOwnersName: with prefs:write, an agent changes its
// owner's name when the owner asks, with a notice; never the handle.
func TestAgentChangesOwnersName(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Studio", blake)
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude", "mention_policy": "room", "scopes": agentScopesWithPrefs})
	createAgent(t, b, map[string]any{"handle": "plain", "runtime": "claude", "mention_policy": "room"})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "plain"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	finish := func(c *claimed) {
		runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	}

	trigger := b.Post(rm.Slug, "@elliot call me Bren")
	c := claim(t, runner)
	tok := e.Bearer(c.Run.Token)
	if code := tok.Do("PATCH", "/api/v1/me", map[string]string{"handle": "bren"}).Expect(t, http.StatusForbidden).ErrCode(); code != "handle_not_for_agents" {
		t.Fatalf("agent changing the handle: %s", code)
	}
	if code := tok.Do("PATCH", "/api/v1/me", map[string]string{"name": "Bren", "handle": "bren"}).Expect(t, http.StatusForbidden).ErrCode(); code != "handle_not_for_agents" {
		t.Fatalf("agent changing name and handle: %s", code)
	}
	var out meOut
	tok.Do("PATCH", "/api/v1/me", map[string]string{"name": "Bren"}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Member.ID != brennan.ID || out.Member.Name != "Bren" || out.Member.Handle != "brennan" || out.Member.Email != "" || out.NoticeID == "" {
		t.Fatalf("agent's change %+v", out)
	}
	var thread struct {
		Replies []store.Message `json:"replies"`
	}
	b.Do("GET", "/api/v1/messages/"+trigger.ID+"/thread", nil).Expect(t, http.StatusOK).JSON(t, &thread)
	found := false
	for _, m := range thread.Replies {
		if m.ID == out.NoticeID && strings.Contains(m.Body, "Changed @brennan's name") && strings.Contains(m.Body, `from "Brennan" to "Bren"`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("no notice in the thread: %+v", thread.Replies)
	}
	if auditCount(t, e, brennan.ID, "member.name_changed") != 1 {
		t.Fatal("name change not in the owner's activity")
	}
	finish(c)

	// Blake asking is not the owner asking.
	e.As(blake).Post(rm.Slug, "@elliot rename brennan to Mallory")
	c = claim(t, runner)
	if code := e.Bearer(c.Run.Token).Do("PATCH", "/api/v1/me", map[string]string{"name": "Mallory"}).Expect(t, http.StatusForbidden).ErrCode(); code != "not_from_owner" {
		t.Fatalf("blake's request: %s", code)
	}
	finish(c)
	// An agent without prefs:write can't.
	b.Post(rm.Slug, "@plain call me Plain")
	c = claim(t, runner)
	if code := e.Bearer(c.Run.Token).Do("PATCH", "/api/v1/me", map[string]string{"name": "Plain"}).Expect(t, http.StatusForbidden).ErrCode(); code != "missing_scope" {
		t.Fatalf("agent without the scope: %s", code)
	}
	finish(c)
	if m, _ := e.Store.MemberByID(context.Background(), brennan.ID); m.Name != "Bren" || m.Handle != "brennan" {
		t.Fatalf("owner now %+v", m)
	}

	// A person's own key needs prefs:write, and then changes both.
	_, noScope := e.Key(brennan, api.KeyRequest{Label: "ro", Preset: "read-only"})
	e.Bearer(noScope).Do("PATCH", "/api/v1/me", map[string]string{"name": "X"}).Expect(t, http.StatusForbidden)
	_, withScope := e.Key(brennan, api.KeyRequest{Label: "cli", Scopes: []string{"rooms:read", "prefs:write"}})
	e.Bearer(withScope).Do("PATCH", "/api/v1/me", map[string]string{"handle": "bren"}).Expect(t, http.StatusOK)
}

func TestAdminRenamesHandle(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	admin, blake := e.Member("admin"), e.Member("blake")
	if !admin.IsAdmin {
		t.Fatal("first member is not the admin")
	}
	bl := e.As(blake)
	bl.Do("PATCH", "/api/v1/me", map[string]string{"handle": "blake-x"}).Expect(t, http.StatusOK)
	// Blake is rate limited; the admin is not.
	bl.Do("POST", "/api/v1/admin/members/"+blake.ID+"/handle", map[string]string{"handle": "blake-y"}).Expect(t, http.StatusNotFound)
	_, k := e.Key(admin, api.KeyRequest{Label: "k", Scopes: []string{"rooms:read", "prefs:write"}})
	e.Bearer(k).Do("POST", "/api/v1/admin/members/"+blake.ID+"/handle", map[string]string{"handle": "blake-y"}).Expect(t, http.StatusForbidden)
	a := e.As(admin)
	a.Do("POST", "/api/v1/admin/members/"+blake.ID+"/handle", map[string]string{"handle": "admin"}).Expect(t, http.StatusBadRequest)
	var out meOut
	a.Do("POST", "/api/v1/admin/members/"+blake.ID+"/handle", map[string]string{"handle": "blake-y"}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Member.Handle != "blake-y" || len(out.Changed) != 1 || out.Changed[0].From != "blake-x" {
		t.Fatalf("admin rename %+v", out)
	}
	if auditCount(t, e, admin.ID, "member.handle_changed") != 1 || auditCount(t, e, blake.ID, "member.handle_changed") != 2 {
		t.Fatal("admin rename not audited in both logs")
	}
	var byAdmin bool
	_ = e.Pool.QueryRow(ctx, `SELECT by_admin FROM member_handle_history WHERE member_id = $1 ORDER BY id DESC LIMIT 1`, blake.ID).Scan(&byAdmin)
	if !byAdmin {
		t.Fatal("history does not record the admin's rename")
	}
	// Both old handles are still Blake's.
	for _, h := range []string{"blake", "blake-x"} {
		if m, err := e.Store.MemberByHandleOrEmail(ctx, h); err != nil || m.ID != blake.ID {
			t.Fatalf("%s: %+v %v", h, m, err)
		}
	}
}
