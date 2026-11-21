package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

func taskIn(t *testing.T, c *tu.Client, room, title string) store.Task {
	t.Helper()
	var out struct {
		Task store.Task `json:"task"`
	}
	c.Do("POST", "/api/v1/tasks", map[string]any{"room": room, "title": title}).Expect(t, http.StatusCreated).JSON(t, &out)
	return out.Task
}

func roomMessages(t *testing.T, c *tu.Client, room string) []store.Message {
	t.Helper()
	var out struct {
		Messages []store.Message `json:"messages"`
	}
	c.Do("GET", "/api/v1/rooms/"+room+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &out)
	return out.Messages
}

func testServer(e *tu.Env) *Server {
	return &Server{Store: e.Store, Assets: e.Assets, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// TestAutoRetire: a team may retire its work rooms once their tasks are all
// done or cancelled and they have been quiet for its retire_after_days; it
// is off by default, and only work rooms are retired (0024).
func TestAutoRetire(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	srv := testServer(e)
	brennan := e.Member("brennan")
	b := e.As(brennan)
	core := e.TeamRoom(brennan, "Core")
	t1, t2, t3 := taskIn(t, b, core.Slug, "One"), taskIn(t, b, core.Slug, "Two"), taskIn(t, b, core.Slug, "Three")
	var wr struct {
		Room store.Room `json:"room"`
	}
	b.Do("POST", "/api/v1/teams/"+*core.Team+"/rooms", map[string]any{"name": "Batch", "tasks": []string{t1.ID, t2.ID}}).
		Expect(t, http.StatusCreated).JSON(t, &wr)
	batch := wr.Room
	for _, k := range []store.Task{t1, t2, t3} {
		b.Do("PATCH", "/api/v1/tasks/"+k.ID, map[string]any{"status": map[string]string{t1.ID: "done", t2.ID: "cancelled", t3.ID: "done"}[k.ID]}).Expect(t, http.StatusOK)
	}
	retired := func(id string) bool {
		rm, err := e.Store.RoomFor(ctx, id, brennan.ID)
		if err != nil {
			t.Fatal(err)
		}
		return rm.RetiredAt != nil
	}

	// Off by default.
	srv.RetireRooms(ctx, time.Now().Add(30*24*time.Hour))
	if retired(batch.ID) {
		t.Fatal("retired with the setting off")
	}
	if r := b.Do("PATCH", "/api/v1/teams/"+*core.Team, map[string]any{"retire_after_days": 366}); r.Status != http.StatusBadRequest {
		t.Fatalf("366 days: %d", r.Status)
	}
	var team struct {
		Team store.Team `json:"team"`
	}
	b.Do("PATCH", "/api/v1/teams/"+*core.Team, map[string]any{"retire_after_days": 2}).Expect(t, http.StatusOK).JSON(t, &team)
	if team.Team.RetireAfterDays != 2 {
		t.Fatalf("team %+v", team.Team)
	}

	// Not quiet long enough.
	srv.RetireRooms(ctx, time.Now().Add(24*time.Hour))
	if retired(batch.ID) {
		t.Fatal("retired after a day")
	}
	// A task reopened: not finished.
	b.Do("PATCH", "/api/v1/tasks/"+t2.ID, map[string]any{"status": "open"}).Expect(t, http.StatusOK)
	srv.RetireRooms(ctx, time.Now().Add(3*24*time.Hour))
	if retired(batch.ID) {
		t.Fatal("retired with a task open")
	}
	b.Do("PATCH", "/api/v1/tasks/"+t2.ID, map[string]any{"status": "cancelled"}).Expect(t, http.StatusOK)

	// Finished and quiet for 2 days: retired, by nobody, and kept.
	srv.RetireRooms(ctx, time.Now().Add(3*24*time.Hour))
	rm, _ := e.Store.RoomFor(ctx, batch.ID, brennan.ID)
	if rm.RetiredAt == nil || rm.RetiredBy != nil || rm.Status != "active" {
		t.Fatalf("auto-retired %+v", rm)
	}
	// It is read-only now.
	if r := b.Do("POST", "/api/v1/rooms/"+batch.Slug+"/messages", map[string]any{"body": "hi"}); r.Status != http.StatusConflict {
		t.Fatalf("post in an auto-retired room: %d", r.Status)
	}
	// Later passes leave it as it is (nothing is deleted).
	srv.RetireRooms(ctx, time.Now().Add(60*24*time.Hour))
	srv.DeleteRooms(ctx)
	if !retired(batch.ID) {
		t.Fatal("not kept")
	}
	msgs := roomMessages(t, b, batch.Slug)
	if last := msgs[len(msgs)-1]; !strings.Contains(last.Body, "Retired automatically") || !strings.Contains(last.Body, "The 2 tasks") || last.Via == nil || last.Via.Label != store.RetireLabel {
		t.Fatalf("notice %q", last.Body)
	}
	// The team's main room is not a work room: never retired on its own.
	if retired(core.ID) {
		t.Fatal("core retired")
	}
	var audit struct {
		Entries []struct {
			Action, Target string
		} `json:"entries"`
	}
	b.Do("GET", "/api/v1/audit", nil).Expect(t, http.StatusOK).JSON(t, &audit)
	if audit.Entries[0].Action != "room.retire" || !strings.HasSuffix(audit.Entries[0].Target, "(automatic)") {
		t.Fatalf("audit %+v", audit.Entries[0])
	}
	// The owner can un-retire it; then it is retired again only after
	// another quiet period.
	b.Do("POST", "/api/v1/rooms/"+batch.Slug+"/unretire", nil).Expect(t, http.StatusOK)
	srv.RetireRooms(ctx, time.Now().Add(time.Hour))
	if retired(batch.ID) {
		t.Fatal("retired again at once")
	}
}
