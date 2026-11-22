package mcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestArchiveTools: create_room_archive needs rooms:manage and the owner,
// returns preparing, and list_room_archives shows it; retire_room with
// archive asks for one too (0033).
func TestArchiveTools(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	done := e.Room(alex, "Done")

	_, rsec := e.Key(alex, api.KeyRequest{Label: "reader", Scopes: []string{"rooms:read"}})
	rcs := connect(t, e, rsec)
	if names := toolNames(t, rcs); !slices.Contains(names, "list_room_archives") || slices.Contains(names, "create_room_archive") {
		t.Fatalf("reader's tools %v", names)
	}
	_, osec := e.Key(alex, api.KeyRequest{Label: "owner", Scopes: []string{"rooms:read", "rooms:manage"}})
	ocs := connect(t, e, osec)
	s := ok(t, call(t, ocs, "create_room_archive", map[string]any{"room": rm.Slug}))
	if !strings.Contains(s, `"status": "preparing"`) || !strings.Contains(s, `/api/v1/rooms/`+rm.Slug+`/archives/`) {
		t.Fatalf("create_room_archive %s", s)
	}
	if s := ok(t, call(t, rcs, "list_room_archives", map[string]any{"room": rm.Slug})); !strings.Contains(s, `"status": "preparing"`) {
		t.Fatalf("list_room_archives %s", s)
	}
	// Blake is a member, not the owner.
	_, bsec := e.Key(blake, api.KeyRequest{Label: "member", Scopes: []string{"rooms:read", "rooms:manage"}})
	if res := call(t, connect(t, e, bsec), "create_room_archive", map[string]any{"room": rm.Slug}); !res.IsError || !strings.Contains(text(res, 0), "owner") {
		t.Fatalf("member's create_room_archive %s", text(res, 0))
	}
	s = ok(t, call(t, ocs, "retire_room", map[string]any{"room": done.Slug, "archive": true}))
	if !strings.Contains(s, `"retired_at"`) || !strings.Contains(s, `"archive"`) || !strings.Contains(s, `"preparing"`) {
		t.Fatalf("retire_room with archive %s", s)
	}
}
