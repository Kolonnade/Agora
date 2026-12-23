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

// 0224: the room's owner sees and revokes its invite links, and removing a
// person revokes the open ones.
func TestRoomInviteRevoke(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alice, bob := e.Member("alice"), e.Member("bob")
	rm := e.Room(alice, "Studio", bob)
	other := e.Room(alice, "Other")
	a, b := e.As(alice), e.As(bob)
	path := "/api/v1/rooms/" + rm.Slug + "/invites"
	type made struct {
		Invite store.Invite `json:"invite"`
		URL    string       `json:"url"`
	}
	invite := func(p string) made {
		t.Helper()
		var m made
		a.Do("POST", p, map[string]any{"max_uses": 5}).Expect(t, http.StatusCreated).JSON(t, &m)
		return m
	}
	works := func(m made) bool {
		_, _, err := e.Store.InviteRoom(context.Background(), api.InviteHash(m.URL[strings.LastIndex(m.URL, "/")+1:]))
		return err == nil
	}
	list := func() []store.Invite {
		t.Helper()
		var out struct {
			Invites []store.Invite `json:"invites"`
		}
		a.Do("GET", path, nil).Expect(t, http.StatusOK).JSON(t, &out)
		return out.Invites
	}
	one, two, elsewhere := invite(path), invite(path), invite("/api/v1/rooms/"+other.Slug+"/invites")
	if n := len(list()); n != 2 {
		t.Fatalf("%d invites listed, want 2", n)
	}

	// Only the owner, only in a browser, and only this room's.
	b.Do("GET", path, nil).Expect(t, http.StatusForbidden)
	b.Do("DELETE", path+"/"+one.Invite.ID, nil).Expect(t, http.StatusForbidden)
	_, k := e.Key(alice, api.KeyRequest{Label: "k", Scopes: []string{"rooms:read", "rooms:manage"}})
	e.Bearer(k).Do("GET", path, nil).Expect(t, http.StatusForbidden)
	a.Do("DELETE", path+"/"+elsewhere.Invite.ID, nil).Expect(t, http.StatusNotFound)
	a.Do("DELETE", path+"/nope", nil).Expect(t, http.StatusNotFound)

	a.Do("DELETE", path+"/"+one.Invite.ID, nil).Expect(t, http.StatusNoContent)
	if works(one) || !works(two) {
		t.Fatal("revoking one link must stop that one only")
	}
	if is := list(); len(is) != 1 || is[0].ID != two.Invite.ID {
		t.Fatalf("listed %+v", is)
	}

	// An open sign-up invite no longer leads to the room either.
	if _, err := e.Store.CreateSignupInvite(context.Background(), alice.ID, rm.ID, []byte("signup"), "", 3600e9, 1); err != nil {
		t.Fatal(err)
	}
	a.Do("DELETE", "/api/v1/rooms/"+rm.Slug+"/members/bob", nil).Expect(t, http.StatusNoContent)
	if works(two) || !works(elsewhere) {
		t.Fatal("removing a person must revoke this room's links only")
	}
	var n int
	if err := e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM signup_invites WHERE room_id = $1`, rm.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d sign-up invites still join the room (%v)", n, err)
	}
}
