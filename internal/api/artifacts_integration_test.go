package api_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// artifactOut is a create, update or get answer.
type artifactOut struct {
	Artifact store.Artifact          `json:"artifact"`
	URL      string                  `json:"url"`
	Version  int                     `json:"version"`
	Files    []store.ArtifactFile    `json:"files"`
	Versions []store.ArtifactVersion `json:"versions"`
}

func textFile(p, content string) map[string]any { return map[string]any{"path": p, "content": content} }

func createArtifact(t *testing.T, c *tu.Client, title string, files ...map[string]any) artifactOut {
	t.Helper()
	var out artifactOut
	c.Do("POST", "/api/v1/artifacts", map[string]any{"title": title, "description": "A test page.", "files": files}).
		Expect(t, http.StatusCreated).JSON(t, &out)
	return out
}

func fileBody(t *testing.T, c *tu.Client, id, query string) *tu.Resp {
	t.Helper()
	return c.Do("GET", "/api/v1/artifacts/"+id+"/file"+query, nil)
}

var pngBytes = []byte("\x89PNG\r\n\x1a\nnot really a picture")

// TestArtifactsLifecycle publishes an artifact, updates it, and checks
// versions, carried-over files, the stale-version 409 and storage.
func TestArtifactsLifecycle(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	a := e.As(alex)

	out := createArtifact(t, a, "Launch plan",
		textFile("index.html", `<!doctype html><link rel="stylesheet" href="style.css"><h1>Plan</h1>`),
		textFile("style.css", "h1 { color: red }"),
		map[string]any{"path": "img/logo.png", "content_base64": base64.StdEncoding.EncodeToString(pngBytes)},
		map[string]any{"path": "data.bin", "content": "x", "content_type": "application/x-thing"})
	art := out.Artifact
	if art.Version != 1 || out.Version != 1 || art.Owner.ID != alex.ID || art.CreatedBy.ID != alex.ID || art.UpdatedBy.ID != alex.ID ||
		art.Title != "Launch plan" || art.Description != "A test page." || out.URL != e.URL+"/a/"+shortid.Of(art.ID) || len(shortid.Of(art.ID)) != 22 {
		t.Fatalf("created %+v url %s", out, out.URL)
	}
	types := map[string]string{}
	for _, f := range out.Files {
		types[f.Path] = f.ContentType
	}
	if len(out.Files) != 4 || types["index.html"] != "text/html; charset=utf-8" || types["style.css"] != "text/css; charset=utf-8" ||
		types["img/logo.png"] != "image/png" || types["data.bin"] != "application/x-thing" {
		t.Fatalf("files %+v", out.Files)
	}

	// Each file is an object "v1/<uuid>" in the artifact's own bucket; the
	// path never reaches storage.
	keys, err := e.Store.ArtifactObjectKeys(context.Background(), art.ID)
	if err != nil || len(keys) != 4 {
		t.Fatalf("object keys %v %v", keys, err)
	}
	bkt, _ := e.Assets.ArtifactBucket(art.ID)
	if !strings.HasPrefix(bkt, tu.BucketPrefix+"ar-") {
		t.Fatalf("bucket %q", bkt)
	}
	for _, k := range keys {
		if !regexp.MustCompile(`^v1/[0-9a-f-]{36}$`).MatchString(k) {
			t.Fatalf("object key %q", k)
		}
		body, _, err := e.Provider.Get(context.Background(), bkt, k)
		if err != nil {
			t.Fatalf("object %s: %v", k, err)
		}
		body.Close()
	}

	// Reading a file: a download, never a page on Agora's origin.
	r := fileBody(t, a, art.ID, "?path=img/logo.png").Expect(t, http.StatusOK)
	if string(r.Body) != string(pngBytes) || r.Header.Get("Content-Type") != "image/png" ||
		!strings.HasPrefix(r.Header.Get("Content-Disposition"), "attachment") || !strings.HasPrefix(r.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("file %d %v %q", r.Status, r.Header, r.Body)
	}
	if r := fileBody(t, a, art.ID, "").Expect(t, http.StatusOK); !strings.Contains(string(r.Body), "<h1>Plan</h1>") {
		t.Fatalf("index %q", r.Body)
	}
	fileBody(t, a, art.ID, "?path=nope.html").Expect(t, http.StatusNotFound)

	// A new version from the current one: style.css changes, the rest are
	// kept with their objects, and the old version stays readable.
	var up artifactOut
	a.Do("POST", "/api/v1/artifacts/"+art.ID+"/versions", map[string]any{"base_version": 1, "title": "Launch plan v2",
		"files": []any{textFile("style.css", "h1 { color: blue }")}, "remove": []string{"data.bin"}}).Expect(t, http.StatusOK).JSON(t, &up)
	if up.Artifact.Version != 2 || up.Version != 2 || up.Artifact.Title != "Launch plan v2" || up.Artifact.Description != "A test page." || len(up.Files) != 3 {
		t.Fatalf("update %+v", up)
	}
	if r := fileBody(t, a, art.ID, "?path=style.css").Expect(t, http.StatusOK); string(r.Body) != "h1 { color: blue }" {
		t.Fatalf("v2 style %q", r.Body)
	}
	if r := fileBody(t, a, art.ID, "?path=style.css&version=1").Expect(t, http.StatusOK); string(r.Body) != "h1 { color: red }" {
		t.Fatalf("v1 style %q", r.Body)
	}
	fileBody(t, a, art.ID, "?path=data.bin").Expect(t, http.StatusNotFound)
	fileBody(t, a, art.ID, "?path=data.bin&version=1").Expect(t, http.StatusOK)
	fileBody(t, a, art.ID, "?version=3").Expect(t, http.StatusNotFound)
	if keys, _ := e.Store.ArtifactObjectKeys(context.Background(), art.ID); len(keys) != 5 {
		t.Fatalf("after v2, objects %v", keys)
	}

	// A writer still on version 1 gets 409 with the current version.
	r = a.Do("POST", "/api/v1/artifacts/"+art.ID+"/versions", map[string]any{"base_version": 1, "files": []any{textFile("index.html", "late")}})
	if r.Status != http.StatusConflict || r.ErrCode() != "stale_version" || r.Map(t)["current_version"] != float64(2) {
		t.Fatalf("stale update %d %s", r.Status, r.Body)
	}

	// replace: the files sent are the whole version.
	a.Do("POST", "/api/v1/artifacts/"+art.ID+"/versions", map[string]any{"base_version": 2, "replace": true,
		"files": []any{textFile("index.html", "<p>just this</p>")}}).Expect(t, http.StatusOK).JSON(t, &up)
	if up.Version != 3 || len(up.Files) != 1 {
		t.Fatalf("replace %+v", up)
	}

	var got artifactOut
	a.Do("GET", "/api/v1/artifacts/"+art.ID+"?version=2", nil).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Artifact.Version != 3 || got.Version != 2 || len(got.Files) != 3 || len(got.Versions) != 3 || got.Versions[0].Version != 3 ||
		got.Versions[2].CreatedBy.ID != alex.ID || got.Versions[2].Files != 4 {
		t.Fatalf("get %+v", got)
	}
	var list struct {
		Artifacts []struct {
			Artifact store.Artifact `json:"artifact"`
			URL      string         `json:"url"`
		} `json:"artifacts"`
	}
	a.Do("GET", "/api/v1/artifacts", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Artifacts) != 1 || list.Artifacts[0].Artifact.ID != art.ID || list.Artifacts[0].URL != out.URL {
		t.Fatalf("list %+v", list)
	}
}

