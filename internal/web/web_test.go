package web

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Kolonnade/Poikile/bucket"
	"github.com/Kolonnade/Poikile/store/memory"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/assets"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/db"
	"github.com/Kolonnade/Agora/internal/imagework"
	"github.com/Kolonnade/Agora/internal/store"
	webroot "github.com/Kolonnade/Agora/web"
)

const testBase = "http://agora.test"

// The handler tests need PostgreSQL. They use WEB_TEST_DATABASE_URL, or a
// database created for this run (TestMain) and dropped when it ends; each
// test resets its schema. Without a reachable server they are skipped.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	if webDSN == "" {
		t.Skipf("no test database (%v); set WEB_TEST_DATABASE_URL", webDBErr)
	}
	dsn := webDSN
	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Skipf("no test database (%v); set WEB_TEST_DATABASE_URL", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

type ctxMember struct{}

type env struct {
	t     *testing.T
	st    *store.Store
	h     http.Handler
	ui    *UI
	alex  store.Member
	mina  store.Member
	jonas store.Member
}

// envOpts adjust newEnvWith.
type envOpts struct {
	AllowShared  bool
	DownloadsDir string
	PushKey      string // VAPID public key: Web Push on (0028)
	EmailOn      bool   // the evening email is on (0029)
	// OpenRouterURL is the fake OpenRouter (0096); empty is a closed local
	// port, so web tests never reach the real one.
	OpenRouterURL string
}

// testDigestKey signs unsubscribe links in tests.
var testDigestKey = []byte("test digest key")

func newEnv(t *testing.T) *env { return newEnvWith(t, envOpts{}) }

func newEnvWith(t *testing.T, o envOpts) *env {
	pool := testPool(t)
	ctx := context.Background()
	st := store.New(pool)
	// The in-memory store: Poikile's fs store cannot hold an object at "id"
	// and its image variants at "id/thumb" side by side.
	prov := memory.New()
	as := &assets.Service{Provider: prov, Template: bucket.Baseline(testBase), Prefix: "agora-test-", Images: imagework.Variants(), TempDir: t.TempDir()}
	var logw io.Writer = io.Discard
	if os.Getenv("WEB_PREVIEW") != "" {
		logw = os.Stderr
	}
	log := slog.New(slog.NewTextHandler(logw, nil))
	e := &env{t: t, st: st}
	var err error
	principal := func(r *http.Request) *authz.Principal {
		id, _ := r.Context().Value(ctxMember{}).(string)
		if id == "" {
			return nil
		}
		m, err := st.MemberByID(r.Context(), id)
		if err != nil || m.Status != "active" {
			return nil
		}
		return &authz.Principal{MemberID: m.ID, Handle: m.Handle, Name: m.Name, IsAdmin: m.IsAdmin}
	}
	orURL := o.OpenRouterURL
	if orURL == "" {
		orURL = "http://127.0.0.1:1/api/v1"
	}
	a := api.New(api.Config{Store: st, Assets: as, Log: log, BaseURL: testBase, Sessions: principal, AllowSharedAgents: o.AllowShared, PushKey: o.PushKey,
		OpenRouterURL: orURL})
	ui, err := New(Config{Store: st, API: a, BaseURL: testBase, Log: log, Version: "test-build", AllowSharedAgents: o.AllowShared, DownloadsDir: o.DownloadsDir,
		RunQueueTTL: 15 * time.Minute, PushKey: o.PushKey, EmailOn: o.EmailOn, DigestKey: testDigestKey})
	if err != nil {
		t.Fatal(err)
	}
	ui.member = func(r *http.Request) (store.Member, bool) {
		id, _ := r.Context().Value(ctxMember{}).(string)
		if id == "" {
			return store.Member{}, false
		}
		m, err := st.MemberByID(r.Context(), id)
		return m, err == nil
	}
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", a.Handler())
	ui.Register(mux)
	e.ui = ui
	e.h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := r.Header.Get("X-Test-Member"); id != "" {
			r = r.WithContext(context.WithValue(r.Context(), ctxMember{}, id))
		}
		mux.ServeHTTP(w, r)
	})
	if e.alex, err = st.UpsertMember(ctx, "sub-alex", "alex@example.org", "Alex Rivera", ""); err != nil {
		t.Fatal(err)
	}
	if e.mina, err = st.UpsertMember(ctx, "sub-mina", "mina@example.org", "Mina Okafor", ""); err != nil {
		t.Fatal(err)
	}
	if e.jonas, err = st.UpsertMember(ctx, "sub-jonas", "jonas@example.org", "Jonas Weber", ""); err != nil {
		t.Fatal(err)
	}
	// They chose their name and handle long ago (0046's Welcome step).
	for _, m := range []*store.Member{&e.alex, &e.mina, &e.jonas} {
		if err := st.MarkOnboarded(ctx, m.ID); err != nil {
			t.Fatal(err)
		}
		m.Onboarded = true
	}
	return e
}

// req sends a request as member m (zero for signed out). A form body is
// posted with this site's Origin unless origin says otherwise.
func (e *env) req(method, path string, m store.Member, form url.Values, origin ...string) *httptest.ResponseRecorder {
	e.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r := httptest.NewRequest(method, testBase+path, body)
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if method != http.MethodGet {
		o := testBase
		if len(origin) > 0 {
			o = origin[0]
		}
		if o != "" {
			r.Header.Set("Origin", o)
		}
	}
	if m.ID != "" {
		r.Header.Set("X-Test-Member", m.ID)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func (e *env) get(path string, m store.Member) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.req(http.MethodGet, path, m, nil)
}

func (e *env) post(path string, m store.Member, form url.Values) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.req(http.MethodPost, path, m, form)
}

func expect(t *testing.T, w *httptest.ResponseRecorder, status int, contains ...string) string {
	t.Helper()
	body := w.Body.String()
	if w.Code != status {
		t.Fatalf("status %d, want %d; location %q\n%s", w.Code, status, w.Header().Get("Location"), clip(body))
	}
	for _, c := range contains {
		if !strings.Contains(body, c) {
			t.Errorf("body does not contain %q\n%s", c, clip(body))
		}
	}
	return body
}

func clip(s string) string {
	if len(s) > 4000 {
		return s[:4000] + "…"
	}
	return s
}

// createRoom makes a room owned by m and returns its slug.
func (e *env) createRoom(m store.Member, name string) string {
	e.t.Helper()
	w := e.post("/rooms", m, url.Values{"name": {name}})
	if w.Code != http.StatusSeeOther {
		e.t.Fatalf("create room: %d %s", w.Code, clip(w.Body.String()))
	}
	return strings.TrimPrefix(w.Header().Get("Location"), "/r/")
}

func (e *env) addMember(slug string, owner, m store.Member) {
	e.t.Helper()
	if w := e.post("/r/"+slug+"/members", owner, url.Values{"member": {"@" + m.Handle}}); w.Code != http.StatusSeeOther {
		e.t.Fatalf("add member: %d %s", w.Code, clip(w.Body.String()))
	}
}

