package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestBlockedTaskNeedsYou (0139, 0146): a task going blocked tells its
// people at once, even while they have Agora open, with a flagged message
// in its thread and a push due now despite an earlier push's cooldown.
func TestBlockedTaskNeedsYou(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{PushKey: "BPUBLIC"})
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.TeamRoom(alex, "General", blake)
	a, b := e.As(alex), e.As(blake)
	a.Do("POST", "/api/v1/push/subscriptions", browserSub(t, "https://fcm.googleapis.com/fcm/send/alex1")).Expect(t, http.StatusCreated)
	// Alex is looking at Agora right now, and was pushed to a minute ago.
	ctx := context.Background()
	if _, err := e.Pool.Exec(ctx, `INSERT INTO presence (conn_id, member_id, visible, last_seen) VALUES (gen_random_uuid(), $1, true, now())`, alex.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Pool.Exec(ctx, `INSERT INTO member_notification_state (member_id, last_push_at) VALUES ($1, now() - interval '1 minute')
		ON CONFLICT (member_id) DO UPDATE SET last_push_at = now() - interval '1 minute', push_due_at = NULL`, alex.ID); err != nil {
		t.Fatal(err)
	}

	var out taskOut
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Run the UI tests", "assignee": "blake"}).
		Expect(t, http.StatusCreated).JSON(t, &out)
	b.Do("PATCH", "/api/v1/tasks/"+out.Task.ID, map[string]any{"status": "blocked", "note": "the sandbox denies ~/.tart"}).Expect(t, http.StatusOK)

	var att *store.InboxItem
	for _, it := range a.Inbox() {
		if it.Reason == "attention" {
			att = &it
		}
	}
	if att == nil || att.TaskID == nil || *att.TaskID != out.Task.ID {
		t.Fatalf("alex has no attention item: %+v", a.Inbox())
	}
	var root struct {
		Message store.Message `json:"message"`
	}
	a.Do("GET", "/api/v1/messages/"+out.Task.MessageID, nil).Expect(t, http.StatusOK).JSON(t, &root)
	flagged := &root.Message
	if !flagged.NeedsHuman || !strings.Contains(flagged.HeldReason, "Task blocked: Run the UI tests — the sandbox denies ~/.tart") || len(flagged.Held) != 0 {
		t.Fatalf("task announcement not flagged: %+v", flagged)
	}
	var items int
	e.Pool.QueryRow(ctx, `SELECT count(*) FROM notification_items WHERE member_id = $1 AND message_id = $2`, alex.ID, flagged.ID).Scan(&items)
	if items != 1 {
		t.Errorf("notification items for alex: %d", items)
	}
	ps, err := e.Store.PushScheduleFor(ctx, alex.ID)
	if err != nil || ps.DueAt == nil || ps.DueAt.After(time.Now().Add(5*time.Second)) {
		t.Errorf("push not due now: %+v %v", ps, err)
	}
	// The person who blocked it is not told about their own block.
	for _, it := range b.Inbox() {
		if it.Reason == "attention" {
			t.Errorf("blake told about own block: %+v", it)
		}
	}

	// Unblocking clears the flag.
	b.Do("PATCH", "/api/v1/tasks/"+out.Task.ID, map[string]any{"status": "claimed"}).Expect(t, http.StatusOK)
	a.Do("GET", "/api/v1/messages/"+out.Task.MessageID, nil).Expect(t, http.StatusOK).JSON(t, &root)
	if root.Message.NeedsHuman {
		t.Errorf("still flagged after unblock: %+v", root.Message)
	}
}

// TestNeedsHumanMessage (0139): an agent's message with needs_human is
// flagged and reaches the people it mentions at once.
func TestNeedsHumanMessage(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.TeamRoom(alex, "General", blake)
	_, bot := e.AgentKey(alex, "fizz")
	var out struct {
		Message store.Message `json:"message"`
	}
	e.Bearer(bot).Do("POST", "/api/v1/rooms/"+rm.Slug+"/messages", map[string]any{
		"body": "@blake Which one: cancel #0004 or rescope it?", "needs_human": true}).Expect(t, http.StatusCreated).JSON(t, &out)
	if !out.Message.NeedsHuman || !strings.HasPrefix(out.Message.HeldReason, "@blake Which one") {
		t.Fatalf("message %+v", out.Message)
	}
	found := false
	for _, it := range e.As(blake).Inbox() {
		found = found || it.Reason == "attention"
	}
	if !found {
		t.Errorf("blake has no attention item: %+v", e.As(blake).Inbox())
	}
}

// TestTaskRequires (0141): a task records the capabilities it needs.
func TestTaskRequires(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	rm := e.TeamRoom(alex, "General")
	a := e.As(alex)
	var out taskOut
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "UI tests", "requires": []string{"Tart"}}).Expect(t, http.StatusCreated).JSON(t, &out)
	if len(out.Task.Requires) != 1 || out.Task.Requires[0] != "tart" {
		t.Fatalf("requires %+v", out.Task.Requires)
	}
	var cleared taskOut
	a.Do("PATCH", "/api/v1/tasks/"+out.Task.ID, map[string]any{"requires": []string{}}).Expect(t, http.StatusOK).JSON(t, &cleared)
	if cleared.Task.ID != out.Task.ID || len(cleared.Task.Requires) != 0 {
		t.Fatalf("cleared requires %+v", cleared.Task)
	}
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "x", "requires": []string{"rm -rf"}}).Expect(t, http.StatusBadRequest)
}
