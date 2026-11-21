package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	pstore "github.com/Kolonnade/Poikile/store"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/assets"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestScheduledDeletionJob: the cleanup job (0032) leaves a pending room's
// bucket and rows alone until its delete_at, reminds the owner a day
// before, then deletes it; it is idempotent, and leaves a restored room.
func TestScheduledDeletionJob(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Doomed", blake)
	kept := e.Room(alex, "Kept", blake)
	full, _ := e.Store.RoomFor(ctx, rm.ID, alex.ID)
	a := e.As(alex)
	img := a.Upload(rm.Slug, "p.png", "image/png", tu.PNG(t, 64, 64))
	a.Post(rm.Slug, "@blake hi")
	a.Do("DELETE", "/api/v1/rooms/"+rm.Slug+"?confirm="+rm.Slug, nil).Expect(t, http.StatusAccepted)
	a.Do("DELETE", "/api/v1/rooms/"+kept.Slug+"?confirm="+kept.Slug, nil).Expect(t, http.StatusAccepted)
	a.Do("POST", "/api/v1/rooms/"+kept.Slug+"/restore", nil).Expect(t, http.StatusOK)
	start := time.Now()
	srv := &Server{Store: e.Store, Assets: e.Assets, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	pass := func(now time.Time) {
		srv.RemindDeletions(ctx, now)
		srv.BeginDueDeletions(ctx, now)
		srv.DeleteRooms(ctx)
	}
	rowCount := func() int {
		var n int
		e.Pool.QueryRow(ctx, `SELECT count(*) FROM rooms WHERE id = $1`, rm.ID).Scan(&n)
		return n
	}
	objectKept := func() bool {
		_, _, err := e.Provider.Get(ctx, full.Bucket, assets.OriginalKey(img.ID))
		return err == nil
	}
	reminders := func() int {
		n := 0
		for _, it := range a.Inbox() {
			if it.Reason == "deletion" && it.RoomID == rm.ID {
				if it.DeleteAt == nil || it.Room != rm.Slug {
					t.Fatalf("reminder %+v", it)
				}
				n++
			}
		}
		return n
	}

	// Now, and 12 days on: nothing is removed, nobody reminded.
	pass(start)
	pass(start.Add(12 * 24 * time.Hour))
	if rowCount() != 1 || !objectKept() || reminders() != 0 {
		t.Fatalf("early pass: rows %d, object %v, reminders %d", rowCount(), objectKept(), reminders())
	}
	// Blake's mention stays hidden with the room.
	for _, it := range e.As(blake).Inbox() {
		if it.RoomID == rm.ID {
			t.Fatalf("member's inbox shows the pending room: %+v", it)
		}
	}
	// A day before: the owner is reminded, once; still nothing removed.
	pass(start.Add(api.DefaultRoomDeleteAfter - 23*time.Hour))
	pass(start.Add(api.DefaultRoomDeleteAfter - time.Hour))
	if rowCount() != 1 || !objectKept() || reminders() != 1 {
		t.Fatalf("day before: rows %d, object %v, reminders %d", rowCount(), objectKept(), reminders())
	}
	// Past delete_at: the files, bucket and rows go, with an audit entry.
	pass(start.Add(api.DefaultRoomDeleteAfter + time.Minute))
	if rowCount() != 0 || objectKept() {
		t.Fatalf("after delete_at: rows %d, object %v", rowCount(), objectKept())
	}
	if err := e.Provider.Put(ctx, full.Bucket, "x", strings.NewReader("x"), pstore.ObjectInfo{}); !errors.Is(err, pstore.ErrNoBucket) {
		t.Fatalf("bucket not deleted: %v", err)
	}
	for _, q := range []string{
		`SELECT count(*) FROM room_members WHERE room_id = $1`,
		`SELECT count(*) FROM messages WHERE room_id = $1`,
		`SELECT count(*) FROM assets WHERE room_id = $1`,
		`SELECT count(*) FROM inbox WHERE room_id = $1`,
	} {
		var n int
		if e.Pool.QueryRow(ctx, q, rm.ID).Scan(&n); n != 0 {
			t.Errorf("%s: %d rows left", q, n)
		}
	}
	var target, label string
	if err := e.Pool.QueryRow(ctx, `SELECT target, key_label FROM audit_log WHERE member_id = $1 AND room_id = $2 AND action = 'room.deleted'`, alex.ID, rm.ID).
		Scan(&target, &label); err != nil || target != rm.Slug || label != "deletion" {
		t.Fatalf("completion audit %q %q %v", target, label, err)
	}
	// Idempotent; the restored room is untouched by every pass.
	pass(start.Add(60 * 24 * time.Hour))
	if rooms, _ := e.Store.RoomsDeleting(ctx); len(rooms) != 0 {
		t.Fatalf("still deleting %+v", rooms)
	}
	e.As(blake).Do("GET", "/api/v1/rooms/"+kept.Slug, nil).Expect(t, http.StatusOK)
}