func TestLandingAndHome(t *testing.T) {
	e := newEnv(t)
	body := expect(t, e.get("/", store.Member{}), 200, "Create account", `href="/auth/login?prompt=create"`, `href="/auth/login"`, "New here?")
	if strings.Contains(body, "invite-only") {
		t.Error("landing says invite-only while sign-up is open")
	}
	e.ui.cfg.InviteOnly = true
	expect(t, e.get("/", store.Member{}), 200, "This hub is invite-only:")
	e.ui.cfg.InviteOnly = false
	if strings.Contains(body, "style=") {
		t.Error("landing page has an inline style attribute (blocked by the CSP)")
	}
	if strings.Contains(body, "<script>") {
		t.Error("landing page has an inline script")
	}
	w := e.get("/", e.alex)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/rooms/new" {
		t.Fatalf("home with no rooms: %d %s", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get("/rooms/new", e.alex), 200, "You are not in any rooms yet.", "alex@example.org")

	slug := e.createRoom(e.alex, "fizz-firmware")
	if slug != "fizz-firmware" {
		t.Fatalf("slug %q", slug)
	}
	w = e.get("/", e.alex)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/r/fizz-firmware" {
		t.Fatalf("home with a room: %d %s", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get("/no/such/page", store.Member{}), 404, "This page does not exist, or you do not have access to it.")
}

func TestCSRF(t *testing.T) {
	e := newEnv(t)
	expect(t, e.req("POST", "/rooms", e.alex, url.Values{"name": {"x"}}, "https://evil.example"), 403, "from another site")
	expect(t, e.req("POST", "/rooms", e.alex, url.Values{"name": {"x"}}, ""), 403)
	// A Referer from this site is accepted when there is no Origin.
	r := httptest.NewRequest("POST", testBase+"/rooms", strings.NewReader("name=ok"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Referer", testBase+"/rooms/new")
	r.Header.Set("X-Test-Member", e.alex.ID)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("referer fallback: %d", w.Code)
	}
}

func TestRoomMessagesAndThreads(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "fizz-firmware")
	e.addMember(slug, e.alex, e.mina)

	body := expect(t, e.get("/r/"+slug, e.alex), 200, "Nothing here yet.", `data-live="1"`, `data-room="fizz-firmware"`, `action="/r/fizz-firmware/messages"`)
	if strings.Contains(body, " style=") {
		t.Error("room page has an inline style attribute")
	}

	w := e.post("/r/"+slug+"/messages", e.mina, url.Values{"body": {"**Scope** capture for @alex <script>alert(1)</script> see https://example.org/x"}})
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/r/fizz-firmware#m-") {
		t.Fatalf("post: %d %s %s", w.Code, w.Header().Get("Location"), clip(w.Body.String()))
	}
	msgID := strings.TrimPrefix(w.Header().Get("Location"), "/r/fizz-firmware#m-")

	// Alex sees it, mentioned, with the New line, rendered safely.
	body = expect(t, e.get("/r/"+slug, e.alex), 200,
		"<strong>Scope</strong>", `<span class="mention mention-me">@alex</span>`, "&lt;script&gt;alert(1)&lt;/script&gt;",
		`href="https://example.org/x" rel="noopener nofollow"`, "is-mentioned", `class="new-line"`, "Mina Okafor", `id="m-`+msgID+`"`)
	if strings.Contains(body, "<script>alert") {
		t.Fatal("unescaped script in the room page")
	}
	// Reading the room cleared the unread line.
	body = expect(t, e.get("/r/"+slug, e.alex), 200)
	if strings.Contains(body, `class="new-line"`) {
		t.Error("New line shown after the room was read")
	}

	// An empty post changes nothing.
	if w := e.post("/r/"+slug+"/messages", e.alex, url.Values{"body": {"  "}}); w.Code != http.StatusSeeOther {
		t.Fatalf("empty post: %d", w.Code)
	}

	// A reply in the thread.
	w = e.post("/r/"+slug+"/messages", e.alex, url.Values{"body": {"replying"}, "thread_id": {msgID}})
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/r/fizz-firmware/t/"+msgID+"#tm-") {
		t.Fatalf("reply: %d %s", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get("/r/"+slug, e.mina), 200, "1 reply", `href="/r/fizz-firmware/t/`+msgID+`"`)
	body = expect(t, e.get("/r/"+slug+"/t/"+msgID, e.mina), 200, `class="shell has-thread"`, `<aside class="thread"`, "replying", `placeholder="Reply in thread"`,
		`name="thread_id" value="`+msgID+`"`, `data-thread="`+msgID+`"`)
	if c := strings.Count(body, `id="m-`+msgID+`"`); c != 1 {
		t.Errorf("thread root id appears %d times in the main list", c)
	}

	// The partial for the stream.
	body = expect(t, e.get("/r/"+slug+"/m/"+msgID+"?after_day=2000-01-01", e.alex), 200, `class="day"`, `id="m-`+msgID+`"`)
	if strings.Contains(body, "<html") {
		t.Error("partial rendered a whole page")
	}
	body = expect(t, e.get("/r/"+slug+"/m/"+msgID+"?bare=1", e.alex), 200)
	if strings.Contains(body, `class="day"`) {
		t.Error("bare partial has a day separator")
	}
	expect(t, e.get("/r/"+slug+"/m/"+msgID+"?in=thread", e.alex), 200, `id="tm-`+msgID+`"`)

	// Someone outside the room sees nothing.
	expect(t, e.get("/r/"+slug, e.jonas), 404, "does not exist, or you do not have access")
	if w := e.get("/r/"+slug+"/m/"+msgID, e.jonas); w.Code != 404 {
		t.Errorf("partial for a non-member: %d", w.Code)
	}
	expect(t, e.post("/r/"+slug+"/messages", e.jonas, url.Values{"body": {"hi"}}), 404)
}