// TestArtifactUpdateRace sends two updates from the same base at once:
// exactly one wins, and the loser's files never replace the winner's.
func TestArtifactUpdateRace(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	a := e.As(alex)
	art := createArtifact(t, a, "Race", textFile("index.html", "v1")).Artifact

	var wg sync.WaitGroup
	status := make([]int, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body := strings.Repeat(string(rune('a'+i)), 1000)
			status[i] = a.Do("POST", "/api/v1/artifacts/"+art.ID+"/versions", map[string]any{"base_version": 1, "files": []any{textFile("index.html", body)}}).Status
		}()
	}
	wg.Wait()
	if !((status[0] == 200 && status[1] == 409) || (status[0] == 409 && status[1] == 200)) {
		t.Fatalf("statuses %v", status)
	}
	winner := "a"
	if status[1] == 200 {
		winner = "b"
	}
	if r := fileBody(t, a, art.ID, "").Expect(t, http.StatusOK); string(r.Body) != strings.Repeat(winner, 1000) {
		t.Fatalf("v2 index is not the winner's: %q", r.Body[:10])
	}
	// The loser's objects were cleaned up: v1 and the winner's only.
	if keys, _ := e.Store.ArtifactObjectKeys(context.Background(), art.ID); len(keys) != 2 {
		t.Fatalf("objects %v", keys)
	}
}

