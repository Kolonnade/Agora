package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// 0226: adding someone by handle doesn't tell a key their address, and
// neither does the event the room's members and agents receive.
func TestAddedMemberEmail(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alice, bob := e.Member("alice"), e.Member("bob")
	if bob.Email == "" {
		t.Fatal("bob needs an address for this test")
	}
	rm := e.Room(alice, "Studio")
	team := e.Team(alice, rm)
	_, s := e.Key(alice, api.KeyRequest{Label: "k", Scopes: []string{"rooms:read", "rooms:manage", "teams:manage"}})
	for _, p := range []string{"/api/v1/rooms/" + rm.Slug, "/api/v1/teams/" + team.Slug} {
		r := e.Bearer(s).Do("POST", p+"/members", map[string]string{"member": "bob"}).Expect(t, http.StatusOK)
		if strings.Contains(string(r.Body), bob.Email) {
			t.Errorf("%s: %s", p, r.Body)
		}
	}
	var n int
	if err := e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM events WHERE type = 'member.added' AND strpos(data::text, $1) > 0`, bob.Email).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d events carry the address (%v)", n, err)
	}
}