func TestLoadEarlier(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "busy")
	for i := 0; i < pageSize+5; i++ {
		if w := e.post("/r/"+slug+"/messages", e.alex, url.Values{"body": {"message number " + string(rune('a'+i%26))}}); w.Code != http.StatusSeeOther {
			t.Fatalf("post %d: %d", i, w.Code)
		}
	}
	body := expect(t, e.get("/r/"+slug, e.alex), 200, "Load earlier messages", "data-before=")
	m := regexp.MustCompile(`data-before="(\d+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no data-before")
	}
	body = expect(t, e.get("/r/"+slug+"/messages?before="+m[1], e.alex), 200, `class="msg`)
	if n := strings.Count(body, `<li class="msg`); n != 5 {
		t.Errorf("earlier page has %d messages, want 5", n)
	}
	if strings.Contains(body, "Load earlier") {
		t.Error("earlier page offers more when there are none")
	}
	// The last page marks the start of the room (0025).
	if !strings.Contains(body, `data-start role="note">Start of the room`) {
		t.Errorf("no start marker on the last page:\n%s", clip(body))
	}
	// A retired room (0024) is read-only but still pages back.
	if w := e.post("/r/"+slug+"/retire", e.alex, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("retire: %d", w.Code)
	}
	rb := regexp.MustCompile(`data-before="(\d+)"`).FindStringSubmatch(expect(t, e.get("/r/"+slug, e.alex), 200, "Load earlier messages", `class="room-retired"`))
	if rb == nil {
		t.Fatal("retired room: no data-before")
	}
	// Its retirement notice is the newest message, so one more is older.
	if n := strings.Count(expect(t, e.get("/r/"+slug+"/messages?before="+rb[1], e.alex), 200, "Start of the room"), `<li class="msg`); n != 6 {
		t.Errorf("retired room's earlier page has %d messages, want 6", n)
	}
	if w := e.post("/r/"+slug+"/unretire", e.alex, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("unretire: %d", w.Code)
	}
	// The same page without script.
	expect(t, e.get("/r/"+slug+"?before="+m[1], e.alex), 200, `class="msg`, "Start of the room")
	// A short room shows the start at once; an empty one does not.
	short := e.createRoom(e.alex, "short")
	expect(t, e.get("/r/"+short, e.alex), 200)
	if strings.Contains(e.get("/r/"+short, e.alex).Body.String(), "Start of the room") {
		t.Error("empty room shows the start marker")
	}
	e.post("/r/"+short+"/messages", e.alex, url.Values{"body": {"hello"}})
	expect(t, e.get("/r/"+short, e.alex), 200, "Start of the room")

	// A long thread shows its latest replies, with older ones a page at a
	// time, with script (?thread=) and without (?before= on the thread).
	root := regexp.MustCompile(`id="m-([0-9a-f-]{36})"`).FindStringSubmatch(e.get("/r/"+short, e.alex).Body.String())
	if root == nil {
		t.Fatal("no root message")
	}
	for i := 0; i < pageSize+3; i++ {
		if w := e.post("/r/"+short+"/messages", e.alex, url.Values{"body": {fmt.Sprintf("reply %d", i)}, "thread_id": {root[1]}}); w.Code != http.StatusSeeOther {
			t.Fatalf("reply %d: %d", i, w.Code)
		}
	}
	e.post("/r/"+short+"/messages", e.alex, url.Values{"body": {"after the thread"}})
	body = expect(t, e.get("/r/"+short+"/t/"+root[1], e.alex), 200, "reply 52", "Load earlier messages", "/t/"+root[1]+"?replies_before=")
	if strings.Contains(body, ">reply 2<") || strings.Count(body, `id="tm-`) > pageSize+1 {
		t.Errorf("thread shows more than its latest page")
	}
	tb := regexp.MustCompile(`data-thread-list>[\s\S]*?data-before="(\d+)"`).FindStringSubmatch(body)
	if tb == nil {
		t.Fatalf("no data-before in the thread:\n%s", clip(body))
	}
	page := expect(t, e.get("/r/"+short+"/messages?before="+tb[1]+"&thread="+root[1], e.alex), 200, "reply 0", "reply 2")
	if n := strings.Count(page, `id="tm-`); n != 3 || strings.Contains(page, "Load earlier") || strings.Contains(page, "hello") {
		t.Errorf("older replies: %d items\n%s", n, clip(page))
	}
	// Without script the thread pages by its own parameter; the main list
	// keeps its latest page.
	expect(t, e.get("/r/"+short+"/t/"+root[1]+"?replies_before="+tb[1], e.alex), 200, "reply 0", "after the thread")
	// A thread of another room, or a reply as the root, is not found.
	if w := e.get("/r/"+slug+"/messages?before="+tb[1]+"&thread="+root[1], e.alex); w.Code != http.StatusNotFound {
		t.Errorf("other room's thread: %d", w.Code)
	}
}

func TestUploadWithoutScript(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "files")
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("body", "the log")
	fw, _ := mw.CreateFormFile("files", "run.log")
	_, _ = fw.Write([]byte("line one\nline two\n"))
	_ = mw.Close()
	r := httptest.NewRequest("POST", testBase+"/r/"+slug+"/messages", &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("Origin", testBase)
	r.Header.Set("X-Test-Member", e.alex.ID)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("multipart post: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/r/"+slug, e.alex), 200, `class="file-chip"`, "run.log", "text/plain", "18 B", `href="/api/v1/assets/`)
}

