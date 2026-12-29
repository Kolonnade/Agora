package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/coder/websocket"

	pstore "github.com/Kolonnade/Poikile/store"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/keys"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

func rawS3(t *testing.T) *awss3.Client {
	return awss3.New(awss3.Options{
		Region:       "us-east-1",
		Credentials:  credentials.NewStaticCredentialsProvider(envOr("AGORA_TEST_S3_ACCESS_KEY", "agoradev"), envOr("AGORA_TEST_S3_SECRET_KEY", "agoradev-local-only-secret"), ""),
		BaseEndpoint: aws.String(envOr("AGORA_TEST_S3_ENDPOINT", "http://127.0.0.1:9000")),
		UsePathStyle: true,
	})
}

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func bucketExists(t *testing.T, c *awss3.Client, name string) bool {
	t.Helper()
	_, err := c.HeadBucket(context.Background(), &awss3.HeadBucketInput{Bucket: aws.String(name)})
	return err == nil
}

// TestRoomDeletionMinIO deletes a room with files end to end against MinIO:
// the API marks it deleting, the server's deletion pass removes every object
// (versions included), the bucket and the rows, and room.deleted survives.
func TestRoomDeletionMinIO(t *testing.T) {
	prov := tu.MinIO(t)
	e := tu.NewEnv(t, tu.Options{Provider: prov})
	ctx := context.Background()
	s3c := rawS3(t)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.TeamRoom(alex, "Doomed", blake)
	keep := e.Room(alex, "Keep")
	full, err := e.Store.RoomFor(ctx, rm.ID, alex.ID)
	if err != nil {
		t.Fatal(err)
	}
	bkt := full.Bucket
	if !strings.HasPrefix(bkt, tu.BucketPrefix) || !bucketExists(t, s3c, bkt) {
		t.Fatalf("bucket %q not created in MinIO", bkt)
	}
	keepRoom, _ := e.Store.RoomFor(ctx, keep.ID, alex.ID)
	t.Cleanup(func() {
		// Best effort: leave MinIO as we found it.
		svc := e.Assets
		as, _ := e.Store.AllAssets(ctx, keep.ID)
		for _, a := range as {
			_ = svc.Delete(ctx, keepRoom.Bucket, a)
		}
		_ = svc.DeleteBucket(ctx, keepRoom.Bucket)
		_ = svc.DeleteBucket(ctx, bkt)
	})

	a, b := e.As(alex), e.As(blake)
	txt := a.Upload(rm.Slug, "notes.md", "text/markdown", []byte("# notes"))
	img := b.Upload(rm.Slug, "photo.png", "image/png", tu.PNG(t, 800, 600))
	if img.Kind != "image" || len(img.Variants) < 2 {
		t.Fatalf("image %+v", img)
	}
	// Overwrite-free versioning: delete then re-upload creates versions too.
	tmp := a.Upload(rm.Slug, "tmp.txt", "text/plain", []byte("temporary"))
	a.Do("DELETE", "/api/v1/assets/"+tmp.ID, nil).Expect(t, http.StatusNoContent)
	kept := a.Upload(keep.Slug, "keep.txt", "text/plain", []byte("keep me"))
	a.StartUpload(rm.Slug, "pending.txt", "text/plain", 4) // never finished

	// Downloads work through MinIO.
	r := a.Do("GET", "/api/v1/assets/"+img.ID+"/content/thumb", nil).Expect(t, http.StatusOK)
	if r.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("thumb type %q", r.Header.Get("Content-Type"))
	}
	root := a.Post(rm.Slug, "@blake look", map[string]any{"attachments": []string{txt.ID}})
	b.Post(rm.Slug, "reply", map[string]any{"thread_id": root.ID})
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "t", "assignee": "blake"}).Expect(t, http.StatusCreated)
	a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/invites", nil).Expect(t, http.StatusCreated)

	// At once (?now=1); TestRoomDeletionMemory goes through the grace period.
	a.Do("DELETE", "/api/v1/rooms/"+rm.Slug+"?confirm="+rm.Slug+"&now=1", nil).Expect(t, http.StatusAccepted)
	// Hidden at once, before the storage is gone.
	a.Do("GET", "/api/v1/rooms/"+rm.Slug, nil).Expect(t, http.StatusNotFound)
	a.Do("GET", "/api/v1/assets/"+txt.ID+"/content", nil).Expect(t, http.StatusNotFound)
	if got := b.Inbox(); len(got) != 0 {
		t.Fatalf("inbox still shows deleting room: %+v", got)
	}

	// Simulate a pass that died part way: one object already gone.
	if err := prov.Delete(ctx, bkt, txt.ID); err != nil {
		t.Fatal(err)
	}
	srv := &Server{Store: e.Store, Assets: e.Assets, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv.DeleteRooms(ctx)

	if bucketExists(t, s3c, bkt) {
		t.Fatalf("bucket %s still exists", bkt)
	}
	for _, key := range []string{txt.ID, img.ID, img.ID + "/thumb", img.ID + "/display"} {
		if _, _, err := prov.Get(ctx, bkt, key); !errors.Is(err, pstore.ErrNotFound) {
			t.Errorf("object %s: %v", key, err)
		}
	}
	var n int
	for _, q := range []string{
		`SELECT count(*) FROM rooms WHERE id = $1`,
		`SELECT count(*) FROM room_members WHERE room_id = $1`,
		`SELECT count(*) FROM messages WHERE room_id = $1`,
		`SELECT count(*) FROM tasks WHERE room_id = $1`,
		`SELECT count(*) FROM assets WHERE room_id = $1`,
		`SELECT count(*) FROM inbox WHERE room_id = $1`,
		`SELECT count(*) FROM invites WHERE room_id = $1`,
		`SELECT count(*) FROM events WHERE room_id = $1 AND type <> 'room.deleted'`,
	} {
		if err := e.Pool.QueryRow(ctx, q, rm.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s: %d rows left", q, n)
		}
	}
	var evType string
	if err := e.Pool.QueryRow(ctx, `SELECT type FROM events WHERE room_id = $1`, rm.ID).Scan(&evType); err != nil || evType != "room.deleted" {
		t.Fatalf("room.deleted event: %q %v", evType, err)
	}
	// The other room is untouched.
	if r := a.Do("GET", "/api/v1/assets/"+kept.ID+"/content", nil).Expect(t, http.StatusOK); string(r.Body) != "keep me" {
		t.Fatal("other room's file changed")
	}
	// Idempotent: another pass with nothing to do is harmless.
	srv.DeleteRooms(ctx)
	if rooms, _ := e.Store.RoomsDeleting(ctx); len(rooms) != 0 {
		t.Fatalf("rooms still deleting: %+v", rooms)
	}
}

