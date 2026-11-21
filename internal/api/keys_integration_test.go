package api_test

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/keys"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

func TestKeyCreateShownOnceAndMe(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	sess := e.As(alex)

	r := sess.Do("POST", "/api/v1/keys", api.KeyRequest{Label: "Fizz-Mini", Preset: "agent"}).Expect(t, http.StatusCreated)
	var out struct {
		Key    store.APIKey `json:"key"`
		Secret string       `json:"secret"`
	}
	r.JSON(t, &out)
	if !strings.HasPrefix(out.Secret, keys.Prefix) || len(out.Secret) != len(keys.Prefix)+43 {
		t.Fatalf("secret %q", out.Secret)
	}
	if out.Key.Label != "fizz-mini" {
		t.Fatalf("label not lowercased: %q", out.Key.Label)
	}
	if strings.Contains(out.Key.Hint, out.Secret[len(keys.Prefix)+4:]) {
		t.Fatalf("hint leaks the secret: %q", out.Key.Hint)
	}
	// Listing never shows the secret again.
	list := sess.Do("GET", "/api/v1/keys", nil).Expect(t, http.StatusOK)
	if strings.Contains(string(list.Body), out.Secret) || strings.Contains(string(list.Body), out.Secret[len(keys.Prefix)+4:]) {
		t.Fatal("key list shows the secret")
	}
	// Only the hash is stored.
	var stored []byte
	if err := e.Pool.QueryRow(context.Background(), `SELECT secret_hash FROM api_keys WHERE id = $1`, out.Key.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if string(stored) != string(keys.Hash(out.Secret)) {
		t.Fatal("stored hash is not SHA-256 of the secret")
	}

	var me struct {
		Member store.Member `json:"member"`
		Key    struct {
			ID      string   `json:"id"`
			Label   string   `json:"label"`
			Scopes  []string `json:"scopes"`
			RoomIDs []string `json:"room_ids"`
			Mention string   `json:"mention"`
		} `json:"key"`
	}
	e.Bearer(out.Secret).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK).JSON(t, &me)
	if me.Member.ID != alex.ID || me.Key.ID != out.Key.ID || me.Key.Label != "fizz-mini" || me.Key.Mention != "@alex/fizz-mini" {
		t.Fatalf("me = %+v", me)
	}
	want := authz.Presets["agent"]
	if len(me.Key.Scopes) != len(want) {
		t.Fatalf("scopes %v, want %v", me.Key.Scopes, want)
	}
	// last_used_at is recorded.
	var used bool
	_ = e.Pool.QueryRow(context.Background(), `SELECT last_used_at IS NOT NULL FROM api_keys WHERE id = $1`, out.Key.ID).Scan(&used)
	if !used {
		t.Fatal("last_used_at not set")
	}

	// A live label cannot be reused; invalid requests are refused.
	sess.Do("POST", "/api/v1/keys", api.KeyRequest{Label: "fizz-mini", Preset: "agent"}).Expect(t, http.StatusConflict)
	sess.Do("POST", "/api/v1/keys", api.KeyRequest{Label: "bad label", Preset: "agent"}).Expect(t, http.StatusBadRequest)
	sess.Do("POST", "/api/v1/keys", api.KeyRequest{Label: "x", Scopes: []string{"rooms:everything"}}).Expect(t, http.StatusBadRequest)
	sess.Do("POST", "/api/v1/keys", api.KeyRequest{Label: "x"}).Expect(t, http.StatusBadRequest)
	sess.Do("POST", "/api/v1/keys", api.KeyRequest{Label: "x", Preset: "god"}).Expect(t, http.StatusBadRequest)
	sess.Do("POST", "/api/v1/keys", api.KeyRequest{Label: "x", Preset: "agent", MentionPolicy: "anyone"}).Expect(t, http.StatusBadRequest)

	// Bad credentials are 401 with a WWW-Authenticate challenge.
	for _, auth := range []string{"Bearer agora_nope", "Basic abc", "Bearer " + keys.Prefix + strings.Repeat("A", 43)} {
		r := e.Anon().DoHeader("GET", "/api/v1/me", nil, http.Header{"Authorization": {auth}})
		r.Expect(t, http.StatusUnauthorized)
		if r.Header.Get("WWW-Authenticate") == "" {
			t.Errorf("%q: no WWW-Authenticate", auth)
		}
	}
	e.Anon().Do("GET", "/api/v1/me", nil).Expect(t, http.StatusUnauthorized)
}

