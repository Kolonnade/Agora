package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
	pstore "github.com/Kolonnade/Poikile/store"
	"github.com/Kolonnade/Poikile/store/memory"
)

// A client can begin a request and send its body later. By then its key can be
// revoked, or the person be out of the room: what counts is how it is when the
// whole request is there.
func TestAccessThatEndsDuringARequest(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{Transcriber: &fakeEarshot{}})
	alex, blake := e.Member("alex"), e.Member("blake")
	a, b := e.As(alex), e.As(blake)
	room := e.Room(alex, "Plans", blake)
	messages := "/api/v1/rooms/" + room.Slug + "/messages"
	big := strings.Repeat("x", api.MaxJSON+100)
	revoked := func() (*tu.Client, func()) {
		id, secret := e.Key(blake, api.KeyRequest{Label: "held" + store.NewUUID()[:8], Scopes: []string{"rooms:read", "messages:write", "assets:write", "assets:read", "artifacts:write", "artifacts:read", "agents:avatar", "prefs:write"}})
		return e.Bearer(secret), func() { b.Do("DELETE", "/api/v1/keys/"+id, nil) }
	}
	check := func(what string, w *httptest.ResponseRecorder, want int) {
		t.Helper()
		if w.Code != want {
			t.Errorf("%s: %d %.200s, want %d", what, w.Code, w.Body, want)
		}
	}
	ready := func(id string) bool { return a.Do("GET", "/api/v1/assets/"+id, nil).Status == http.StatusOK }

	// With a key that is revoked meanwhile.
	k, revoke := revoked()
	k.Post(room.Slug, "before")
	finish := k.Hold("POST", messages, "application/json", `{"body": `)
	revoke()
	check("a message", finish(`"after"}`), http.StatusUnauthorized)

	k, revoke = revoked()
	finish = k.Hold("POST", "/api/v1/artifacts", "application/json", `{"title": "T", "files": [{"path": "index.html", "content": "`+big)
	revoke()
	check("an artifact", finish(`"}]}`), http.StatusUnauthorized)
	if r := b.Do("GET", "/api/v1/artifacts", nil).Expect(t, http.StatusOK); strings.Contains(string(r.Body), `"title":"T"`) {
		t.Error("it was published")
	}

	k, revoke = revoked()
	id := k.StartUpload(room.Slug, "a.txt", "text/plain", int64(len(big)+1))
	finish = k.Hold("PUT", "/api/v1/assets/"+id+"/content", "text/plain", big)
	revoke()
	check("a file", finish("x"), http.StatusUnauthorized)
	if ready(id) {
		t.Error("the file is there")
	}

	k, revoke = revoked()
	b.Do("POST", "/api/v1/agents", map[string]any{"name": "Robo", "handle": "robo", "runtime": "claude"}).Expect(t, http.StatusCreated)
	finish = k.Hold("PUT", "/api/v1/agents/robo/avatar", "image/png", big)
	revoke()
	check("an avatar", finish("x"), http.StatusUnauthorized)

	k, revoke = revoked()
	finish = k.Hold("POST", "/api/v1/rooms/"+room.Slug+"/hear", "audio/wav", big)
	revoke()
	check("speech", finish("x"), http.StatusUnauthorized)

	// With a key that may do less by then.
	k, _ = revoked()
	id = k.StartUpload(room.Slug, "a.txt", "text/plain", int64(len(big)+1))
	finish = k.Hold("PUT", "/api/v1/assets/"+id+"/content", "text/plain", big)
	if _, err := e.Pool.Exec(context.Background(), `UPDATE api_keys SET scopes = '{rooms:read}' WHERE member_id = $1`, blake.ID); err != nil {
		t.Fatal(err)
	}
	check("a file with fewer rights", finish("x"), http.StatusUnauthorized)

	// Someone who still may is not refused.
	k, _ = revoked()
	check("a held message", k.Hold("POST", messages, "application/json", `{"body": `)(`"slow"}`), http.StatusCreated)
	id = k.StartUpload(room.Slug, "a.txt", "text/plain", int64(len(big)+1))
	check("a held file", k.Hold("PUT", "/api/v1/assets/"+id+"/content", "text/plain", big)("x"), http.StatusOK)
	if !ready(id) {
		t.Error("the file is missing")
	}

	// An editor who isn't one any more.
	art := createArtifact(t, a, "Plan", textFile("index.html", "one")).Artifact
	share := "/api/v1/artifacts/" + art.ID + "/access"
	a.Do("POST", share, map[string]any{"member": "blake", "role": "editor"}).Expect(t, http.StatusOK)
	finish = b.Hold("POST", "/api/v1/artifacts/"+art.ID+"/versions", "application/json", `{"base_version": 1, "files": [{"path": "index.html", "content": "`+big)
	a.Do("POST", share, map[string]any{"member": "blake", "role": "viewer"}).Expect(t, http.StatusOK)
	check("a version", finish(`"}]}`), http.StatusForbidden)

	// Someone who isn't in the room any more, with a session.
	id = b.StartUpload(room.Slug, "b.txt", "text/plain", int64(len(big)+1))
	file := b.Hold("PUT", "/api/v1/assets/"+id+"/content", "text/plain", big)
	message := b.Hold("POST", messages, "application/json", `{"body": `)
	a.Do("DELETE", "/api/v1/rooms/"+room.Slug+"/members/"+blake.ID, nil)
	check("a message from outside", message(`"after"}`), http.StatusNotFound)
	check("a file from outside", file("x"), http.StatusNotFound)
	if ready(id) {
		t.Error("the file from outside is there")
	}

	var out struct {
		Messages []store.Message `json:"messages"`
	}
	if err := json.Unmarshal(a.Do("GET", messages, nil).Expect(t, http.StatusOK).Body, &out); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(out.Messages, func(m store.Message) bool { return m.Body == "after" }) || len(out.Messages) < 2 {
		t.Errorf("%+v", out.Messages)
	}
}

