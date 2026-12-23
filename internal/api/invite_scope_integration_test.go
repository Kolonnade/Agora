package api_test

import (
	"net/http"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/authz"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// Only a key with people:invite makes invites, within its member's limits,
// and no hosted agent can hold it (0211).
func TestInviteScope(t *testing.T) {
	const path = "/api/v1/signup-invites"
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	mine, second, theirs := e.Room(alex, "Mine"), e.Room(alex, "Second"), e.Room(blake, "Theirs")

	var others []string
	for _, s := range authz.AllScopes {
		if s != authz.PeopleInvite {
			others = append(others, string(s))
		}
	}
	_, all := e.Key(alex, api.KeyRequest{Label: "others", Scopes: others})
	for _, m := range []string{"GET", "POST"} {
		if r := e.Bearer(all).Do(m, path, map[string]any{}); r.Status != http.StatusForbidden || r.ErrCode() != "missing_scope" {
			t.Errorf("%s without the scope: %d %s", m, r.Status, r.Body)
		}
	}

	_, secret := e.Key(alex, api.KeyRequest{Label: "invites", Preset: "invites"})
	k := e.Bearer(secret)
	var made struct {
		Invite struct{ ID, Room, Creator string }
		URL    string
	}
	k.Do("POST", path, map[string]any{"room": mine.Slug, "note": "Ada"}).Expect(t, http.StatusCreated).JSON(t, &made)
	if made.URL == "" || made.Invite.Room != mine.Slug || made.Invite.Creator != "alex" {
		t.Fatalf("%+v", made)
	}
	k.Do("POST", path, map[string]any{"room": theirs.Slug}).Expect(t, http.StatusNotFound)
	k.Do("GET", "/api/v1/rooms", nil).Expect(t, http.StatusForbidden)
	k.Do("POST", "/api/v1/rooms/"+mine.Slug+"/invites", map[string]any{}).Expect(t, http.StatusForbidden)
	k.Do("DELETE", path+"/"+made.Invite.ID, nil).Expect(t, http.StatusNoContent)

	// A key kept to one room can't add people to another.
	_, one := e.Key(alex, api.KeyRequest{Label: "one", Preset: "invites", RoomIDs: []string{mine.ID}})
	e.Bearer(one).Do("POST", path, map[string]any{"room": second.Slug}).Expect(t, http.StatusNotFound)
	e.Bearer(one).Do("POST", path, map[string]any{"room": mine.Slug}).Expect(t, http.StatusCreated)

	if authz.ValidAgentScope(string(authz.PeopleInvite)) {
		t.Error("a hosted agent may hold people:invite")
	}
	if r := e.As(alex).Do("POST", "/api/v1/agents", map[string]any{"handle": "bot", "name": "Bot", "runtime": "claude", "scopes": []string{"rooms:read", "people:invite"}}); r.Status != http.StatusBadRequest {
		t.Errorf("an agent with people:invite: %d %s", r.Status, r.Body)
	}
}