func TestKeyScopesEnforced(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	room := e.TeamRoom(alex, "General")
	sess := e.As(alex)
	msg := sess.Post(room.Slug, "hello")
	asset := sess.Upload(room.Slug, "a.txt", "text/plain", []byte("hi"))
	var task struct {
		Task store.Task `json:"task"`
	}
	sess.Do("POST", "/api/v1/tasks", map[string]any{"room": room.Slug, "title": "t"}).Expect(t, http.StatusCreated).JSON(t, &task)

	type check struct {
		scope        authz.Scope
		method, path string
		body         any
	}
	checks := []check{
		{authz.RoomsRead, "GET", "/api/v1/rooms", nil},
		{authz.RoomsRead, "GET", "/api/v1/rooms/" + room.Slug, nil},
		{authz.RoomsRead, "GET", "/api/v1/rooms/" + room.Slug + "/messages", nil},
		{authz.RoomsRead, "GET", "/api/v1/rooms/" + room.Slug + "/members", nil},
		{authz.RoomsRead, "GET", "/api/v1/messages/" + msg.ID, nil},
		{authz.RoomsRead, "GET", "/api/v1/inbox", nil},
		{authz.RoomsRead, "GET", "/api/v1/tasks", nil},
		{authz.RoomsRead, "GET", "/api/v1/search?q=hello", nil},
		{authz.RoomsRead, "GET", "/api/v1/rooms/" + room.Slug + "/assets", nil},
		{authz.RoomsRead, "GET", "/api/v1/stream", nil},
		{authz.RoomsCreate, "POST", "/api/v1/rooms", map[string]string{"name": "Other"}},
		{authz.RoomsManage, "PATCH", "/api/v1/rooms/" + room.Slug, map[string]string{"topic": "x"}},
		{authz.RoomsManage, "POST", "/api/v1/rooms/" + room.Slug + "/members", map[string]string{"member": "nobody"}},
		{authz.RoomsDelete, "DELETE", "/api/v1/rooms/" + room.Slug + "?confirm=" + room.Slug, nil},
		{authz.MessagesWrite, "POST", "/api/v1/rooms/" + room.Slug + "/messages", map[string]string{"body": "x"}},
		{authz.MessagesWrite, "PATCH", "/api/v1/messages/" + msg.ID, map[string]string{"body": "x"}},
		{authz.MessagesWrite, "DELETE", "/api/v1/messages/" + msg.ID, nil},
		{authz.MessagesWrite, "POST", "/api/v1/inbox/1/ack", nil},
		{authz.TasksWrite, "POST", "/api/v1/tasks", map[string]string{"room": room.Slug, "title": "x"}},
		{authz.TasksWrite, "POST", "/api/v1/tasks/" + task.Task.ID + "/claim", nil},
		{authz.TasksWrite, "PATCH", "/api/v1/tasks/" + task.Task.ID, map[string]string{"status": "done"}},
		{authz.AssetsRead, "GET", "/api/v1/assets/" + asset.ID, nil},
		{authz.AssetsRead, "GET", "/api/v1/assets/" + asset.ID + "/content", nil},
		{authz.AssetsWrite, "POST", "/api/v1/rooms/" + room.Slug + "/assets", map[string]any{"filename": "x", "content_type": "text/plain", "size": 1}},
		{authz.AssetsWrite, "DELETE", "/api/v1/assets/" + asset.ID, nil},
		{authz.PrefsWrite, "PATCH", "/api/v1/me/prefs", map[string]string{"send_key": "enter"}},
	}
	// One key per scope set "every scope except s".
	for _, s := range authz.AllScopes {
		var others []string
		for _, o := range authz.AllScopes {
			if o != s {
				others = append(others, string(o))
			}
		}
		_, secret := e.Key(alex, api.KeyRequest{Label: "no-" + strings.ReplaceAll(string(s), ":", "-"), Scopes: others})
		c := e.Bearer(secret)
		for _, ck := range checks {
			if ck.scope != s {
				continue
			}
			r := c.Do(ck.method, ck.path, ck.body)
			if r.Status != http.StatusForbidden || r.ErrCode() != "missing_scope" {
				t.Errorf("%s %s without %s: %d %s", ck.method, ck.path, s, r.Status, r.Body)
				continue
			}
			var b struct {
				Error struct {
					Scope string `json:"scope"`
				} `json:"error"`
			}
			r.JSON(t, &b)
			if b.Error.Scope != string(s) {
				t.Errorf("%s %s: scope %q, want %q", ck.method, ck.path, b.Error.Scope, s)
			}
		}
	}

	// A key with only messages:write cannot create a task even with
	// tasks:write missing... and one with tasks:write but not
	// messages:write is told it needs messages:write.
	_, tw := e.Key(alex, api.KeyRequest{Label: "tasks-only", Scopes: []string{"rooms:read", "tasks:write"}})
	r := e.Bearer(tw).Do("POST", "/api/v1/tasks", map[string]string{"room": room.Slug, "title": "x"})
	if r.Status != http.StatusForbidden || r.ErrCode() != "missing_scope" || !strings.Contains(string(r.Body), "messages:write") {
		t.Fatalf("task without messages:write: %d %s", r.Status, r.Body)
	}

	// /me works with any scope.
	_, ro := e.Key(alex, api.KeyRequest{Label: "ro", Preset: "read-only"})
	e.Bearer(ro).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK)
}

