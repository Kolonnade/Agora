package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// Room floors (0099): each person's own arrangement of the rooms they
// belong to. A room is always on exactly one floor; everyone has one
// permanent Ground floor. Everything here is the caller's own: anyone
// else's floor is a 404, the same answer as no such floor.
func TestFloors(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	b, k := e.As(brennan), e.As(blake)
	home := e.Room(brennan, "Home")
	garage := e.Room(brennan, "Garage")
	shop := e.Room(blake, "Shop", brennan)

	type floor struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Ground   bool   `json:"ground"`
		Position int    `json:"position"`
		Rooms    int    `json:"rooms"`
		Unread   int64  `json:"unread"`
		Mentions int64  `json:"mentions"`
	}
	type listOut struct {
		Floors []floor `json:"floors"`
	}
	list := func(c *tu.Client) []floor {
		var out listOut
		c.Do("GET", "/api/v1/me/floors", nil).Expect(t, http.StatusOK).JSON(t, &out)
		return out.Floors
	}

	// Everyone has a Ground floor, holding all their rooms to start.
	fs := list(b)
	if len(fs) != 1 || !fs[0].Ground || fs[0].Rooms != 3 || fs[0].Name != "Ground floor" {
		t.Fatalf("ground floor: %+v", fs)
	}
	if ks := list(k); len(ks) != 1 || !ks[0].Ground || ks[0].Rooms != 1 {
		t.Fatalf("blake's ground floor: %+v", ks)
	}
	ground := fs[0].ID

	// Create, rename, reorder: the caller's own.
	var made struct{ Floor floor }
	b.Do("POST", "/api/v1/me/floors", map[string]string{"name": "  Development  "}).Expect(t, http.StatusCreated).JSON(t, &made)
	if made.Floor.Name != "Development" || made.Floor.Position != 1 {
		t.Fatalf("created: %+v", made.Floor)
	}
	dev := made.Floor.ID
	b.Do("POST", "/api/v1/me/floors", map[string]string{"name": ""}).Expect(t, http.StatusBadRequest)
	b.Do("PATCH", "/api/v1/floors/"+dev, map[string]string{"name": "Dev"}).Expect(t, http.StatusOK)
	k.Do("PATCH", "/api/v1/floors/"+dev, map[string]string{"name": "not yours"}).Expect(t, http.StatusNotFound)
	k.Do("POST", "/api/v1/me/floors", map[string]string{"name": "Blake"}).Expect(t, http.StatusCreated)

	// A room moves onto exactly one floor: it leaves the floor it was on.
	b.Do("PUT", "/api/v1/floors/"+dev+"/rooms/"+home.Slug, nil).Expect(t, http.StatusOK)
	b.Do("PUT", "/api/v1/floors/"+dev+"/rooms/"+garage.ID, nil).Expect(t, http.StatusOK)
	b.Do("PUT", "/api/v1/floors/"+dev+"/rooms/"+shop.Slug, nil).Expect(t, http.StatusOK) // brennan is in it
	b.Do("PUT", "/api/v1/floors/"+dev+"/rooms/nope", nil).Expect(t, http.StatusNotFound)
	k.Do("PUT", "/api/v1/floors/"+dev+"/rooms/"+shop.Slug, nil).Expect(t, http.StatusNotFound)
	fs = list(b)
	if fs[0].Rooms+fs[1].Rooms != 3 || fs[1].Rooms != 3 {
		t.Fatalf("after moves: %+v", fs)
	}
	var on bool
	if err := e.Pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM room_members rm JOIN rooms r ON r.id = rm.room_id
		WHERE rm.member_id = $1 AND r.slug = $2 AND rm.floor_id = $3)`, brennan.ID, home.Slug, dev).Scan(&on); err != nil {
		t.Fatal(err)
	}
	if !on {
		t.Fatal("home not on the Dev floor")
	}

	// The Ground floor is permanent; a floor with rooms is not removable.
	b.Do("DELETE", "/api/v1/floors/"+ground, nil).Expect(t, http.StatusConflict)
	b.Do("DELETE", "/api/v1/floors/"+dev, nil).Expect(t, http.StatusConflict)
	// Reorder: Dev first, then Ground.
	b.Do("PATCH", "/api/v1/floors/"+dev, map[string]any{"to": 0}).Expect(t, http.StatusOK)
	if fs = list(b); fs[0].ID != dev || fs[1].ID != ground {
		t.Fatalf("reordered: %+v", fs)
	}
	// Remove the empty Blake floor.
	var blakes struct{ Floor floor }
	k.Do("POST", "/api/v1/me/floors", map[string]string{"name": "Extra"}).Expect(t, http.StatusCreated).JSON(t, &blakes)
	k.Do("DELETE", "/api/v1/floors/"+blakes.Floor.ID, nil).Expect(t, http.StatusOK)
	k.Do("DELETE", "/api/v1/floors/"+blakes.Floor.ID, nil).Expect(t, http.StatusNotFound)

	// Reads need rooms:read; writes need prefs:write.
	_, narrow := e.Key(brennan, api.KeyRequest{Label: "narrow", Preset: "custom", Scopes: []string{"messages:write"}})
	nk := e.Bearer(narrow)
	nk.Do("GET", "/api/v1/me/floors", nil).Expect(t, http.StatusForbidden)
	nk.Do("POST", "/api/v1/me/floors", map[string]string{"name": "no"}).Expect(t, http.StatusForbidden)
	nk.Do("PUT", "/api/v1/floors/"+dev+"/rooms/"+shop.Slug, nil).Expect(t, http.StatusForbidden)
}