// A runner that waits for work gets none when its key is revoked meanwhile, and
// what it had can't be used any more.
func TestRunnerKeyRevokedWhileWaiting(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	a := e.As(alex)
	room := e.Room(alex, "Core")
	createAgent(t, a, map[string]any{"handle": "elliot", "runtime": "claude"})
	a.Do("POST", "/api/v1/rooms/"+room.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	id, secret := e.Key(alex, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(secret)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}}).Expect(t, http.StatusOK)

	a.Post(room.Slug, "@elliot one")
	var c pipeClaim
	runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c)
	run := e.Bearer(c.Run.Token)
	run.Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK)
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	a.Post(room.Slug, "@elliot two")
	runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c)
	run = e.Bearer(c.Run.Token)

	done := make(chan *tu.Resp, 1)
	go func() { done <- runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 20}) }()
	time.Sleep(300 * time.Millisecond) // it waits: the agent has a run
	a.Do("DELETE", "/api/v1/keys/"+id, nil)
	run.Do("GET", "/api/v1/me", nil).Expect(t, http.StatusUnauthorized)
	createAgent(t, a, map[string]any{"handle": "quinn", "runtime": "claude"})
	a.Do("POST", "/api/v1/rooms/"+room.Slug+"/members", map[string]string{"member": "quinn"}).Expect(t, http.StatusOK)
	a.Post(room.Slug, "@quinn three")
	select {
	case r := <-done:
		if r.Status != http.StatusUnauthorized {
			t.Errorf("the waiting claim: %d %.300s", r.Status, r.Body)
		}
	case <-time.After(15 * time.Second):
		t.Error("the claim still waits")
	}
}

// An upload that is refused or fails leaves alone what another upload of the
// same file has finished.
func TestLateUploadKeepsTheFile(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	a := e.As(alex)
	room := e.Room(alex, "Plans")
	big := strings.Repeat("x", api.MaxJSON+100)
	kid, secret := e.Key(alex, api.KeyRequest{Label: "late", Scopes: []string{"rooms:read", "assets:write", "assets:read"}})
	k := e.Bearer(secret)
	id := a.StartUpload(room.Slug, "a.txt", "text/plain", int64(len(big)+1))
	path := "/api/v1/assets/" + id + "/content"
	revoked, late, short := k.Hold("PUT", path, "text/plain", big), a.Hold("PUT", path, "text/plain", big), a.Hold("PUT", path, "text/plain", big)
	// Another name is no reason to refuse it.
	first := a.Hold("PUT", path, "text/plain", big)
	a.Do("PATCH", "/api/v1/me", map[string]any{"name": "Alexandra"}).Expect(t, http.StatusOK)
	if w := first("1"); w.Code != http.StatusOK {
		t.Fatalf("the first: %d %s", w.Code, w.Body)
	}
	a.Do("DELETE", "/api/v1/keys/"+kid, nil)
	for _, x := range []struct {
		w    *httptest.ResponseRecorder
		want int
	}{{revoked("2"), http.StatusUnauthorized}, {late("3"), http.StatusConflict}, {short(""), http.StatusBadRequest}} {
		if x.w.Code != x.want {
			t.Errorf("%d %s, want %d", x.w.Code, x.w.Body, x.want)
		}
	}
	if r := a.Do("GET", path, nil); r.Status != http.StatusOK || string(r.Body) != big+"1" {
		t.Errorf("the file: %d, %d bytes", r.Status, len(r.Body))
	}
}