func TestTasks(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "work")
	e.addMember(slug, e.alex, e.mina)
	// Without a team the room has no Tasks tab and no tasks.
	body := expect(t, e.get("/r/"+slug+"/tasks", e.alex), 200, "not linked to a team", "Link a team")
	if strings.Contains(body, `href="/r/`+slug+`/tasks"`) || strings.Contains(body, `id="new"`) {
		t.Error("an unlinked room shows a Tasks tab or a new-task form")
	}
	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, `id="s-team"`, "Make a team of this room")
	expect(t, e.post("/r/"+slug+"/tasks", e.alex, url.Values{"title": {"x"}}), 422, "not linked to a team")
	// Make a team of the room's members; the room is linked to it.
	w := e.post("/r/"+slug+"/team", e.alex, url.Values{"action": {"create"}})
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || !strings.Contains(loc, "done=team-linked") {
		t.Fatalf("create team: %d %s %s", w.Code, loc, clip(w.Body.String()))
	}
	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, "Linked to team", `href="/teams/work"`, "Unlink team")
	expect(t, e.get("/r/"+slug+"/tasks", e.alex), 200, "Team work has no tasks yet.", `id="new"`, `href="/r/`+slug+`/tasks"`, `href="/teams/work"`)

	expect(t, e.post("/r/"+slug+"/tasks", e.alex, url.Values{"title": {""}}), 422, "Enter a title for the task.")
	expect(t, e.post("/r/"+slug+"/tasks", e.alex, url.Values{"title": {"x"}, "assignee": {"@nobody"}}), 422, "task-assignee-error")
	expect(t, e.post("/r/"+slug+"/tasks", e.alex, url.Values{"title": {"x"}, "due": {"next week"}}), 422, "YYYY-MM-DD")

	w = e.post("/r/"+slug+"/tasks", e.alex, url.Values{"title": {"Bisect the flicker"}, "assignee": {"@mina"}, "due": {"2030-01-02"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("create task: %d %s", w.Code, clip(w.Body.String()))
	}
	body = expect(t, e.get(w.Header().Get("Location"), e.alex), 200, "Task created.", "Bisect the flicker", "pill-open", "Mina Okafor", "Claim")
	id := regexp.MustCompile(`data-task-id="([0-9a-f-]+)"`).FindStringSubmatch(body)[1]

	// The task's message shows a card.
	expect(t, e.get("/r/"+slug, e.mina), 200, `class="task-card"`, "pill-open", "Assigned to")

	w = e.post("/r/"+slug+"/tasks/"+id+"/claim", e.mina, url.Values{"next": {"/r/" + slug + "/tasks"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("claim: %d", w.Code)
	}
	expect(t, e.get("/r/"+slug+"/tasks?status=claimed", e.alex), 200, "pill-claimed", "Mina Okafor", `aria-current="true">claimed`)
	// A second claim is a conflict, shown as a notice.
	w = e.post("/r/"+slug+"/tasks/"+id+"/claim", e.alex, url.Values{"next": {"/r/" + slug + "/tasks"}})
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || !strings.Contains(loc, "done=taken") {
		t.Fatalf("second claim: %d %s", w.Code, loc)
	}
	w = e.post("/r/"+slug+"/tasks/"+id+"/status", e.mina, url.Values{"status": {"done"}, "next": {"//evil.example/"}})
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || loc != "/r/"+slug+"/tasks" {
		t.Fatalf("status: %d %s (next must stay local)", w.Code, loc)
	}
	expect(t, e.get("/r/"+slug+"/tasks", e.alex), 200, "pill-done", "is-closed")

	// "Make this a task" prefills from the message.
	w = e.post("/r/"+slug+"/messages", e.alex, url.Values{"body": {"Write the flashing guide\n\nfor Intel Macs"}})
	mid := strings.TrimPrefix(w.Header().Get("Location"), "/r/"+slug+"#m-")
	expect(t, e.get("/r/"+slug+"/tasks?from="+mid, e.alex), 200, `value="Write the flashing guide"`, `name="thread_id" value="`+mid+`"`)

	// Jonas joins the room but not the team: no Tasks tab, the task card
	// in the chat has no Claim button, and the generic claim route is a 404.
	e.addMember(slug, e.alex, e.jonas)
	body = expect(t, e.get("/r/"+slug, e.jonas), 200, `class="task-card"`)
	if strings.Contains(body, `href="/r/`+slug+`/tasks"`) || strings.Contains(body, `aria-label="Make this a task"`) {
		t.Error("a room member outside the team gets the Tasks tab or Make this a task")
	}
	expect(t, e.get("/r/"+slug+"/tasks", e.jonas), 200, "belong to team work, and you are not on it")
	expect(t, e.post("/tasks/"+id+"/status", e.jonas, url.Values{"status": {"open"}}), 404)
	expect(t, e.get("/teams/work", e.jonas), 404)
}

// taskRowRe finds a task board's rows: their attributes and title.
var taskRowRe = regexp.MustCompile(`(?s)<li class="task-row[^"]*"([^>]*)>.*?<div class="task-row-title"><a href="[^"]*">([^<]*)</a>`)

// shownTasks lists the titles of the board's rows the filters leave shown.
func shownTasks(body string) []string {
	var out []string
	for _, m := range taskRowRe.FindAllStringSubmatch(body, -1) {
		if !strings.HasSuffix(m[1], " hidden") {
			out = append(out, html.UnescapeString(m[2]))
		}
	}
	return out
}

// TestTaskFilterWeb: the Tasks tab's title and number filter works as
// ?q= without script (0044): the rows it leaves out are hidden, it keeps
// the status filter, the counts are of the matches, and nothing matching
// says so with a way to clear it.
func TestTaskFilterWeb(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "issues")
	e.post("/r/"+slug+"/team", e.alex, url.Values{"action": {"create"}})
	for _, title := range []string{"#0024 — The board scrolls", "0124 — Upload retries", "#2400 — Old logs", "Bisect LED Flicker"} {
		body := "details"
		if strings.HasPrefix(title, "#0024") {
			body = "the flicker is not here"
		}
		if w := e.post("/r/"+slug+"/tasks", e.alex, url.Values{"title": {title}, "body": {body}}); w.Code != http.StatusSeeOther {
			t.Fatalf("create %q: %d %s", title, w.Code, clip(w.Body.String()))
		}
	}
	base := "/r/" + slug + "/tasks"
	check := func(path string, want ...string) string {
		t.Helper()
		body := expect(t, e.get(path, e.alex), 200)
		got := shownTasks(body)
		sort.Strings(got)
		sort.Strings(want)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s shows %q, want %q", path, got, want)
		}
		return body
	}
	// No query: every task, and the labelled field.
	body := check(base, "#0024 — The board scrolls", "0124 — Upload retries", "#2400 — Old logs", "Bisect LED Flicker")
	for _, s := range []string{`role="search"`, `name="q"`, `aria-label="Filter tasks by title or number"`, `title="Filter tasks by title or number"`, `data-task-filter`} {
		if !strings.Contains(body, s) {
			t.Errorf("board lacks %s", s)
		}
	}
	// Each form of the issue number finds #0024, and not 0124 or 2400.
	for _, q := range []string{"%230024", "0024", "24"} {
		body = check(base+"?q="+q, "#0024 — The board scrolls")
	}
	// The counts are of the matches, and the status links keep the query.
	expect(t, e.get(base+"?q=24", e.alex), 200, `data-filter-status="" aria-current="true">All<span class="count">1</span>`,
		`href="`+base+`?q=24&amp;status=open"`, `value="24"`)
	check(base+"?q=BOARD+Scrolls", "#0024 — The board scrolls")
	check(base+"?q=led-flicker", "Bisect LED Flicker") // the body of #0024 says flicker
	check(base + "?q=upload+24")                       // every word must match
	// The short id.
	var id string
	for _, m := range taskRowRe.FindAllStringSubmatch(body, -1) {
		if strings.Contains(m[2], "Old logs") {
			id = regexp.MustCompile(`data-task-id="([0-9a-f-]+)"`).FindStringSubmatch(m[1])[1]
		}
	}
	if id == "" {
		t.Fatal("no task id for Old logs")
	}
	if !strings.Contains(body, `<span class="mono" title="Task id">`+id[:8]+`</span>`) {
		t.Error("the row does not show the short id")
	}
	check(base+"?q="+id[:8], "#2400 — Old logs")
	// With the status filter: claim one, then filter by both.
	if w := e.post("/tasks/"+id+"/claim", e.alex, url.Values{"next": {base + "?q=logs"}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != base+"?q=logs" {
		t.Fatalf("claim: %d %s", w.Code, w.Header().Get("Location"))
	}
	body = check(base+"?status=claimed&q=logs", "#2400 — Old logs")
	if !strings.Contains(body, `name="status" value="claimed"`) || !strings.Contains(body, `data-filter-status="claimed" aria-current="true">claimed<span class="count">1</span>`) {
		t.Errorf("status and query board:\n%s", clip(body))
	}
	check(base + "?status=open&q=logs")
	// Nothing matches: say so, and offer to clear the filter (keeping the
	// status).
	body = check(base+"?status=open&q=nothing+like+it", []string{}...)
	for _, s := range []string{`No tasks match “<span data-task-nomatch-q>nothing like it</span>”.`, `href="` + base + `?status=open" data-task-filter-clear>Clear the filter</a>`} {
		if !strings.Contains(body, s) {
			t.Errorf("no-match board lacks %s\n%s", s, clip(body))
		}
	}
	if regexp.MustCompile(`<div class="card card-body stack-sm" data-task-empty hidden>`).MatchString(body) {
		t.Error("the no-match message is hidden")
	}
	// The team page's board filters the same way.
	check("/teams/"+slug+"?q=0024", "#0024 — The board scrolls")
}

func TestTeams(t *testing.T) {
	e := newEnv(t)
	expect(t, e.get("/teams", e.alex), 200, "You are not on any teams yet.", `action="/teams"`)
	expect(t, e.post("/teams", e.alex, url.Values{"name": {""}}), 422, "Enter a name for the team.")
	w := e.post("/teams", e.alex, url.Values{"name": {"Firmware Crew"}})
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || loc != "/teams/firmware-crew?done=team-created" {
		t.Fatalf("create team: %d %s", w.Code, loc)
	}
	// No room yet: no way to create a task, and a hint how to get one.
	body := expect(t, e.get("/teams/firmware-crew?done=team-created", e.alex), 200, "Team created.", "No tasks yet.", "link a room you are in to this team", "Delete this team")
	if strings.Contains(body, `id="new"`) {
		t.Error("new-task form without a room to announce in")
	}
	// Add Mina; Jonas is a stranger.
	expect(t, e.post("/teams/firmware-crew/members", e.alex, url.Values{"member": {"@nobody"}}), 422, "Nobody here has that handle")
	if w := e.post("/teams/firmware-crew/members", e.alex, url.Values{"member": {"@mina"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("add member: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/teams/firmware-crew", e.mina), 200, "Mina Okafor", "Alex Rivera", "Add one of your agents")
	expect(t, e.get("/teams/firmware-crew", e.jonas), 404)
	// Mina may not add people.
	expect(t, e.post("/teams/firmware-crew/members", e.mina, url.Values{"member": {"@jonas"}}), 403)

	// Link two rooms; the team page creates tasks announced in either.
	a := e.createRoom(e.alex, "alpha")
	b := e.createRoom(e.alex, "beta")
	e.addMember(a, e.alex, e.mina)
	expect(t, e.post("/r/"+a+"/team", e.alex, url.Values{"team": {""}}), 422, "Choose a team.")
	for _, s := range []string{a, b} {
		if w := e.post("/r/"+s+"/team", e.alex, url.Values{"team": {"firmware-crew"}}); w.Code != http.StatusSeeOther {
			t.Fatalf("link %s: %d %s", s, w.Code, clip(w.Body.String()))
		}
	}
	expect(t, e.get("/teams", e.alex), 200, "Firmware Crew", "#alpha", "#beta")
	expect(t, e.get("/teams/firmware-crew", e.alex), 200, `name="room"`, `<option value="beta"`)
	w = e.post("/teams/firmware-crew/tasks", e.alex, url.Values{"title": {"Flash rev C"}, "room": {b}})
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || !strings.Contains(loc, "done=created") {
		t.Fatalf("team task: %d %s %s", w.Code, loc, clip(w.Body.String()))
	}
	// Assignees must be in the room the task is announced in: Mina is not in beta.
	expect(t, e.post("/teams/firmware-crew/tasks", e.alex, url.Values{"title": {"x"}, "room": {b}, "assignee": {"@mina"}}), 422, "task-assignee-error")
	// Both linked rooms show the task; Mina (not in beta) still sees it on alpha's tab.
	expect(t, e.get("/r/"+a+"/tasks", e.mina), 200, "Flash rev C", "#beta")
	expect(t, e.get("/r/"+b+"/tasks", e.alex), 200, "Flash rev C")
	body = expect(t, e.get("/teams/firmware-crew", e.mina), 200, "Flash rev C", "Claim")
	id := regexp.MustCompile(`data-task-id="([0-9a-f-]+)"`).FindStringSubmatch(body)[1]
	w = e.post("/tasks/"+id+"/claim", e.mina, url.Values{"next": {"/teams/firmware-crew"}})
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || loc != "/teams/firmware-crew" {
		t.Fatalf("claim from the team page: %d %s", w.Code, loc)
	}
	expect(t, e.get("/teams/firmware-crew?status=claimed", e.alex), 200, "pill-claimed", "Mina Okafor")

	// The lead card: the owner picks one of the team's agents and the quiet
	// minutes; members see who it is.
	expect(t, e.get("/teams/firmware-crew", e.alex), 200, "This team has no lead.", `action="/teams/firmware-crew/lead"`)
	// With no lead the owner is warned (0063) on the team page and in the
	// team's rooms; with no agent that could be lead, the warning says how
	// to get one. Members who aren't the owner aren't warned.
	const noLead = `data-lead-warning="no_lead"`
	expect(t, e.get("/teams/firmware-crew", e.alex), 200, noLead, "Firmware Crew has no lead", "go to your inbox instead of a lead", "create the recommended roster")
	expect(t, e.get("/r/"+a, e.alex), 200, noLead)
	expect(t, e.get("/r/"+b+"/tasks", e.alex), 200, noLead)
	for _, p := range []string{"/teams/firmware-crew", "/r/" + a, "/r/" + a + "/tasks"} {
		if strings.Contains(e.get(p, e.mina).Body.String(), "data-lead-warning") {
			t.Errorf("%s: a member who is not the owner is warned", p)
		}
	}
	if w := e.post("/agents", e.alex, url.Values{"name": {"Pam"}, "handle": {"pam"}, "runtime": {"opencode"}, "scopes": {"rooms:read", "messages:write", "tasks:write"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("agent: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.post("/teams/firmware-crew/lead", e.alex, url.Values{"lead": {"pam"}, "lull_minutes": {"30"}}), 422, "Add @pam to the team first")
	if w := e.post("/teams/firmware-crew/members", e.alex, url.Values{"member": {"@pam"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("add agent: %d", w.Code)
	}
	// Pam lacks the lead's scopes: listed but disabled, with why and where
	// to grant them, and refused.
	expect(t, e.get("/teams/firmware-crew", e.alex), 200, `<option value="pam" disabled>`, "missing teams:manage and teams:instruct",
		`href="/agents/pam#a-scopes"`, "grant them to @pam")
	expect(t, e.post("/teams/firmware-crew/lead", e.alex, url.Values{"lead": {"pam"}, "lull_minutes": {"30"}}), 422, "without the teams:manage and teams:instruct scope")
	if _, err := e.st.Pool.Exec(context.Background(), `UPDATE agents SET scopes = scopes || '{teams:manage,teams:instruct}'
		WHERE member_id = (SELECT id FROM members WHERE handle = 'pam')`); err != nil {
		t.Fatal(err)
	}
	expect(t, e.get("/teams/firmware-crew", e.alex), 200, `<option value="pam">`, noLead, `href="/teams/firmware-crew#s-team-lead">Choose a lead`)
	// Dismissed, it stays hidden (a cookie, for 7 days).
	w = e.post("/teams/firmware-crew/lead-warning/dismiss", e.alex, url.Values{"warning": {"no_lead"}, "next": {"/r/" + a}})
	var dismiss *http.Cookie
	for _, c := range w.Result().Cookies() {
		if strings.HasPrefix(c.Name, "pmwarn-") {
			dismiss = c
		}
	}
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/"+a || dismiss == nil || dismiss.Value != "no_lead" || dismiss.MaxAge != 7*24*3600 {
		t.Fatalf("dismiss: %d %s %+v", w.Code, w.Header().Get("Location"), dismiss)
	}
	r := httptest.NewRequest(http.MethodGet, testBase+"/r/"+a, nil)
	r.Header.Set("X-Test-Member", e.alex.ID)
	r.AddCookie(dismiss)
	w = httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "data-lead-warning") {
		t.Fatalf("dismissed warning shown: %d", w.Code)
	}
	// Before 0069 the warning was no_pm, dismissed at .../pm-warning/dismiss:
	// a cookie from then still hides it, and the old form still works.
	r = httptest.NewRequest(http.MethodGet, testBase+"/r/"+a, nil)
	r.Header.Set("X-Test-Member", e.alex.ID)
	r.AddCookie(&http.Cookie{Name: dismiss.Name, Value: "no_pm"})
	w = httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "data-lead-warning") {
		t.Fatalf("warning dismissed before 0069 shown: %d", w.Code)
	}
	w = e.post("/teams/firmware-crew/pm-warning/dismiss", e.alex, url.Values{"warning": {"no_pm"}, "next": {"/r/" + a}})
	if c := w.Result().Cookies(); w.Code != http.StatusSeeOther || len(c) != 1 || c[0].Name != dismiss.Name || c[0].Value != "no_lead" {
		t.Fatalf("dismiss at the old path: %d %+v", w.Code, c)
	}
	expect(t, e.post("/teams/firmware-crew/lead", e.alex, url.Values{"lead": {"pam"}, "lull_minutes": {"soon"}}), 422, "Enter the quiet time in minutes")
	if w := e.post("/teams/firmware-crew/lead", e.alex, url.Values{"lead": {"pam"}, "lull_minutes": {"45"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("set lead: %d %s", w.Code, clip(w.Body.String()))
	}
	body = expect(t, e.get("/teams/firmware-crew", e.alex), 200, "is this team", "quiet for 45 minutes", `<option value="pam" selected>`,
		`<h2 class="card-title" id="s-team-lead-title">Team lead</h2>`, `id="s-team-lead"`, `id="s-team-pm"`) // its anchor before 0069 still lands on the card
	if strings.Contains(body, "data-lead-warning") || strings.Contains(e.get("/r/"+a, e.alex).Body.String(), "data-lead-warning") {
		t.Error("warned with a lead that can do the job")
	}
	body = expect(t, e.get("/teams/firmware-crew", e.mina), 200, "quiet for 45 minutes")
	if strings.Contains(body, `action="/teams/firmware-crew/lead"`) {
		t.Error("a member who is not the owner sees the lead form")
	}
	expect(t, e.post("/teams/firmware-crew/lead", e.mina, url.Values{"lead": {""}, "lull_minutes": {"30"}}), 403)
	// The card's path and field before 0069 (/pm, pm) still work.
	if w := e.post("/teams/firmware-crew/pm", e.alex, url.Values{"pm": {""}, "lull_minutes": {"45"}}); w.Code != http.StatusSeeOther ||
		w.Header().Get("Location") != "/teams/firmware-crew?done=saved#s-team-lead" {
		t.Fatalf("clear at the old path: %d %s", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get("/teams/firmware-crew", e.alex), 200, "This team has no lead.")
	if w := e.post("/teams/firmware-crew/pm", e.alex, url.Values{"pm": {"pam"}, "lull_minutes": {"45"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("set at the old path: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/teams/firmware-crew", e.alex), 200, `<option value="pam" selected>`)

	// Rename, then leave (Mina), then delete with the typed slug.
	if w := e.post("/teams/firmware-crew", e.alex, url.Values{"name": {"Firmware"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("rename: %d", w.Code)
	}
	expect(t, e.get("/teams/firmware-crew", e.alex), 200, "<h1 class=\"room-title\">Firmware</h1>")
	if w := e.post("/teams/firmware-crew/members/"+e.mina.ID+"/remove", e.mina, nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/teams" {
		t.Fatalf("leave: %d %s", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get("/r/"+a+"/tasks", e.mina), 200, "you are not on it")
	expect(t, e.post("/teams/firmware-crew/delete", e.alex, url.Values{"confirm": {"nope"}}), 422, "The team was not deleted.")
	if w := e.post("/teams/firmware-crew/delete", e.alex, url.Values{"confirm": {"firmware-crew"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("delete: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/r/"+a+"/tasks", e.alex), 200, "not linked to a team")
	expect(t, e.get("/teams/firmware-crew", e.alex), 404)
}

func TestRoomSettings(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "rev-d")
	e.addMember(slug, e.alex, e.mina)

	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, "Danger zone", "data-confirm-form", "Mina Okafor", "Remove member", "Create invite link", "agora-test-")
	body := expect(t, e.get("/r/"+slug+"/settings", e.mina), 200, "Only the room's owner can change these.", "Leave room")
	for _, owner := range []string{"Danger zone", "Remove member", "Create invite link", "agora-test-"} {
		if strings.Contains(body, owner) {
			t.Errorf("non-owner sees %q", owner)
		}
	}

	w := e.post("/r/"+slug+"/settings", e.alex, url.Values{"name": {"Rev D boards"}, "topic": {"Ordering"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("rename: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/r/"+slug, e.alex), 200, "Rev D boards", "Ordering")
	expect(t, e.post("/r/"+slug+"/settings", e.mina, url.Values{"name": {"mine"}}), 403)

	expect(t, e.post("/r/"+slug+"/members", e.alex, url.Values{"member": {"nobody@example.org"}}), 422, "Nobody here has that handle or email")

	// Invite link, shown once, accepted by Jonas.
	w = e.post("/r/"+slug+"/invites", e.alex, url.Values{"max_uses": {"1"}})
	body = expect(t, w, 200, "Invite link created. Copy it now.")
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("invite link page is cacheable")
	}
	link := regexp.MustCompile(`http://agora\.test(/invite/[A-Za-z0-9]+)`).FindStringSubmatch(body)
	if link == nil {
		t.Fatal("no invite link")
	}
	expect(t, e.get(link[1], e.jonas), 200, "Join", "Join room")
	w = e.post(link[1], e.jonas, url.Values{})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/"+slug {
		t.Fatalf("accept: %d %s", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get("/r/"+slug, e.jonas), 200)
	expect(t, e.get("/invite/not-a-token", e.jonas), 404, "expired, was already used, or does not exist")

	// Remove Jonas.
	w = e.post("/r/"+slug+"/members/"+e.jonas.ID+"/remove", e.alex, url.Values{})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("remove: %d", w.Code)
	}
	expect(t, e.get("/r/"+slug, e.jonas), 404)

	// Mina leaves.
	if w := e.post("/r/"+slug+"/leave", e.mina, url.Values{}); w.Code != http.StatusSeeOther {
		t.Fatalf("leave: %d", w.Code)
	}
	expect(t, e.get("/r/"+slug, e.mina), 404)

	// Delete: the typed name is compared on the server.
	expect(t, e.post("/r/"+slug+"/delete", e.alex, url.Values{"confirm": {"wrong"}}), 422, "was not deleted", `aria-invalid="true"`)
	expect(t, e.get("/r/"+slug, e.alex), 200)
	w = e.post("/r/"+slug+"/delete", e.alex, url.Values{"confirm": {slug}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("delete: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/r/"+slug, e.alex), 404)
}

func TestKeys(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "keys-room")
	expect(t, e.get("/settings/keys", e.alex), 200, "You have no API keys yet.", `data-scopes="rooms:read messages:write tasks:write assets:read assets:write"`, "rooms:create")

	// Agent preset: scopes come from the preset even if the form sends others.
	w := e.post("/settings/keys", e.alex, url.Values{"label": {"fizz-mini"}, "preset": {"agent"}, "scopes": {"rooms:delete"}, "room_mode": {"all"}, "expiry": {"30"}})
	body := expect(t, w, 200, "Key “fizz-mini” created. Copy it now.", "agora_", "@alex/fizz-mini",
		"claude mcp add --transport http agora http://agora.test/mcp", "/docs/agents.md")
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("created key page is cacheable")
	}
	keys, _ := e.st.ListKeys(context.Background(), e.alex.ID)
	if len(keys) != 1 || strings.Join(keys[0].Scopes, ",") != "rooms:read,messages:write,tasks:write,assets:read,assets:write" || keys[0].ExpiresAt == nil {
		t.Fatalf("key = %+v", keys)
	}
	secret := regexp.MustCompile(`agora_[A-Za-z0-9]+`).FindString(body)
	// The secret is never on the list page.
	if strings.Contains(e.get("/settings/keys", e.alex).Body.String(), secret) {
		t.Error("secret shown again")
	}

	// Custom with no scopes, and a room list with no rooms, are refused.
	expect(t, e.post("/settings/keys", e.alex, url.Values{"label": {"empty"}, "preset": {"custom"}}), 422, "choose at least one scope")
	expect(t, e.post("/settings/keys", e.alex, url.Values{"label": {"r"}, "preset": {"read-only"}, "room_mode": {"list"}}), 422, "Choose at least one room")
	expect(t, e.post("/settings/keys", e.alex, url.Values{"label": {"Bad Label!"}, "preset": {"agent"}}), 422, "key-label-error")
	expect(t, e.post("/settings/keys", e.alex, url.Values{"label": {"fizz-mini"}, "preset": {"agent"}}), 422, "already have a live key")

	// Custom with a room allowlist.
	rm, _ := e.st.RoomFor(context.Background(), slug, e.alex.ID)
	expect(t, e.post("/settings/keys", e.alex, url.Values{"label": {"uploader"}, "preset": {"custom"}, "scopes": {"rooms:read", "assets:write"},
		"room_mode": {"list"}, "rooms": {rm.ID}, "mention_policy": {"room"}}), 200, "Key “uploader” created.")
	expect(t, e.get("/settings/keys", e.alex), 200, "Custom", "keys-room", "Read", "anyone in the room may mention it", "2 active")

	// Revoke.
	w = e.post("/settings/keys/"+keys[0].ID+"/revoke", e.alex, url.Values{})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("revoke: %d", w.Code)
	}
	expect(t, e.get("/settings/keys?done=revoked", e.alex), 200, "Key revoked.", "is-revoked", "Revoked ", "1 active")
	// Someone else's key is not found.
	expect(t, e.post("/settings/keys/"+keys[0].ID+"/revoke", e.mina, url.Values{}), 404)

	expect(t, e.get("/settings/activity", e.alex), 200, "key.create", "key.revoke")
}

func TestAdminAndDisabled(t *testing.T) {
	e := newEnv(t)
	expect(t, e.get("/admin/members", e.mina), 404)
	expect(t, e.get("/admin/members", e.alex), 200, "Mina Okafor", "Jonas Weber", "Disable member")
	if w := e.post("/admin/members/"+e.mina.ID+"/status", e.alex, url.Values{"status": {"disabled"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("disable: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/admin/members?done=disabled", e.alex), 200, "Member disabled.", "Enable")
	expect(t, e.get("/rooms/new", e.mina), 403, "This account is disabled in Agora.")
	expect(t, e.post("/admin/members/"+e.alex.ID+"/status", e.mina, url.Values{"status": {"disabled"}}), 403)
	if w := e.post("/admin/members/"+e.mina.ID+"/status", e.alex, url.Values{"status": {"active"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("enable: %d", w.Code)
	}
	expect(t, e.get("/rooms/new", e.mina), 200)
}

func TestStatic(t *testing.T) {
	e := newEnv(t)
	body := expect(t, e.get("/", store.Member{}), 200)
	m := regexp.MustCompile(`/static/css/agora\.css\?v=([0-9a-f]+)`).FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no fingerprinted stylesheet link")
	}
	w := e.get("/static/css/agora.css?v="+m[1], store.Member{})
	expect(t, w, 200, ".msg-list")
	if !strings.Contains(w.Header().Get("Cache-Control"), "immutable") || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/css") {
		t.Errorf("headers %v", w.Header())
	}
	w = e.get("/static/js/agora.js?v="+m[1], store.Member{})
	expect(t, w, 200, "'use strict'")
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") {
		t.Errorf("js type %q", w.Header().Get("Content-Type"))
	}
	if w := e.get("/static/fonts/archivo-variable-latin.woff2", store.Member{}); w.Code != 200 || w.Header().Get("Content-Type") != "font/woff2" {
		t.Errorf("font: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	for _, p := range []string{"/static/", "/static/../embed.go", "/static/templates/layout.html", "/static/nope.css"} {
		if w := e.get(p, store.Member{}); w.Code == 200 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

// TestPagesHaveNoInlineCode renders every page and checks the CSP holds: no
// inline scripts, event handlers or style attributes.
func TestPagesHaveNoInlineCode(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "csp")
	w := e.post("/r/"+slug+"/messages", e.alex, url.Values{"body": {"hello"}})
	mid := strings.TrimPrefix(w.Header().Get("Location"), "/r/"+slug+"#m-")
	e.post("/r/"+slug+"/team", e.alex, url.Values{"action": {"create"}})
	// The team instruction's banner (0048) is on the room and team pages.
	e.post("/teams/"+slug+"/instruction", e.alex, url.Values{"text": {"Pause by 19:00."}, "pause_new_work_at": {"2026-01-01T19:00"}})
	pages := []string{"/r/" + slug, "/r/" + slug + "/t/" + mid, "/r/" + slug + "/tasks", "/r/" + slug + "/pins", "/r/" + slug + "/settings", "/teams", "/teams/" + slug,
		"/settings/keys", "/settings/activity", "/admin/members", "/rooms/new", "/agents", "/agents/activity", "/agents/runners", "/agents/new", "/settings/profile", "/notifications", "/jump?q=csp"}
	bad := regexp.MustCompile(`(?i)<script>|<script [^>]*>[^<]|\son[a-z]+=|\sstyle=|javascript:`)
	for _, p := range pages {
		body := expect(t, e.get(p, e.alex), 200)
		if m := bad.FindString(body); m != "" {
			t.Errorf("%s contains %q", p, m)
		}
		if !strings.Contains(body, `<main class="main" id="main">`) || !strings.Contains(body, `class="skip-link"`) {
			t.Errorf("%s lacks the app frame landmarks", p)
		}
	}
	// Signed-out pages: the landing page and the documentation (0054; every
	// page of it in TestDocsPagesHaveNoInlineCode).
	for _, p := range []string{"/", "/docs", "/docs/getting-started", "/docs/pipeline-setup"} {
		body := expect(t, e.get(p, store.Member{}), 200)
		if m := bad.FindString(body); m != "" {
			t.Errorf("%s contains %q", p, m)
		}
	}
}

// iconBtnTag matches the opening tag of an icon-only control.
var iconBtnTag = regexp.MustCompile(`<(?:a|button|label)\s[^>]*class="(?:[^"]*\s)?icon-btn(?:\s[^"]*)?"[^>]*>`)

// TestIconButtonsHaveTitles checks every icon-only control carries a title,
// so hovering it shows what it does (issue 0017): an aria-label alone is read
// by screen readers but never shown. It scans the template sources, the
// script that builds the composer's remove buttons, and the rendered pages.
func TestIconButtonsHaveTitles(t *testing.T) {
	check := func(where, html string) int {
		tags := iconBtnTag.FindAllString(html, -1)
		for _, tag := range tags {
			if !strings.Contains(tag, ` title="`) {
				t.Errorf("%s: icon button without a title: %s", where, tag)
			}
		}
		return len(tags)
	}
	names, err := fs.Glob(webroot.Files, "templates/*.html")
	if err != nil || len(names) == 0 {
		t.Fatalf("templates: %v %v", names, err)
	}
	seen := 0
	for _, name := range names {
		b, err := fs.ReadFile(webroot.Files, name)
		if err != nil {
			t.Fatal(err)
		}
		seen += check(name, string(b))
	}
	if seen < 10 {
		t.Errorf("found only %d icon buttons in the templates; is the pattern stale?", seen)
	}
	js, err := fs.ReadFile(webroot.Files, "static/js/agora.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), "btn.title = 'Remove ' + name;") {
		t.Error("agora.js: the composer's remove-file button has no title")
	}

	e := newEnv(t)
	slug := e.createRoom(e.alex, "tips")
	w := e.post("/r/"+slug+"/messages", e.alex, url.Values{"body": {"hello"}})
	mid := strings.TrimPrefix(w.Header().Get("Location"), "/r/"+slug+"#m-")
	e.post("/r/"+slug+"/team", e.alex, url.Values{"action": {"create"}})
	for _, p := range []string{"/r/" + slug, "/r/" + slug + "/t/" + mid, "/r/" + slug + "/tasks", "/r/" + slug + "/pins",
		"/r/" + slug + "/settings", "/teams", "/teams/" + slug, "/settings/keys", "/agents", "/settings/profile"} {
		body := expect(t, e.get(p, e.alex), 200)
		if n := check(p, body); n == 0 {
			t.Errorf("%s: no icon buttons rendered", p)
		}
		if !strings.Contains(body, `aria-label="Sign out" title="Sign out"`) {
			t.Errorf("%s: sign-out button has no tooltip", p)
		}
	}
}

func TestHumanSize(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 2150: "2.1 KB", 319488: "312 KB", 154_000_000: "147 MB"} {
		if got := humanSize(n); got != want {
			t.Errorf("humanSize(%d) = %q, want %q", n, got, want)
		}
	}
	if got := plural(1284, "message", "messages"); got != "1,284 messages" {
		t.Errorf("plural = %q", got)
	}
}

func TestPins(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "notes")
	e.addMember(slug, e.alex, e.mina)
	expect(t, e.get("/r/"+slug+"/pins", e.alex), 200, "Pinned notes", "Nothing is pinned yet", `id="new"`)
	expect(t, e.post("/r/"+slug+"/pins", e.alex, url.Values{"body": {" "}}), 422, "Write the note first.")
	w := e.post("/r/"+slug+"/pins", e.alex, url.Values{"body": {"Deploys happen on **Tuesdays**."}})
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || !strings.Contains(loc, "done=pinned") {
		t.Fatalf("pin note: %d %s", w.Code, loc)
	}
	body := expect(t, e.get("/r/"+slug+"/pins", e.mina), 200, "<strong>Tuesdays</strong>", "Note", "data-pin-count>1<")
	id := regexp.MustCompile(`data-pin-id="([0-9a-f-]+)"`).FindStringSubmatch(body)[1]
	// The room was told, and its messages have Pin buttons.
	chat := expect(t, e.get("/r/"+slug, e.mina), 200, "Pinned a note:", `aria-label="Pin this message"`)
	mid := regexp.MustCompile(`data-id="([0-9a-f-]+)"`).FindStringSubmatch(chat)[1]
	w = e.post("/r/"+slug+"/pins", e.mina, url.Values{"message_id": {mid}, "next": {"/r/" + slug}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("pin message: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/r/"+slug, e.mina), 200, `class="msg-pinned"`, `aria-label="Unpin this message"`)
	expect(t, e.get("/r/"+slug+"/pins", e.alex), 200, "Go to message", "data-pin-count>2<")
	// Edit and unpin the note.
	w = e.post("/r/"+slug+"/pins/"+id, e.mina, url.Values{"body": {"Deploys: Tuesdays and Thursdays."}})
	if loc := w.Header().Get("Location"); !strings.Contains(loc, "done=edited") {
		t.Fatalf("edit: %d %s", w.Code, loc)
	}
	expect(t, e.get("/r/"+slug+"/pins", e.alex), 200, "Tuesdays and Thursdays", "edited")
	w = e.post("/r/"+slug+"/pins/"+id+"/remove", e.alex, nil)
	if loc := w.Header().Get("Location"); !strings.Contains(loc, "done=unpinned") {
		t.Fatalf("unpin: %d %s", w.Code, loc)
	}
	if body := expect(t, e.get(w.Header().Get("Location"), e.alex), 200, "Unpinned."); strings.Contains(body, "Tuesdays and Thursdays.</p>") {
		t.Error("the note is still listed")
	}
}

// TestMoveTasksWeb (0021): the task row's Move form and the team page's
// "Move tasks" card.
func TestMoveTasksWeb(t *testing.T) {
	e := newEnv(t)
	a := e.createRoom(e.alex, "alpha")
	b := e.createRoom(e.alex, "beta")
	e.addMember(a, e.alex, e.mina)
	for _, s := range []string{a, b} {
		if w := e.post("/r/"+s+"/team", e.alex, url.Values{"action": {"create"}}); w.Code != http.StatusSeeOther {
			t.Fatalf("team of %s: %d %s", s, w.Code, clip(w.Body.String()))
		}
	}
	for _, title := range []string{"First", "Second", "Third"} {
		if w := e.post("/r/"+a+"/tasks", e.alex, url.Values{"title": {title}}); w.Code != http.StatusSeeOther {
			t.Fatalf("task: %d %s", w.Code, clip(w.Body.String()))
		}
	}
	// Alex is on both teams and owns alpha: each row offers Move to beta,
	// and the team page offers moving them all. Mina is only on alpha.
	body := expect(t, e.get("/r/"+a+"/tasks", e.alex), 200, `data-task-board="`, "Move to team", `<option value="`+b+`">`)
	id := regexp.MustCompile(`data-task-id="([0-9a-f-]+)"`).FindStringSubmatch(body)[1]
	expect(t, e.get("/teams/"+a, e.alex), 200, "Move tasks to another team", `action="/teams/`+a+`/move"`, `data-live="1"`, `data-page="team"`)
	body = expect(t, e.get("/r/"+a+"/tasks", e.mina), 200, "First")
	if strings.Contains(body, "Move to team") {
		t.Error("Mina, on one team, is offered a move")
	}
	expect(t, e.post("/tasks/"+id+"/move", e.mina, url.Values{"team": {b}}), 403)

	w := e.post("/tasks/"+id+"/move", e.alex, url.Values{"team": {b}, "next": {"/r/" + a + "/tasks"}})
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || loc != "/r/"+a+"/tasks?done=moved" {
		t.Fatalf("move: %d %s %s", w.Code, loc, clip(w.Body.String()))
	}
	expect(t, e.get("/r/"+a+"/tasks?done=moved", e.alex), 200, "Task moved.")
	body = expect(t, e.get("/r/"+b+"/tasks", e.alex), 200, "#"+b)
	if n := strings.Count(body, `<li class="task-row`); n != 1 {
		t.Fatalf("beta has %d tasks", n)
	}
	expect(t, e.get("/r/"+b, e.alex), 200, "Moved here from team")

	// Move the rest from the team page, then alpha has none left.
	expect(t, e.post("/teams/"+a+"/move", e.alex, url.Values{"team": {""}}), 422, "Choose a team to move the tasks to.")
	w = e.post("/teams/"+a+"/move", e.alex, url.Values{"team": {b}, "status": {"open"}})
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || loc != "/teams/"+a+"?done=tasks-moved" {
		t.Fatalf("bulk move: %d %s %s", w.Code, loc, clip(w.Body.String()))
	}
	expect(t, e.get("/teams/"+b, e.alex), 200, "Second", "Third", "First", "Move tasks to another team")
	body = expect(t, e.get("/teams/"+a, e.alex), 200, "No tasks yet.")
	if strings.Contains(body, "Move tasks to another team") {
		t.Error("move card offered with no tasks to move")
	}
}

// Away notifications (0027): the profile card and a room's mute.
func TestNotificationSettingsWeb(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "notify")
	e.addMember(slug, e.alex, e.mina)

	expect(t, e.get("/settings/profile", e.mina), 200, "Notifications", `action="/settings/profile/notifications"`,
		`value="mentions_and_dms" checked`, `<option value="18" selected>18:00</option>`, "data-notify-tz", "This server has no email set up")
	w := e.post("/settings/profile/notifications", e.mina, url.Values{"notify_level": {"all"}, "hide_previews": {"1"}, "email_hour": {"7"}, "timezone": {"Europe/Berlin"}})
	if w.Code != http.StatusSeeOther || !strings.HasSuffix(w.Header().Get("Location"), "#p-notify") {
		t.Fatalf("save: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/settings/profile?done=notify", e.mina), 200, `value="all" checked`, `name="hide_previews" value="1" checked`,
		`<option value="7" selected>07:00</option>`, `value="Europe/Berlin"`, "New messages notify you at this level")
	expect(t, e.post("/settings/profile/notifications", e.mina, url.Values{"notify_level": {"loud"}, "email_hour": {"7"}}), 400)

	expect(t, e.get("/r/"+slug+"/settings", e.mina), 200, `id="s-notify"`, "Mute this room")
	if w := e.post("/r/"+slug+"/mute", e.mina, url.Values{"muted": {"1"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("mute: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/r/"+slug+"/settings", e.mina), 200, "Muted for you", "Unmute")
	// Every signed-in page tells the script to report presence and clear.
	expect(t, e.get("/r/"+slug, e.mina), 200, `data-notify="1"`)
}

// linkRepo records remote as the room's repository, as a runner's report
// of its project folder does (0128).
func (e *env) linkRepo(slug, remote string) {
	e.t.Helper()
	ctx := context.Background()
	var id string
	if err := e.st.Pool.QueryRow(ctx, `SELECT id FROM rooms WHERE slug = $1`, slug).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.SetRoomRepo(ctx, id, &store.RoomRepo{Remote: remote, Branch: "main"}); err != nil {
		e.t.Fatal(err)
	}
}