// TestRoomDeletionMemory runs the same pass against Poikile's memory store,
// so it is covered even without MinIO.
func TestRoomDeletionMemory(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	alex := e.Member("alex")
	rm := e.Room(alex, "Doomed")
	full, _ := e.Store.RoomFor(ctx, rm.ID, alex.ID)
	a := e.As(alex)
	img := a.Upload(rm.Slug, "p.png", "image/png", tu.PNG(t, 64, 64))
	a.Post(rm.Slug, "hi")
	a.Do("DELETE", "/api/v1/rooms/"+rm.Slug+"?confirm="+rm.Slug, nil).Expect(t, http.StatusAccepted)
	srv := &Server{Store: e.Store, Assets: e.Assets, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv.BeginDueDeletions(ctx, time.Now().Add(api.DefaultRoomDeleteAfter+time.Minute))
	srv.DeleteRooms(ctx)
	if _, _, err := e.Provider.Get(ctx, full.Bucket, img.ID); err == nil {
		t.Fatal("object kept")
	}
	// The memory provider refuses to put into a deleted bucket.
	if err := e.Provider.Put(ctx, full.Bucket, store.NewUUID(), strings.NewReader("x"), pstore.ObjectInfo{}); !errors.Is(err, pstore.ErrNoBucket) {
		t.Fatalf("bucket not deleted: %v", err)
	}
	if rooms, _ := e.Store.RoomsDeleting(ctx); len(rooms) != 0 {
		t.Fatalf("still deleting %+v", rooms)
	}
}

// TestRecheckClosesStream uses the server's own recheck: a revoked key's
// stream and a disabled member's browser stream are closed.
func TestRecheckClosesStream(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{RecheckEvery: 100 * time.Millisecond})
	srv := &Server{Store: e.Store}
	e.Hub.Recheck = srv.recheck
	admin := e.Member("admin")
	alex := e.Member("alex")
	e.Room(alex, "General")
	keyID, secret := e.AgentKey(alex, "fizz")
	_, other := e.AgentKey(alex, "other")

	dial := func(c *tu.Client) *websocket.Conn {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.URL, "http")+"/api/v1/stream", &websocket.DialOptions{HTTPHeader: c.Header()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ws.CloseNow() })
		return ws
	}
	// closed waits for the server to close ws, reading through any frames.
	closed := func(ws *websocket.Conn, within time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), within)
		defer cancel()
		for {
			if _, _, err := ws.Read(ctx); err != nil {
				return err
			}
		}
	}
	revoked, kept, sess := dial(e.Bearer(secret)), dial(e.Bearer(other)), dial(e.As(alex))
	// A hosted agent's key belongs to the agent, not to its owner.
	var made struct {
		Agent store.Agent `json:"agent"`
	}
	e.As(alex).Do("POST", "/api/v1/agents", map[string]any{"handle": "helper", "runtime": "claude"}).Expect(t, http.StatusCreated).JSON(t, &made)
	am, err := e.Store.MemberByID(context.Background(), made.Agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, agentSecret := e.AgentKey(am, "run")
	agent := dial(e.Bearer(agentSecret))
	e.As(alex).Do("DELETE", "/api/v1/keys/"+keyID, nil).Expect(t, http.StatusNoContent)
	if err := closed(revoked, 3*time.Second); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("revoked key stream: %v", err)
	}
	// The other key and the session are still connected: a short read times
	// out (which closes our side) rather than seeing a server close.
	if err := closed(kept, 400*time.Millisecond); websocket.CloseStatus(err) != -1 {
		t.Fatalf("live key stream closed: %v", err)
	}
	// Disabling the member closes the browser stream too.
	e.As(admin).Do("POST", "/api/v1/admin/members/"+alex.ID+"/status", map[string]string{"status": "disabled"}).Expect(t, http.StatusNoContent)
	if err := closed(sess, 3*time.Second); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("disabled member stream: %v", err)
	}
	// And their agents' streams (0227).
	if err := closed(agent, 3*time.Second); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("the disabled member's agent's stream: %v", err)
	}
}

