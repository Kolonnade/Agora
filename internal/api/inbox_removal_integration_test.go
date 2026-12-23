package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// 0225: what was waiting for a person from a room is not shown or pushed
// once they are out of it.
func TestInboxAfterRemoval(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alice, bob := e.Member("alice"), e.Member("bob")
	rm := e.Room(alice, "Studio", bob)
	stay := e.Room(alice, "Lounge", bob)
	a, b := e.As(alice), e.As(bob)
	ctx := context.Background()
	if _, err := e.Store.AddPushSubscription(ctx, bob.ID, store.PushSubscription{Endpoint: "https://push.example.test/1", P256dh: "k", Auth: "a"}); err != nil {
		t.Fatal(err)
	}
	m := a.Post(rm.Slug, "@bob the plan")
	a.Post(stay.Slug, "@bob hello")
	if n := len(b.Inbox()); n != 2 {
		t.Fatalf("%d items before, want 2", n)
	}
	a.Do("DELETE", "/api/v1/rooms/"+rm.Slug+"/members/bob", nil).Expect(t, http.StatusNoContent)
	a.Do("PATCH", "/api/v1/messages/"+m.ID, map[string]any{"body": "@bob the new plan"}).Expect(t, http.StatusOK)

	if is := b.Inbox(); len(is) != 1 || is[0].RoomID != stay.ID {
		t.Errorf("inbox %+v", is)
	}
	if _, err := e.Pool.Exec(ctx, `UPDATE member_notification_state SET push_enabled = true, push_due_at = now() - interval '1 day' WHERE member_id = $1`, bob.ID); err != nil {
		t.Fatal(err)
	}
	ps, err := e.Store.ClaimDuePushes(ctx, 10)
	if err != nil || len(ps) != 1 || len(ps[0].Messages) != 1 || ps[0].Messages[0].RoomSlug != stay.Slug {
		t.Errorf("pushes %+v %v", ps, err)
	}
}
