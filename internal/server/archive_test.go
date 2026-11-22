package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	pstore "github.com/Kolonnade/Poikile/store"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/archive"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestArchiveOutlivesDeletion: an archive is kept in the room's exports
// bucket, not the room's own, so a deletion that goes through (0032) leaves
// it for its 48 hours: the owner downloads it while the room is pending
// deletion and after its rows are gone, and the expiry pass then deletes it
// with its bucket (0033).
func TestArchiveOutlivesDeletion(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Doomed", blake)
	full, _ := e.Store.RoomFor(ctx, rm.ID, alex.ID)
	a := e.As(alex)
	a.Upload(rm.Slug, "notes.md", "text/markdown", []byte("# notes"))
	a.Post(rm.Slug, "keep a copy")

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := &Server{Store: e.Store, Assets: e.Assets, Log: log,
		Archives: &archive.Builder{Store: e.Store, Assets: e.Assets, Log: log, BaseURL: e.URL, TempDir: t.TempDir()}}

	var res struct {
		Archive store.Archive `json:"archive"`
	}
	a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/archives", nil).Expect(t, http.StatusAccepted).JSON(t, &res)
	x := res.Archive
	if x.Bucket != "" {
		t.Fatalf("bucket leaked in JSON: %+v", x)
	}
	// Made the day before the deletion goes through, so it would still have
	// most of its 48 hours left.
	start := time.Now()
	ready := start.Add(api.DefaultRoomDeleteAfter - time.Hour)
	srv.Archives.BuildPending(ctx, func() time.Time { return ready })
	got, err := e.Store.ArchiveByID(ctx, x.ID)
	if err != nil || got.Status != "ready" || got.Bucket == full.Bucket {
		t.Fatalf("archive %+v %v (room bucket %s)", got, err, full.Bucket)
	}

	// Pending deletion: hidden from everyone, but the owner's archive
	// still downloads; the room's list is gone with the room.
	a.Do("DELETE", "/api/v1/rooms/"+rm.Slug+"?confirm="+rm.Slug, nil).Expect(t, http.StatusAccepted)
	a.Do("GET", "/api/v1/rooms/"+rm.Slug+"/archives", nil).Expect(t, http.StatusNotFound)
	a.Do("GET", x.Path, nil).Expect(t, http.StatusOK)
	e.As(blake).Do("GET", x.Path, nil).Expect(t, http.StatusNotFound)

	// The deletion goes through: files, room bucket and rows are removed;
	// the archive is not.
	pass := func(now time.Time) {
		srv.RemindDeletions(ctx, now)
		srv.BeginDueDeletions(ctx, now)
		srv.DeleteRooms(ctx)
		srv.Archives.Expire(ctx, now)
	}
	pass(start.Add(api.DefaultRoomDeleteAfter + time.Minute))
	var n int
	if e.Pool.QueryRow(ctx, `SELECT count(*) FROM rooms WHERE id = $1`, rm.ID).Scan(&n); n != 0 {
		t.Fatal("room not deleted")
	}
	if err := e.Provider.Put(ctx, full.Bucket, "x", nil, pstore.ObjectInfo{}); !errors.Is(err, pstore.ErrNoBucket) {
		t.Fatalf("room bucket kept: %v", err)
	}
	got, _ = e.Store.ArchiveByID(ctx, x.ID)
	if got.RoomID != "" || got.Room != rm.Slug || got.Status != "ready" {
		t.Fatalf("archive after deletion %+v", got)
	}
	r := a.Do("GET", x.Path, nil).Expect(t, http.StatusOK)
	if len(r.Body) == 0 || r.Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("download after deletion: %v", r.Header)
	}
	// A new room taking the freed slug does not list the old archive.
	rm2 := e.Room(alex, "Doomed")
	var l struct {
		Archives []store.Archive `json:"archives"`
	}
	a.Do("GET", "/api/v1/rooms/"+rm2.Slug+"/archives", nil).Expect(t, http.StatusOK).JSON(t, &l)
	if len(l.Archives) != 0 {
		t.Fatalf("new room lists the old archive: %s", mustJSON(l))
	}

	// 48 hours after it was ready, the cleanup pass deletes it and its
	// exports bucket.
	pass(ready.Add(47 * time.Hour))
	if got, _ = e.Store.ArchiveByID(ctx, x.ID); got.Status != "ready" {
		t.Fatalf("expired early %+v", got)
	}
	pass(ready.Add(48*time.Hour + time.Minute))
	got, _ = e.Store.ArchiveByID(ctx, x.ID)
	if got.Status != "expired" {
		t.Fatalf("not expired %+v", got)
	}
	if _, _, err := e.Provider.Get(ctx, got.Bucket, store.ArchiveKey(x.ID)); !errors.Is(err, pstore.ErrNotFound) {
		t.Fatalf("zip kept: %v", err)
	}
	if err := e.Provider.Put(ctx, got.Bucket, "x", nil, pstore.ObjectInfo{}); !errors.Is(err, pstore.ErrNoBucket) {
		t.Fatalf("exports bucket kept: %v", err)
	}
	a.Do("GET", x.Path, nil).Expect(t, http.StatusGone)
}

// TestArchiveWorkerWakes: the server's archive worker builds an archive as
// soon as the API asks for one.
func TestArchiveWorkerWakes(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	alex := e.Member("alex")
	rm := e.Room(alex, "Live")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := &Server{Store: e.Store, Assets: e.Assets, Log: log, archiveWake: make(chan struct{}, 1),
		Archives: &archive.Builder{Store: e.Store, Assets: e.Assets, Log: log, BaseURL: e.URL, TempDir: t.TempDir()}}
	go srv.archiveWorker(ctx)
	bkt, _ := e.Assets.ExportsBucket(rm.ID)
	x, _, err := e.Store.RequestArchive(ctx, rm.ID, alex.ID, bkt)
	if err != nil {
		t.Fatal(err)
	}
	srv.WakeArchives()
	tu.Eventually(t, 5*time.Second, "archive built", func() bool {
		got, _ := e.Store.ArchiveByID(ctx, x.ID)
		return got.Status == "ready"
	})
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