// A run's token ends with the key of the runner that got the run, for a stream
// that is open too.
func TestRecheckRunToken(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	srv := &Server{Store: e.Store}
	ctx := context.Background()
	alex := e.Member("alex")
	a := e.As(alex)
	room := e.Room(alex, "Core")
	a.Do("POST", "/api/v1/agents", map[string]any{"handle": "elliot", "runtime": "claude"}).Expect(t, http.StatusCreated)
	a.Do("POST", "/api/v1/rooms/"+room.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	id, secret := e.Key(alex, api.KeyRequest{Label: "mac", Preset: "runner"})
	a.Post(room.Slug, "@elliot hello")
	var c struct {
		Run struct {
			Token string `json:"token"`
		} `json:"run"`
	}
	e.Bearer(secret).Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c)
	p, err := e.Store.Authenticate(ctx, keys.Hash(c.Run.Token))
	if err != nil {
		t.Fatal(err)
	}
	if !srv.recheck(ctx, p) {
		t.Error("a running run's token is refused")
	}
	a.Do("DELETE", "/api/v1/keys/"+id, nil).Expect(t, http.StatusNoContent)
	if srv.recheck(ctx, p) {
		t.Error("the token outlives the runner's key")
	}
}

// The sweep of unfinished uploads leaves one that finishes just then.
func TestSweepPendingKeepsFinished(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	srv := &Server{Store: e.Store, Assets: e.Assets}
	ctx := context.Background()
	alex := e.Member("alex")
	a := e.As(alex)
	room := e.Room(alex, "Core")
	id := a.StartUpload(room.Slug, "a.txt", "text/plain", 3)
	if _, err := e.Pool.Exec(ctx, `UPDATE assets SET created_at = now() - interval '2 days' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	// It finishes while the sweep is at it: the sweep waits for this row.
	tx, err := e.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE assets SET status = 'ready' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { srv.sweepPending(ctx); close(done) }()
	time.Sleep(300 * time.Millisecond)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	<-done
	if as, err := e.Store.Asset(ctx, id); err != nil || as.Status != "ready" {
		t.Errorf("%+v %v", as, err)
	}
	// One that didn't finish goes.
	id = a.StartUpload(room.Slug, "b.txt", "text/plain", 3)
	if _, err := e.Pool.Exec(ctx, `UPDATE assets SET created_at = now() - interval '2 days' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	srv.sweepPending(ctx)
	if _, err := e.Store.Asset(ctx, id); err != store.ErrNotFound {
		t.Errorf("%v", err)
	}
}
