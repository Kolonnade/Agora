package api_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Poikile/bucket"
	pstore "github.com/Kolonnade/Poikile/store"
	"github.com/Kolonnade/Poikile/store/memory"
	"github.com/Kolonnade/Poikile/upload"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// recorder wraps a provider and records bucket creation, optionally failing it.
type recorder struct {
	*memory.Provider
	ensured []string
	fail    bool
}

func (r *recorder) EnsureBucket(ctx context.Context, name string, t bucket.Template) error {
	r.ensured = append(r.ensured, name)
	if r.fail {
		return errors.New("storage down")
	}
	return r.Provider.EnsureBucket(ctx, name, t)
}

func (r *recorder) SignUpload(ctx context.Context, b, key string, lim upload.Limits) (upload.Target, error) {
	return r.Provider.SignUpload(ctx, b, key, lim)
}

var _ pstore.Provider = (*recorder)(nil)

func TestRoomCreateBucketFirst(t *testing.T) {
	rec := &recorder{Provider: memory.New()}
	e := tu.NewEnv(t, tu.Options{Provider: rec})
	alex := e.Member("alex")
	c := e.As(alex)

	rm := e.Room(alex, "Design Review!")
	if rm.Slug != "design-review" || rm.Role != "owner" || rm.OwnerID != alex.ID || rm.Name != "Design Review!" {
		t.Fatalf("room %+v", rm)
	}
	got, err := e.Store.RoomFor(context.Background(), rm.ID, alex.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.ensured) != 1 || rec.ensured[0] != got.Bucket || !strings.HasPrefix(got.Bucket, tu.BucketPrefix+"rm-"+rm.ID) {
		t.Fatalf("bucket %q, ensured %v", got.Bucket, rec.ensured)
	}
	// Slugs are unique: a second room with the same name gets a suffix.
	rm2 := e.Room(alex, "Design review")
	if rm2.Slug == rm.Slug || !strings.HasPrefix(rm2.Slug, "design-review-") {
		t.Fatalf("second slug %q", rm2.Slug)
	}
	// Names that slug to nothing still get a slug.
	rm3 := e.Room(alex, "!!!")
	if rm3.Slug == "" {
		t.Fatal("empty slug")
	}
	// Validation.
	c.Do("POST", "/api/v1/rooms", map[string]string{"name": ""}).Expect(t, http.StatusBadRequest)
	c.Do("POST", "/api/v1/rooms", map[string]string{"name": "a\nb"}).Expect(t, http.StatusBadRequest)
	c.Do("POST", "/api/v1/rooms", map[string]string{"name": strings.Repeat("x", 81)}).Expect(t, http.StatusBadRequest)
	c.Do("POST", "/api/v1/rooms", map[string]string{"name": "x", "topic": strings.Repeat("t", 301)}).Expect(t, http.StatusBadRequest)
	c.Do("POST", "/api/v1/rooms", map[string]any{"name": "x", "extra": 1}).Expect(t, http.StatusBadRequest)

	// When the bucket cannot be created, no room is created.
	rec.fail = true
	r := c.Do("POST", "/api/v1/rooms", map[string]string{"name": "Doomed"})
	if r.Status != http.StatusBadGateway || r.ErrCode() != "storage_unavailable" {
		t.Fatalf("storage failure: %d %s", r.Status, r.Body)
	}
	var n int
	_ = e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM rooms WHERE name = 'Doomed'`).Scan(&n)
	if n != 0 {
		t.Fatal("room created without its bucket")
	}

	// A key with rooms:create makes rooms its member owns.
	_, secret := e.Key(alex, api.KeyRequest{Label: "maker", Scopes: []string{"rooms:create", "rooms:read"}})
	rec.fail = false
	var out struct {
		Room store.Room `json:"room"`
	}
	e.Bearer(secret).Do("POST", "/api/v1/rooms", map[string]string{"name": "Made by key"}).Expect(t, http.StatusCreated).JSON(t, &out)
	if out.Room.OwnerID != alex.ID || out.Room.Role != "owner" {
		t.Fatalf("key-made room %+v", out.Room)
	}
}

func TestRoomListGetManageDelete(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake, casey := e.Member("alex"), e.Member("blake"), e.Member("casey")
	rm := e.Room(alex, "General", blake)
	e.Room(casey, "Private")

	var list struct {
		Rooms []store.Room `json:"rooms"`
	}
	e.As(blake).Do("GET", "/api/v1/rooms", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Rooms) != 1 || list.Rooms[0].ID != rm.ID || list.Rooms[0].Role != "member" {
		t.Fatalf("blake's rooms %+v", list.Rooms)
	}
	if strings.Contains(string(e.As(blake).Do("GET", "/api/v1/rooms", nil).Body), "bucket") {
		t.Fatal("room JSON exposes the bucket")
	}
	e.As(blake).Do("GET", "/api/v1/rooms/"+rm.Slug, nil).Expect(t, http.StatusOK)
	e.As(blake).Do("GET", "/api/v1/rooms/"+rm.ID, nil).Expect(t, http.StatusOK)
	e.As(casey).Do("GET", "/api/v1/rooms/"+rm.Slug, nil).Expect(t, http.StatusNotFound)
	e.As(casey).Do("GET", "/api/v1/rooms/does-not-exist", nil).Expect(t, http.StatusNotFound)

	// Only the owner manages.
	r := e.As(blake).Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]string{"topic": "mine now"})
	if r.Status != http.StatusForbidden || r.ErrCode() != "owner_only" {
		t.Fatalf("member patch: %d %s", r.Status, r.Body)
	}
	e.As(casey).Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]string{"topic": "x"}).Expect(t, http.StatusNotFound)
	var upd struct {
		Room store.Room `json:"room"`
	}
	e.As(alex).Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]string{"name": "  Renamed ", "topic": "New topic"}).Expect(t, http.StatusOK).JSON(t, &upd)
	if upd.Room.Name != "Renamed" || upd.Room.Topic != "New topic" || upd.Room.Slug != rm.Slug {
		t.Fatalf("updated %+v", upd.Room)
	}
	e.As(alex).Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]string{"name": ""}).Expect(t, http.StatusBadRequest)

	// Members: add by handle or email, remove; owner cannot be removed.
	e.As(blake).Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "casey"}).Expect(t, http.StatusForbidden)
	e.As(alex).Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "nobody"}).Expect(t, http.StatusNotFound)
	e.As(alex).Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "casey@example.test"}).Expect(t, http.StatusOK)
	e.As(alex).Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "@casey"}).Expect(t, http.StatusOK) // idempotent
	var members struct {
		Members []store.RoomMember `json:"members"`
	}
	e.As(casey).Do("GET", "/api/v1/rooms/"+rm.Slug+"/members", nil).Expect(t, http.StatusOK).JSON(t, &members)
	if len(members.Members) != 3 {
		t.Fatalf("members %+v", members.Members)
	}
	// Keys never see email addresses.
	_, ks := e.Key(casey, api.KeyRequest{Label: "ro", Preset: "read-only"})
	if b := e.Bearer(ks).Do("GET", "/api/v1/rooms/"+rm.Slug+"/members", nil).Expect(t, http.StatusOK).Body; strings.Contains(string(b), "@example.test") {
		t.Fatalf("key sees emails: %s", b)
	}
	e.As(blake).Do("DELETE", "/api/v1/rooms/"+rm.Slug+"/members/casey", nil).Expect(t, http.StatusForbidden)
	e.As(alex).Do("DELETE", "/api/v1/rooms/"+rm.Slug+"/members/casey", nil).Expect(t, http.StatusNoContent)
	e.As(casey).Do("GET", "/api/v1/rooms/"+rm.Slug, nil).Expect(t, http.StatusNotFound)
	e.As(alex).Do("DELETE", "/api/v1/rooms/"+rm.Slug+"/members/"+alex.ID, nil).Expect(t, http.StatusNotFound)
	e.As(alex).Do("DELETE", "/api/v1/rooms/"+rm.Slug+"/members/casey", nil).Expect(t, http.StatusNotFound)

	// Invites are session-only and owner-only.
	e.As(blake).Do("POST", "/api/v1/rooms/"+rm.Slug+"/invites", nil).Expect(t, http.StatusForbidden)
	var inv struct {
		Invite store.Invite `json:"invite"`
		URL    string       `json:"url"`
	}
	e.As(alex).Do("POST", "/api/v1/rooms/"+rm.Slug+"/invites", map[string]int{"days": 2, "max_uses": 1}).Expect(t, http.StatusCreated).JSON(t, &inv)
	if !strings.HasPrefix(inv.URL, e.URL+"/invite/") || inv.Invite.MaxUses != 1 {
		t.Fatalf("invite %+v", inv)
	}
	token := strings.TrimPrefix(inv.URL, e.URL+"/invite/")
	ctx := context.Background()
	if id, _, err := e.Store.InviteRoom(ctx, api.InviteHash(token)); err != nil || id != rm.ID {
		t.Fatalf("InviteRoom %q %v", id, err)
	}
	if got, err := e.Store.AcceptInvite(ctx, api.InviteHash(token), casey.ID); err != nil || got != rm.ID {
		t.Fatalf("AcceptInvite: %q %v", got, err)
	}
	e.As(casey).Do("GET", "/api/v1/rooms/"+rm.Slug, nil).Expect(t, http.StatusOK)
	// Used up: a new person cannot use it; the one who used it still passes.
	dana := e.Member("dana")
	if _, err := e.Store.AcceptInvite(ctx, api.InviteHash(token), dana.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second use: %v", err)
	}
	if _, err := e.Store.AcceptInvite(ctx, api.InviteHash(token), casey.ID); err != nil {
		t.Fatalf("member re-using invite: %v", err)
	}
	if _, err := e.Store.AcceptInvite(ctx, api.InviteHash("bogus"), dana.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("bogus invite: %v", err)
	}

	// Delete: owner only, needs ?confirm=slug, then the room is gone
	// everywhere (pending deletion, 0032: TestRoomDeletionScheduled).
	e.As(blake).Do("DELETE", "/api/v1/rooms/"+rm.Slug+"?confirm="+rm.Slug, nil).Expect(t, http.StatusForbidden)
	e.As(alex).Do("DELETE", "/api/v1/rooms/"+rm.Slug, nil).Expect(t, http.StatusBadRequest)
	e.As(alex).Do("DELETE", "/api/v1/rooms/"+rm.Slug+"?confirm=nope", nil).Expect(t, http.StatusBadRequest)
	e.As(alex).Do("DELETE", "/api/v1/rooms/"+rm.Slug+"?confirm="+rm.Slug, nil).Expect(t, http.StatusAccepted)
	e.As(alex).Do("GET", "/api/v1/rooms/"+rm.Slug, nil).Expect(t, http.StatusNotFound)
	e.As(blake).Do("DELETE", "/api/v1/rooms/"+rm.Slug+"?confirm="+rm.Slug, nil).Expect(t, http.StatusNotFound)
	e.As(alex).Do("DELETE", "/api/v1/rooms/"+rm.Slug+"?confirm="+rm.Slug, nil).Expect(t, http.StatusConflict)
	e.As(alex).Do("GET", "/api/v1/rooms", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Rooms) != 0 {
		t.Fatalf("deleting room still listed: %+v", list.Rooms)
	}

	// A key with rooms:delete can delete rooms its member owns.
	rm2 := e.Room(alex, "Second")
	_, del := e.Key(alex, api.KeyRequest{Label: "deleter", Scopes: []string{"rooms:read", "rooms:delete"}})
	e.Bearer(del).Do("DELETE", "/api/v1/rooms/"+rm2.Slug+"?confirm="+rm2.Slug, nil).Expect(t, http.StatusAccepted)
}

// TestCrossRoomIsolation checks that a member sees nothing of a room they do
// not belong to: every route answers 404, the same as for a missing id.
func TestCrossRoomIsolation(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, eve := e.Member("alex"), e.Member("eve")
	rm := e.TeamRoom(alex, "Secret")
	e.Room(eve, "Eves") // eve belongs to some room
	a := e.As(alex)
	root := a.Post(rm.Slug, "classified plans @eve")
	a.Post(rm.Slug, "reply", map[string]any{"thread_id": root.ID})
	asset := a.Upload(rm.Slug, "plan.txt", "text/plain", []byte("plans"))
	img := a.Upload(rm.Slug, "p.png", "image/png", tu.PNG(t, 32, 32))
	var task struct {
		Task store.Task `json:"task"`
	}
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "secret task"}).Expect(t, http.StatusCreated).JSON(t, &task)
	pending := a.StartUpload(rm.Slug, "x.txt", "text/plain", 3)

	var all []string
	for _, s := range authz.AllScopes {
		all = append(all, string(s))
	}
	_, eveKeySecret := e.Key(eve, api.KeyRequest{Label: "spy", Scopes: all})
	for name, c := range map[string]*tu.Client{"session": e.As(eve), "key": e.Bearer(eveKeySecret)} {
		t.Run(name, func(t *testing.T) {
			gets := []string{
				"/api/v1/rooms/" + rm.Slug, "/api/v1/rooms/" + rm.ID,
				"/api/v1/rooms/" + rm.Slug + "/messages", "/api/v1/rooms/" + rm.Slug + "/members",
				"/api/v1/rooms/" + rm.Slug + "/assets",
				"/api/v1/messages/" + root.ID, "/api/v1/messages/" + root.ID + "/thread",
				"/api/v1/tasks/" + task.Task.ID, "/api/v1/tasks?room=" + rm.Slug,
				"/api/v1/assets/" + asset.ID, "/api/v1/assets/" + asset.ID + "/content",
				"/api/v1/assets/" + img.ID + "/content/thumb",
				"/api/v1/search?q=classified&room=" + rm.Slug,
			}
			for _, p := range gets {
				if r := c.Do("GET", p, nil); r.Status != http.StatusNotFound {
					t.Errorf("GET %s: %d %s", p, r.Status, r.Body)
				}
			}
			writes := []struct {
				m, p string
				b    any
			}{
				{"POST", "/api/v1/rooms/" + rm.Slug + "/messages", map[string]string{"body": "hi"}},
				{"PATCH", "/api/v1/messages/" + root.ID, map[string]string{"body": "pwned"}},
				{"DELETE", "/api/v1/messages/" + root.ID, nil},
				{"POST", "/api/v1/rooms/" + rm.Slug + "/read", map[string]int{"seq": 1}},
				{"POST", "/api/v1/tasks", map[string]string{"room": rm.Slug, "title": "x"}},
				{"POST", "/api/v1/tasks/" + task.Task.ID + "/claim", nil},
				{"PATCH", "/api/v1/tasks/" + task.Task.ID, map[string]string{"status": "done"}},
				{"POST", "/api/v1/rooms/" + rm.Slug + "/assets", map[string]any{"filename": "x", "content_type": "text/plain", "size": 1}},
				{"PUT", "/api/v1/assets/" + pending + "/content", []byte("abc")},
				{"DELETE", "/api/v1/assets/" + asset.ID, nil},
				{"PATCH", "/api/v1/rooms/" + rm.Slug, map[string]string{"topic": "x"}},
				{"POST", "/api/v1/rooms/" + rm.Slug + "/members", map[string]string{"member": "eve"}},
				{"DELETE", "/api/v1/rooms/" + rm.Slug + "/members/alex", nil},
				{"DELETE", "/api/v1/rooms/" + rm.Slug + "?confirm=" + rm.Slug, nil},
			}
			for _, w := range writes {
				var r *tu.Resp
				if w.m == "PUT" {
					r = c.DoHeader(w.m, w.p, w.b, http.Header{"Content-Type": {"text/plain"}})
				} else {
					r = c.Do(w.m, w.p, w.b)
				}
				if r.Status != http.StatusNotFound {
					t.Errorf("%s %s: %d %s", w.m, w.p, r.Status, r.Body)
				}
			}
			// Lists and search without a room filter show nothing of it.
			var hits struct {
				Results []store.SearchResult `json:"results"`
			}
			c.Do("GET", "/api/v1/search?q=classified", nil).Expect(t, http.StatusOK).JSON(t, &hits)
			if len(hits.Results) != 0 {
				t.Errorf("search leaked %+v", hits.Results)
			}
			var tasks struct {
				Tasks []store.Task `json:"tasks"`
			}
			c.Do("GET", "/api/v1/tasks", nil).Expect(t, http.StatusOK).JSON(t, &tasks)
			if len(tasks.Tasks) != 0 {
				t.Errorf("tasks leaked %+v", tasks.Tasks)
			}
			// The mention of @eve in a room she is not in reached nobody.
			var inbox struct {
				Items []store.InboxItem `json:"items"`
			}
			c.Do("GET", "/api/v1/inbox", nil).Expect(t, http.StatusOK).JSON(t, &inbox)
			if len(inbox.Items) != 0 {
				t.Errorf("inbox leaked %+v", inbox.Items)
			}
		})
	}
	// Nothing changed.
	var m struct {
		Message store.Message `json:"message"`
	}
	a.Do("GET", "/api/v1/messages/"+root.ID, nil).Expect(t, http.StatusOK).JSON(t, &m)
	if m.Message.Body != "classified plans @eve" || m.Message.Deleted {
		t.Fatalf("message changed: %+v", m.Message)
	}
	b, _, err := e.Assets.Open(context.Background(), mustBucket(t, e, rm.ID, alex.ID), asset, "")
	if err != nil {
		t.Fatalf("asset gone: %v", err)
	}
	data, _ := io.ReadAll(b)
	b.Close()
	if string(data) != "plans" {
		t.Fatal("asset changed")
	}
}

func mustBucket(t *testing.T, e *tu.Env, roomID, memberID string) string {
	t.Helper()
	rm, err := e.Store.RoomFor(context.Background(), roomID, memberID)
	if err != nil {
		t.Fatal(err)
	}
	return rm.Bucket
}