// An inbox that waits for news has none for a key that is revoked meanwhile.
func TestInboxKeyRevokedWhileWaiting(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	room := e.Room(alex, "Plans", blake)
	id, secret := e.AgentKey(blake, "fizz")
	done := make(chan *tu.Resp, 1)
	go func() { done <- e.Bearer(secret).Do("GET", "/api/v1/inbox?wait=3", nil) }()
	time.Sleep(300 * time.Millisecond)
	e.As(blake).Do("DELETE", "/api/v1/keys/"+id, nil)
	e.As(alex).Post(room.Slug, "@blake/fizz @blake secret")
	if r := <-done; r.Status != http.StatusUnauthorized {
		t.Errorf("%d %.300s", r.Status, r.Body)
	}
}

// slowPut waits before it stores the first object.
type slowPut struct {
	pstore.Provider
	waited      atomic.Bool
	began, goOn chan struct{}
}

func (p *slowPut) Put(ctx context.Context, bkt, key string, r io.Reader, info pstore.ObjectInfo) error {
	if p.waited.CompareAndSwap(false, true) {
		close(p.began)
		<-p.goOn
	}
	return p.Provider.Put(ctx, bkt, key, r, info)
}

// Two uploads of a file don't store or remove its content at the same time.
func TestUploadsOfOneFileTakeTurns(t *testing.T) {
	slow := &slowPut{Provider: memory.New(), began: make(chan struct{}), goOn: make(chan struct{})}
	e := tu.NewEnv(t, tu.Options{Provider: slow})
	alex := e.Member("alex")
	a := e.As(alex)
	room := e.Room(alex, "Plans")
	id := a.StartUpload(room.Slug, "a.txt", "text/plain", 3)
	path := "/api/v1/assets/" + id + "/content"
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- a.Hold("PUT", path, "text/plain", "one")("") }()
	<-slow.began
	if w := a.Hold("PUT", path, "text/plain", "two")(""); w.Code != http.StatusConflict {
		t.Errorf("the second: %d %s", w.Code, w.Body)
	}
	if w := a.Hold("PUT", path, "text/plain", "x")(""); w.Code != http.StatusBadRequest {
		t.Errorf("one that fails: %d %s", w.Code, w.Body)
	}
	close(slow.goOn)
	if w := <-done; w.Code != http.StatusOK {
		t.Errorf("the first: %d %s", w.Code, w.Body)
	}
	if r := a.Do("GET", path, nil); string(r.Body) != "one" {
		t.Errorf("%d %q", r.Status, r.Body)
	}
}

// While the database can't be reached a key is neither good nor bad: a runner
// that was told 401 would stop.
func TestDatabaseFaultIsNoRefusal(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	_, secret := e.Key(e.Member("alex"), api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(secret)
	done := make(chan *tu.Resp, 1)
	go func() { done <- runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 1}) }()
	time.Sleep(300 * time.Millisecond)
	rename := func(from, to string) {
		if _, err := e.Pool.Exec(context.Background(), `ALTER TABLE `+from+` RENAME TO `+to); err != nil {
			t.Fatal(err)
		}
	}
	rename("api_keys", "api_keys_away")
	t.Cleanup(func() {
		_, _ = e.Pool.Exec(context.Background(), `ALTER TABLE IF EXISTS api_keys_away RENAME TO api_keys`)
	})
	waiting, fresh := <-done, runner.Do("GET", "/api/v1/me", nil)
	rename("api_keys_away", "api_keys")
	if waiting.Status != http.StatusServiceUnavailable || fresh.Status != http.StatusServiceUnavailable {
		t.Errorf("waiting %d %s, new %d %s", waiting.Status, waiting.Body, fresh.Status, fresh.Body)
	}
	runner.Do("GET", "/api/v1/me", nil).Expect(t, http.StatusOK)
}
