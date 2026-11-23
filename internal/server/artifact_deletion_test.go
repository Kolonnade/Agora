package server

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	pstore "github.com/Kolonnade/Poikile/store"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestArtifactDeletionJob (0077): the deletion worker leaves a pending
// artifact alone until its delete_at, then removes every object of every
// version, the bucket and the rows (grants too), and audits it. A restored
// artifact is kept. A bucket that still holds an object no version records
// is logged and retried on the next pass, and the others go on.
func TestArtifactDeletionJob(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	alex := e.Member("alex")
	e.Member("blake") // a grant goes to blake
	a := e.As(alex)
	create := func(title string) string {
		t.Helper()
		var out struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		a.Do("POST", "/api/v1/artifacts", map[string]any{"title": title, "files": []any{
			map[string]any{"path": "index.html", "content": "v1"}, map[string]any{"path": "a.js", "content": "1"}}}).
			Expect(t, http.StatusCreated).JSON(t, &out)
		// Version 2 replaces one file and keeps the other's object.
		a.Do("POST", "/api/v1/artifacts/"+out.Artifact.ID+"/versions", map[string]any{"base_version": 1,
			"files": []any{map[string]any{"path": "index.html", "content": "v2"}}}).Expect(t, http.StatusOK)
		return out.Artifact.ID
	}
	doomed, kept, stuck := create("Doomed"), create("Kept"), create("Stuck")
	a.Do("POST", "/api/v1/artifacts/"+doomed+"/access", map[string]any{"member": "blake"}).Expect(t, http.StatusOK)
	keys, _ := e.Store.ArtifactObjectKeys(ctx, doomed)
	if len(keys) != 3 {
		t.Fatalf("doomed has %d objects, want 3 (two versions)", len(keys))
	}
	bucket := func(id string) string { b, _ := e.Assets.ArtifactBucket(id); return b }
	// A stray object no version records, as a failed cleanup might leave.
	if err := e.Assets.PutObject(ctx, bucket(stuck), "v9/stray", "text/plain", []byte("x")); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{doomed, kept, stuck} {
		a.Do("DELETE", "/api/v1/artifacts/"+id, nil).Expect(t, http.StatusAccepted)
	}
	a.Do("POST", "/api/v1/artifacts/"+kept+"/restore", nil).Expect(t, http.StatusOK)

	var logs bytes.Buffer
	srv := &Server{Store: e.Store, Assets: e.Assets, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	start := time.Now()
	rows := func(id string) int {
		var n int
		e.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM artifacts WHERE id = $1) + (SELECT count(*) FROM artifact_versions WHERE artifact_id = $1)
			+ (SELECT count(*) FROM artifact_files WHERE artifact_id = $1) + (SELECT count(*) FROM artifact_grants WHERE artifact_id = $1)`, id).Scan(&n)
		return n
	}
	objects := func(id string) int {
		n := 0
		for _, k := range keys {
			if _, _, err := e.Provider.Get(ctx, bucket(id), k); err == nil {
				n++
			}
		}
		return n
	}
	bucketGone := func(id string) bool {
		err := e.Provider.Put(ctx, bucket(id), "probe", strings.NewReader("p"), pstore.ObjectInfo{ContentType: "text/plain"})
		if err == nil {
			_ = e.Provider.Delete(ctx, bucket(id), "probe")
		}
		return errors.Is(err, pstore.ErrNoBucket)
	}
	before := rows(doomed)

	// Now, and 13 days on: nothing is removed.
	srv.DeleteArtifacts(ctx, start)
	srv.DeleteArtifacts(ctx, start.Add(13*24*time.Hour))
	if rows(doomed) != before || objects(doomed) != 3 || bucketGone(doomed) {
		t.Fatalf("early pass: rows %d of %d, objects %d", rows(doomed), before, objects(doomed))
	}
	// Due: past the default 14 days, it can no longer be restored once
	// begun, and it is gone: objects, bucket, rows (and grants).
	srv.DeleteArtifacts(ctx, start.Add(api.DefaultRoomDeleteAfter+time.Minute))
	if rows(doomed) != 0 || objects(doomed) != 0 || !bucketGone(doomed) {
		t.Fatalf("after due pass: rows %d, objects %d, bucket gone %v; log %s", rows(doomed), objects(doomed), bucketGone(doomed), logs.String())
	}
	a.Do("POST", "/api/v1/artifacts/"+doomed+"/restore", nil).Expect(t, http.StatusNotFound)
	var audit string
	if err := e.Pool.QueryRow(ctx, `SELECT target FROM audit_log WHERE member_id = $1 AND action = 'artifact.deleted' AND key_label = 'deletion'`, alex.ID).Scan(&audit); err != nil ||
		!strings.Contains(audit, doomed) {
		t.Fatalf("audit %q %v", audit, err)
	}
	// The restored one is untouched.
	if rows(kept) == 0 || bucketGone(kept) {
		t.Fatal("restored artifact removed")
	}
	a.Do("GET", "/api/v1/artifacts/"+kept, nil).Expect(t, http.StatusOK)

	// The stuck one: its recorded objects are gone, the bucket isn't, the
	// rows stay, and the log says why. It can't be restored meanwhile.
	if !strings.Contains(logs.String(), "its bucket still holds objects no version records") || !strings.Contains(logs.String(), stuck) {
		t.Fatalf("log %s", logs.String())
	}
	if rows(stuck) == 0 || bucketGone(stuck) {
		t.Fatal("stuck artifact's rows or bucket removed")
	}
	a.Do("POST", "/api/v1/artifacts/"+stuck+"/restore", nil).Expect(t, http.StatusNotFound)
	// Once the stray object is removed by hand, the next pass finishes it.
	if err := e.Assets.DeleteObject(ctx, bucket(stuck), "v9/stray"); err != nil {
		t.Fatal(err)
	}
	srv.DeleteArtifacts(ctx, time.Now())
	if rows(stuck) != 0 || !bucketGone(stuck) {
		t.Fatalf("stuck after cleanup: rows %d", rows(stuck))
	}
	// Running again changes nothing.
	srv.DeleteArtifacts(ctx, start.Add(30*24*time.Hour))
	if rows(kept) == 0 {
		t.Fatal("a later pass removed the restored artifact")
	}
}