func TestSessionOnlyRoutesRefuseKeys(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	room := e.Room(alex, "General")
	// Even a key with every scope.
	var all []string
	for _, s := range authz.AllScopes {
		all = append(all, string(s))
	}
	id, secret := e.Key(alex, api.KeyRequest{Label: "everything", Scopes: all})
	c := e.Bearer(secret)
	for _, rt := range api.Routes {
		if !rt.Session {
			continue
		}
		path := strings.NewReplacer("{room}", room.Slug, "{id}", id).Replace(rt.Path)
		var body any
		if rt.Method == "POST" {
			body = map[string]any{}
		}
		r := c.Do(rt.Method, path, body)
		if r.Status != http.StatusForbidden || r.ErrCode() != "session_required" {
			t.Errorf("%s %s with a key: %d %s", rt.Method, rt.Path, r.Status, r.Body)
		}
	}
	// The key still works afterwards: nothing above revoked it.
	c.Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK)
}

func TestSessionNeedsOrigin(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	c := e.As(alex)
	c.NoOrigin = true
	c.Do("GET", "/api/v1/rooms", nil).Expect(t, http.StatusOK)
	c.Do("POST", "/api/v1/rooms", map[string]string{"name": "x"}).Expect(t, http.StatusForbidden)
	c.NoOrigin = false
	c.Origin = "https://evil.example"
	c.Do("POST", "/api/v1/rooms", map[string]string{"name": "x"}).Expect(t, http.StatusForbidden)
	// A same-site Referer is accepted in place of Origin.
	c2 := e.As(alex)
	c2.NoOrigin = true
	c2.DoHeader("POST", "/api/v1/rooms", map[string]string{"name": "x"}, http.Header{"Referer": {e.URL + "/rooms"}}).Expect(t, http.StatusCreated)
}