// TestArtifactValidation covers the bounds on paths, files and text.
func TestArtifactValidation(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{ArtifactMaxFiles: 3, ArtifactMaxBytes: 100})
	a := e.As(e.Member("alex"))
	post := func(body map[string]any) *tu.Resp { return a.Do("POST", "/api/v1/artifacts", body) }
	idx := textFile("index.html", "hi")
	for name, body := range map[string]map[string]any{
		"no title":      {"files": []any{idx}},
		"no index":      {"title": "x", "files": []any{textFile("page.html", "hi")}},
		"no files":      {"title": "x"},
		"dot dot":       {"title": "x", "files": []any{idx, textFile("../x.css", "")}},
		"absolute":      {"title": "x", "files": []any{idx, textFile("/x.css", "")}},
		"empty part":    {"title": "x", "files": []any{idx, textFile("a//x.css", "")}},
		"query":         {"title": "x", "files": []any{idx, textFile("x.css?v=1", "")}},
		"backslash":     {"title": "x", "files": []any{idx, textFile(`a\x.css`, "")}},
		"control":       {"title": "x", "files": []any{idx, textFile("a\nb.css", "")}},
		"twice":         {"title": "x", "files": []any{idx, textFile("index.html", "again")}},
		"both contents": {"title": "x", "files": []any{map[string]any{"path": "index.html", "content": "a", "content_base64": "YQ=="}}},
		"bad base64":    {"title": "x", "files": []any{map[string]any{"path": "index.html", "content_base64": "%%%"}}},
		"bad type":      {"title": "x", "files": []any{map[string]any{"path": "index.html", "content": "a", "content_type": "html"}}},
		"long title":    {"title": strings.Repeat("t", 201), "files": []any{idx}},
		"unknown field": {"title": "x", "files": []any{idx}, "owner": "someone"},
	} {
		if r := post(body); r.Status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
	if r := post(map[string]any{"title": "x", "files": []any{idx, textFile("a.css", ""), textFile("b.css", ""), textFile("c.css", "")}}); r.Status != http.StatusRequestEntityTooLarge || r.ErrCode() != "too_many_files" {
		t.Errorf("too many files: %d %s", r.Status, r.Body)
	}
	if r := post(map[string]any{"title": "x", "files": []any{textFile("index.html", strings.Repeat("x", 101))}}); r.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("too large: %d %s", r.Status, r.Body)
	}
	// Spaces and folders are fine.
	art := createArtifact(t, a, "ok", idx, textFile("css/my site.css", "")).Artifact
	// An update that leaves no index.html, or names a file that is not
	// there, is refused.
	if r := a.Do("POST", "/api/v1/artifacts/"+art.ID+"/versions", map[string]any{"base_version": 1, "remove": []string{"index.html"}}); r.Status != http.StatusBadRequest {
		t.Errorf("remove index: %d %s", r.Status, r.Body)
	}
	if r := a.Do("POST", "/api/v1/artifacts/"+art.ID+"/versions", map[string]any{"base_version": 1, "remove": []string{"nope.css"}}); r.Status != http.StatusBadRequest {
		t.Errorf("remove missing: %d %s", r.Status, r.Body)
	}
	if r := a.Do("POST", "/api/v1/artifacts/"+art.ID+"/versions", map[string]any{"files": []any{idx}}); r.Status != http.StatusBadRequest {
		t.Errorf("no base_version: %d %s", r.Status, r.Body)
	}
	if r := a.Do("POST", "/api/v1/artifacts/"+art.ID+"/versions", map[string]any{"base_version": 1}); r.Status != http.StatusBadRequest {
		t.Errorf("nothing to change: %d %s", r.Status, r.Body)
	}
	// Nothing refused was stored.
	var n int
	if err := e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM artifacts`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("artifacts %d %v", n, err)
	}
}

// TestArtifactAccess: only the owner, and agents acting for the owner,
// can see or change an artifact; the scopes gate keys.
func TestArtifactAccess(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	a, b := e.As(alex), e.As(blake)
	art := createArtifact(t, a, "Private", textFile("index.html", "secret")).Artifact

	for _, path := range []string{"/api/v1/artifacts/" + art.ID, "/api/v1/artifacts/" + art.ID + "/file", "/api/v1/artifacts/not-a-uuid"} {
		b.Do("GET", path, nil).Expect(t, http.StatusNotFound)
	}
	b.Do("POST", "/api/v1/artifacts/"+art.ID+"/versions", map[string]any{"base_version": 1, "files": []any{textFile("index.html", "mine")}}).Expect(t, http.StatusNotFound)
	var list struct {
		Artifacts []any `json:"artifacts"`
	}
	b.Do("GET", "/api/v1/artifacts", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Artifacts) != 0 {
		t.Fatalf("blake lists %v", list.Artifacts)
	}

	// Keys need the scopes; the agent preset has neither.
	_, preset := e.AgentKey(alex, "bot")
	if r := e.Bearer(preset).Do("GET", "/api/v1/artifacts", nil); r.Status != http.StatusForbidden || r.ErrCode() != "missing_scope" {
		t.Fatalf("agent preset: %d %s", r.Status, r.Body)
	}
	_, ro := e.Key(alex, api.KeyRequest{Label: "ro", Scopes: []string{"artifacts:read"}})
	e.Bearer(ro).Do("GET", "/api/v1/artifacts/"+art.ID, nil).Expect(t, http.StatusOK)
	if r := e.Bearer(ro).Do("POST", "/api/v1/artifacts", map[string]any{"title": "x", "files": []any{textFile("index.html", "x")}}); r.ErrCode() != "missing_scope" {
		t.Fatalf("read-only key creates: %d %s", r.Status, r.Body)
	}
	_, rw := e.Key(alex, api.KeyRequest{Label: "rw", Scopes: []string{"artifacts:read", "artifacts:write"}})
	byKey := createArtifact(t, e.Bearer(rw), "By key", textFile("index.html", "k"))
	if byKey.Artifact.Owner.ID != alex.ID {
		t.Fatalf("key's artifact owner %+v", byKey.Artifact.Owner)
	}
	// A key limited to rooms reaches no artifacts.
	rm := e.Room(alex, "Studio")
	_, roomKey := e.Key(alex, api.KeyRequest{Label: "room", Scopes: []string{"artifacts:read", "artifacts:write"}, RoomIDs: []string{rm.ID}})
	e.Bearer(roomKey).Do("GET", "/api/v1/artifacts/"+art.ID, nil).Expect(t, http.StatusNotFound)
	e.Bearer(roomKey).Do("GET", "/api/v1/artifacts", nil).Expect(t, http.StatusForbidden)
	e.Bearer(roomKey).Do("POST", "/api/v1/artifacts", map[string]any{"title": "x", "files": []any{textFile("index.html", "x")}}).Expect(t, http.StatusForbidden)

	// A hosted agent's artifact belongs to its owner, and it sees and
	// updates its owner's artifacts (the default agent scopes include
	// artifacts); another person's agent sees none of them.
	tok := hostedRunToken(t, e, alex, rm, "elliot")
	ag := e.Bearer(tok)
	made := createArtifact(t, ag, "By Elliot", textFile("index.html", "e"))
	if made.Artifact.Owner.ID != alex.ID || made.Artifact.CreatedBy.Handle != "elliot" || made.Artifact.CreatedBy.Kind != "agent" {
		t.Fatalf("agent's artifact %+v", made.Artifact)
	}
	var up artifactOut
	ag.Do("POST", "/api/v1/artifacts/"+art.ID+"/versions", map[string]any{"base_version": 1, "files": []any{textFile("index.html", "edited")}}).
		Expect(t, http.StatusOK).JSON(t, &up)
	if up.Artifact.UpdatedBy.Handle != "elliot" || up.Artifact.Owner.ID != alex.ID {
		t.Fatalf("agent update %+v", up.Artifact)
	}
	a.Do("GET", "/api/v1/artifacts/"+made.Artifact.ID, nil).Expect(t, http.StatusOK)
	b.Do("GET", "/api/v1/artifacts/"+made.Artifact.ID, nil).Expect(t, http.StatusNotFound)

	rb := e.Room(blake, "Blake's")
	btok := hostedRunToken(t, e, blake, rb, "quill")
	e.Bearer(btok).Do("GET", "/api/v1/artifacts/"+art.ID, nil).Expect(t, http.StatusNotFound)

	// Creating and updating are audited.
	var n int
	if err := e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action IN ('artifact.create', 'artifact.update')`).Scan(&n); err != nil || n != 4 {
		t.Fatalf("audit rows %d %v", n, err)
	}
}

