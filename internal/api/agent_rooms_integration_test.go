package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// A room a hosted agent creates belongs to its owner, who can invite to it
// and manage it; the agent keeps owner rights in that room only (0121).
func TestAgentCreatedRoomBelongsToItsOwner(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	lab := e.Room(brennan, "Lab")
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "maker", "runtime": "claude",
		"scopes": []string{"rooms:read", "rooms:create", "rooms:manage", "rooms:delete", "messages:write"}})
	b.Do("POST", "/api/v1/rooms/"+lab.Slug+"/members", map[string]string{"member": "maker"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	b.Post(lab.Slug, "@maker make a room")
	c := claim(t, e.Bearer(rs))
	if c == nil {
		t.Fatal("no run")
	}
	tok := e.Bearer(c.Run.Token)

	var made struct {
		Room store.Room `json:"room"`
	}
	tok.Do("POST", "/api/v1/rooms", map[string]string{"name": "Agent Den"}).Expect(t, http.StatusCreated).JSON(t, &made)
	if made.Room.OwnerID != brennan.ID {
		t.Fatalf("owner %s, want the agent's owner %s", made.Room.OwnerID, brennan.ID)
	}
	if made.Room.Role != "owner" {
		t.Fatalf("the creating agent sees role %q, want owner", made.Room.Role)
	}
	slug := made.Room.Slug

	// The owner is in it, as its owner, and can manage it and invite to it.
	var mine struct {
		Room store.Room `json:"room"`
	}
	b.Do("GET", "/api/v1/rooms/"+slug, nil).Expect(t, http.StatusOK).JSON(t, &mine)
	if mine.Room.Role != "owner" {
		t.Fatalf("owner's role %q", mine.Room.Role)
	}
	b.Do("PATCH", "/api/v1/rooms/"+slug, map[string]any{"topic": "set by the owner"}).Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/rooms/"+slug+"/invites", map[string]any{}).Expect(t, http.StatusCreated)

	// The agent still manages the room it made...
	tok.Do("PATCH", "/api/v1/rooms/"+slug, map[string]any{"name": "Agent Den 2"}).Expect(t, http.StatusOK)
	// ...but is a member there, so its owner can take it out...
	var members struct {
		Members []store.RoomMember `json:"members"`
	}
	b.Do("GET", "/api/v1/rooms/"+slug+"/members", nil).Expect(t, http.StatusOK).JSON(t, &members)
	roles := map[string]string{}
	for _, m := range members.Members {
		roles[m.Handle] = m.Role
	}
	if roles["brennan"] != "owner" || roles["maker"] != "member" {
		t.Fatalf("roles %v", roles)
	}
	// ...it has no owner rights in its owner's other rooms...
	tok.Do("PATCH", "/api/v1/rooms/"+lab.Slug, map[string]any{"name": "Renamed"}).Expect(t, http.StatusForbidden)
	// ...and deleting stays with the person.
	tok.Do("DELETE", "/api/v1/rooms/"+slug+"?confirm="+slug, nil).Expect(t, http.StatusForbidden)
	b.Do("DELETE", "/api/v1/rooms/"+slug+"/members/maker", nil).Expect(t, http.StatusNoContent)

	var after struct {
		Rooms []store.Room `json:"rooms"`
	}
	b.Do("GET", "/api/v1/rooms", nil).Expect(t, http.StatusOK).JSON(t, &after)
	found := false
	for _, r := range after.Rooms {
		found = found || (r.Slug == slug && r.Role == "owner")
	}
	if !found {
		t.Fatalf("the owner's rooms lack %s", slug)
	}
	var createdBy string
	if err := e.Pool.QueryRow(context.Background(), `SELECT COALESCE(created_by::text, '') FROM rooms WHERE slug = $1`, slug).Scan(&createdBy); err != nil || createdBy == "" {
		t.Fatalf("created_by %q %v", createdBy, err)
	}
}