func TestKeyRoomAllowlist(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	a := e.Room(alex, "Alpha")
	b := e.TeamRoom(alex, "Beta")
	sess := e.As(alex)
	inB := sess.Post(b.Slug, "secret beta words")
	bAsset := sess.Upload(b.Slug, "b.txt", "text/plain", []byte("beta"))
	var bTask struct {
		Task store.Task `json:"task"`
	}
	sess.Do("POST", "/api/v1/tasks", map[string]any{"room": b.Slug, "title": "beta task"}).Expect(t, http.StatusCreated).JSON(t, &bTask)

	var all []string
	for _, s := range authz.AllScopes {
		all = append(all, string(s))
	}
	// Only rooms the member belongs to may be listed.
	other := e.Member("blake")
	c := e.Room(other, "Gamma")
	sess.Do("POST", "/api/v1/keys", api.KeyRequest{Label: "x", Scopes: all, RoomIDs: []string{c.ID}}).Expect(t, http.StatusBadRequest)

	_, secret := e.Key(alex, api.KeyRequest{Label: "alpha-only", Scopes: all, RoomIDs: []string{a.ID}})
	k := e.Bearer(secret)

	var rooms struct {
		Rooms []store.Room `json:"rooms"`
	}
	k.Do("GET", "/api/v1/rooms", nil).Expect(t, http.StatusOK).JSON(t, &rooms)
	if len(rooms.Rooms) != 1 || rooms.Rooms[0].ID != a.ID {
		t.Fatalf("rooms %+v", rooms.Rooms)
	}
	k.Do("GET", "/api/v1/rooms/"+a.Slug, nil).Expect(t, http.StatusOK)
	for _, p := range []string{
		"/api/v1/rooms/" + b.Slug, "/api/v1/rooms/" + b.ID, "/api/v1/rooms/" + b.Slug + "/messages",
		"/api/v1/messages/" + inB.ID, "/api/v1/messages/" + inB.ID + "/thread",
		"/api/v1/assets/" + bAsset.ID, "/api/v1/assets/" + bAsset.ID + "/content",
		"/api/v1/tasks/" + bTask.Task.ID, "/api/v1/tasks?room=" + b.Slug, "/api/v1/search?q=beta&room=" + b.Slug,
	} {
		k.Do("GET", p, nil).Expect(t, http.StatusNotFound)
	}
	k.Do("POST", "/api/v1/rooms/"+b.Slug+"/messages", map[string]string{"body": "x"}).Expect(t, http.StatusNotFound)
	k.Do("POST", "/api/v1/tasks", map[string]string{"room": b.Slug, "title": "x"}).Expect(t, http.StatusNotFound)
	k.Do("POST", "/api/v1/tasks/"+bTask.Task.ID+"/claim", nil).Expect(t, http.StatusNotFound)
	k.Do("DELETE", "/api/v1/assets/"+bAsset.ID, nil).Expect(t, http.StatusNotFound)
	// Search and task lists without a room only cover allowed rooms.
	var hits struct {
		Results []store.SearchResult `json:"results"`
	}
	k.Do("GET", "/api/v1/search?q=beta", nil).Expect(t, http.StatusOK).JSON(t, &hits)
	if len(hits.Results) != 0 {
		t.Fatalf("search leaked %d results from another room", len(hits.Results))
	}
	var tasks struct {
		Tasks []store.Task `json:"tasks"`
	}
	k.Do("GET", "/api/v1/tasks", nil).Expect(t, http.StatusOK).JSON(t, &tasks)
	if len(tasks.Tasks) != 0 {
		t.Fatalf("tasks leaked: %+v", tasks.Tasks)
	}
	// It cannot create rooms, even with rooms:create.
	r := k.Do("POST", "/api/v1/rooms", map[string]string{"name": "New"})
	if r.Status != http.StatusForbidden {
		t.Fatalf("allowlisted key created a room: %d %s", r.Status, r.Body)
	}
}

