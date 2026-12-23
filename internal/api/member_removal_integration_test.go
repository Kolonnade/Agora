package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// handles lists who is in a room or a team.
func handles(t *testing.T, c *tu.Client, path string) string {
	t.Helper()
	var out struct {
		Members []store.Member `json:"members"`
	}
	c.Do("GET", path, nil).Expect(t, http.StatusOK).JSON(t, &out)
	hs := make([]string, len(out.Members))
	for i, m := range out.Members {
		hs[i] = m.Handle
	}
	return " " + strings.Join(hs, " ") + " "
}

// 0223: removing a person from a room or a team removes their own agents
// too, and nobody else's.
func TestRemovedPersonTakesAgents(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alice, bob := e.Member("alice"), e.Member("bob")
	rm := e.Room(alice, "Studio", bob)
	a, b := e.As(alice), e.As(bob)
	team := e.Team(alice, rm)
	room, crew := "/api/v1/rooms/"+rm.Slug, "/api/v1/teams/"+team.Slug
	a.Do("POST", crew+"/members", map[string]string{"member": "bob"}).Expect(t, http.StatusOK)
	helper := createAgent(t, b, map[string]any{"handle": "helper", "runtime": "claude"})
	createAgent(t, a, map[string]any{"handle": "coder", "runtime": "claude"})
	for h, c := range map[string]*tu.Client{"helper": b, "coder": a} {
		c.Do("POST", room+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
		c.Do("POST", crew+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	ctx := context.Background()
	if _, err := e.Pool.Exec(ctx, `UPDATE teams SET pm_id = $2 WHERE id = $1`, team.ID, helper.ID); err != nil {
		t.Fatal(err)
	}

	a.Do("DELETE", crew+"/members/bob", nil).Expect(t, http.StatusNoContent)
	a.Do("DELETE", room+"/members/bob", nil).Expect(t, http.StatusNoContent)

	if hs := handles(t, a, room+"/members"); strings.Contains(hs, " helper ") || strings.Contains(hs, " bob ") || !strings.Contains(hs, " coder ") {
		t.Errorf("the room still has%s", hs)
	}
	var n int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM team_members t JOIN members m ON m.id = t.member_id
		WHERE t.team_id = $1 AND m.handle IN ('bob', 'helper')`, team.ID).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d of bob's are still on the team (%v)", n, err)
	}
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM teams WHERE id = $1 AND pm_id IS NOT NULL`, team.ID).Scan(&n); err != nil || n != 0 {
		t.Errorf("a removed agent still leads the team (%v)", err)
	}
	// Open streams drop the room on this event.
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE type = 'member.removed' AND data->>'member_id' = $1`, helper.ID).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d member.removed events for the agent (%v)", n, err)
	}
}