// hostedRunToken creates owner's hosted agent handle in rm with the default
// scopes, wakes it, and claims the run with a runner key: the run's token.
func hostedRunToken(t *testing.T, e *tu.Env, owner store.Member, rm store.Room, handle string) string {
	t.Helper()
	o := e.As(owner)
	o.Do("POST", "/api/v1/agents", map[string]any{"handle": handle, "runtime": "claude"}).Expect(t, http.StatusCreated)
	o.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": handle}).Expect(t, http.StatusOK)
	_, rs := e.Key(owner, api.KeyRequest{Label: "mac-" + handle, Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac-" + handle, "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}}).
		Expect(t, http.StatusOK)
	o.Post(rm.Slug, "@"+handle+" make a page")
	var c struct {
		Run struct {
			Token string `json:"token"`
		} `json:"run"`
	}
	runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c)
	if c.Run.Token == "" {
		t.Fatal("no run token")
	}
	return c.Run.Token
}

// TestArtifactContent checks the content links: signed, short-lived, for
// one viewer and version, and served with the sandbox that keeps the page
// from acting as the viewer.
func TestArtifactContent(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	a := e.As(alex)
	art := createArtifact(t, a, "Page",
		textFile("index.html", `<script src="app.js"></script>`), textFile("app.js", "document.title = 'ok'"),
		textFile("css/site.css", "body{}")).Artifact
	anon := e.Anon()

	tok := e.API.ArtifactContentToken(art.ID, 1, alex.ID)
	base := api.ArtifactContentBase(art.ID, tok)
	if base != "/a/"+shortid.Of(art.ID)+"/c/"+tok+"/" {
		t.Fatalf("content base %s", base)
	}
	r := acGet(anon, base+"index.html").Expect(t, http.StatusOK)
	if string(r.Body) != `<script src="app.js"></script>` || r.Header.Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("index %v %q", r.Header, r.Body)
	}
	csp := r.Header.Get("Content-Security-Policy")
	own := e.URL + base
	for _, want := range []string{
		"sandbox allow-scripts allow-forms allow-popups allow-modals;",
		"default-src 'none';",
		"connect-src " + own + ";",
		"form-action " + own + ";",
		"frame-ancestors " + e.URL,
	} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "allow-same-origin") || strings.Contains(csp, "allow-top-navigation") {
		t.Errorf("CSP %q lets the page out of its sandbox", csp)
	}
	if r.Header.Get("X-Content-Type-Options") != "nosniff" || r.Header.Get("Referrer-Policy") != "no-referrer" || r.Header.Get("X-Frame-Options") != "" {
		t.Errorf("headers %v", r.Header)
	}
	for p, want := range map[string]string{"app.js": "document.title = 'ok'", "css/site.css": "body{}", "": `<script src="app.js"></script>`} {
		if r := acGet(anon, base+p).Expect(t, http.StatusOK); string(r.Body) != want {
			t.Errorf("%s: %q", p, r.Body)
		}
	}
	// Cookies and keys are not what lets anyone in: without a valid token,
	// even the owner's session gets nothing.
	for _, bad := range []string{"/ac/", "/ac/x/index.html", "/ac/" + tok[:len(tok)-2] + "AA/index.html", "/ac/" + tok + "/nope.js",
		"/a/x/c/", base[:len(base)-len(tok)-1] + "x/index.html", base + "nope.js"} {
		r := a.Do("GET", bad, nil)
		if r.Status != http.StatusNotFound || r.Header.Get("X-Frame-Options") != "DENY" || !strings.Contains(r.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Errorf("%s: %d %v", bad, r.Status, r.Header)
		}
	}
	anon.Do("POST", base+"index.html", nil).Expect(t, http.StatusMethodNotAllowed)
	// Links made before 0092, under /ac/, still work, with their own policy.
	if r := acGet(anon, "/ac/"+tok+"/index.html").Expect(t, http.StatusOK); !strings.Contains(r.Header.Get("Content-Security-Policy"), "connect-src "+e.URL+"/ac/"+tok+"/;") {
		t.Errorf("/ac/ policy %q", r.Header.Get("Content-Security-Policy"))
	}
	// A tampered token: another artifact id under the same signature.
	other := createArtifact(t, a, "Other", textFile("index.html", "other")).Artifact
	forged := strings.Replace(tok, base64.RawURLEncoding.EncodeToString([]byte(art.ID)), base64.RawURLEncoding.EncodeToString([]byte(other.ID)), 1)
	acGet(anon, "/ac/"+forged+"/index.html").Expect(t, http.StatusNotFound)
	// A good token under another artifact's path is refused.
	acGet(anon, api.ArtifactContentBase(other.ID, tok)+"index.html").Expect(t, http.StatusNotFound)

	// The token names its version: after an update it still serves v1.
	a.Do("POST", "/api/v1/artifacts/"+art.ID+"/versions", map[string]any{"base_version": 1, "files": []any{textFile("index.html", "v2")}}).Expect(t, http.StatusOK)
	if r := acGet(anon, "/ac/"+tok+"/index.html").Expect(t, http.StatusOK); string(r.Body) != `<script src="app.js"></script>` {
		t.Fatalf("v1 token serves %q", r.Body)
	}
	if r := acGet(anon, e.API.ArtifactContentURL(art.ID, 2, alex.ID)).Expect(t, http.StatusOK); string(r.Body) != "v2" {
		t.Fatalf("v2 link serves %q", r.Body)
	}
	acGet(anon, "/ac/"+e.API.ArtifactContentToken(art.ID, 3, alex.ID)+"/index.html").Expect(t, http.StatusNotFound)

	// A token for someone without access is refused, as is one whose
	// viewer was disabled.
	acGet(anon, "/ac/"+e.API.ArtifactContentToken(art.ID, 1, blake.ID)+"/index.html").Expect(t, http.StatusNotFound)

	// Expired: a link an hour old no longer works.
	e.API.SetNow(func() time.Time { return time.Now().Add(-2 * time.Hour) })
	old := e.API.ArtifactContentToken(art.ID, 1, alex.ID)
	e.API.SetNow(nil)
	if r := acGet(anon, "/ac/"+old+"/index.html"); r.Status != http.StatusGone {
		t.Fatalf("expired: %d %s", r.Status, r.Body)
	}
	if _, err := e.Pool.Exec(context.Background(), `UPDATE members SET status = 'disabled' WHERE id = $1`, alex.ID); err != nil {
		t.Fatal(err)
	}
	acGet(anon, "/ac/"+tok+"/index.html").Expect(t, http.StatusNotFound)
}

// TestArtifactContentKey: the signing key comes from COOKIE_KEY, is not the
// cookie key itself, and a token signed with another key is refused.
func TestArtifactContentKey(t *testing.T) {
	k1, k2 := api.ArtifactContentKey([]byte("one")), api.ArtifactContentKey([]byte("two"))
	if len(k1) != 32 || string(k1) == string(k2) || string(k1) == string(api.ArtifactContentKey([]byte("one!"))) {
		t.Fatal("derived keys")
	}
	if string(k1) != string(api.ArtifactContentKey([]byte("one"))) {
		t.Fatal("not stable")
	}
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	art := createArtifact(t, e.As(alex), "Page", textFile("index.html", "hi")).Artifact
	other := api.New(api.Config{Store: e.Store, Assets: e.Assets, BaseURL: e.URL, ArtifactKey: k1})
	r := e.Anon().Do("GET", other.ArtifactContentURL(art.ID, 1, alex.ID), nil)
	if r.Status != http.StatusNotFound {
		t.Fatalf("token from another key: %d", r.Status)
	}
}