func TestKeyExpiryRevokeAndDisable(t *testing.T) {
	ctx := context.Background()
	e := tu.NewEnv(t, tu.Options{})
	admin := e.Member("admin") // first member is the admin
	if !admin.IsAdmin {
		t.Fatal("first member is not admin")
	}
	alex := e.Member("alex")
	if alex.IsAdmin {
		t.Fatal("second member is admin")
	}

	// Expiry.
	expID, exp := e.Key(alex, api.KeyRequest{Label: "temp", Preset: "agent", ExpiresInDays: 1})
	e.Bearer(exp).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK)
	if _, err := e.Pool.Exec(ctx, `UPDATE api_keys SET expires_at = now() - interval '1 second' WHERE id = $1`, expID); err != nil {
		t.Fatal(err)
	}
	e.Bearer(exp).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusUnauthorized)
	e.As(alex).Do("POST", "/api/v1/keys", api.KeyRequest{Label: "x", Preset: "agent", ExpiresInDays: -1}).Expect(t, http.StatusBadRequest)

	// Revoke: only the owner's own keys; the label can then be reused.
	revID, rev := e.Key(alex, api.KeyRequest{Label: "fizz", Preset: "agent"})
	e.As(admin).Do("DELETE", "/api/v1/keys/"+revID, nil).Expect(t, http.StatusNotFound)
	e.Bearer(rev).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK)
	e.As(alex).Do("DELETE", "/api/v1/keys/"+revID, nil).Expect(t, http.StatusNoContent)
	e.Bearer(rev).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusUnauthorized)
	e.As(alex).Do("DELETE", "/api/v1/keys/not-a-uuid", nil).Expect(t, http.StatusNotFound)
	_, again := e.Key(alex, api.KeyRequest{Label: "fizz", Preset: "agent"})
	e.Bearer(again).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK)

	// Disable: keys and the session both stop; re-enabling revives keys
	// that were only blocked by the disable, not revoked ones.
	e.As(alex).Do("GET", "/api/v1/admin/members", nil).Expect(t, http.StatusNotFound) // not admin
	e.As(admin).Do("GET", "/api/v1/admin/members", nil).Expect(t, http.StatusOK)
	e.As(admin).Do("POST", "/api/v1/admin/members/"+admin.ID+"/status", map[string]string{"status": "disabled"}).Expect(t, http.StatusBadRequest)
	e.As(admin).Do("POST", "/api/v1/admin/members/"+alex.ID+"/status", map[string]string{"status": "disabled"}).Expect(t, http.StatusNoContent)
	e.Bearer(again).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusUnauthorized)
	e.As(alex).Do("GET", "/api/v1/rooms", nil).Expect(t, http.StatusUnauthorized)
	e.As(admin).Do("POST", "/api/v1/admin/members/"+alex.ID+"/status", map[string]string{"status": "active"}).Expect(t, http.StatusNoContent)
	e.Bearer(again).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK)
	e.Bearer(rev).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusUnauthorized)

	// Audit log records key actions for the member.
	var audit struct {
		Entries []store.AuditEntry `json:"entries"`
	}
	e.As(alex).Do("GET", "/api/v1/audit", nil).Expect(t, http.StatusOK).JSON(t, &audit)
	var revoked bool
	for _, a := range audit.Entries {
		if a.Action == "key.revoke" && a.Target == revID {
			revoked = true
		}
	}
	if !revoked {
		t.Fatalf("no key.revoke audit entry: %+v", audit.Entries)
	}
}

func TestKeyRateLimit(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{RatePerMinute: 5})
	alex := e.Member("alex")
	_, a := e.AgentKey(alex, "a")
	_, b := e.AgentKey(alex, "b")
	for i := range 5 {
		e.Bearer(a).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK)
		_ = i
	}
	r := e.Bearer(a).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusTooManyRequests)
	if ra, err := strconv.Atoi(r.Header.Get("Retry-After")); err != nil || ra <= 0 {
		t.Fatalf("Retry-After %q", r.Header.Get("Retry-After"))
	}
	if r.ErrCode() != "rate_limited" {
		t.Fatalf("code %q", r.ErrCode())
	}
	// Per key: another key of the same member is unaffected, and so is the
	// member's browser session.
	e.Bearer(b).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK)
	for range 10 {
		e.As(alex).Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK)
	}
}
