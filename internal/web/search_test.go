package web

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

// The search page works as a plain GET form: results with their kind,
// room, author and highlighted snippet, room and kind filters, paging, and
// links that open each result where it lives (0026).
func TestSearchPage(t *testing.T) {
	e := newEnv(t)
	core := e.createRoom(e.alex, "core")
	e.addMember(core, e.alex, e.mina)
	other := e.createRoom(e.alex, "other")
	secret := e.createRoom(e.jonas, "secret")

	var root, reply, msg, hidden store.Message
	post := func(room string, m store.Member, body, thread string, out *store.Message) {
		t.Helper()
		var res struct {
			Message store.Message `json:"message"`
		}
		in := map[string]any{"body": body}
		if thread != "" {
			in["thread_id"] = thread
		}
		if code := e.apiJSON("POST", "/api/v1/rooms/"+room+"/messages", m, in, &res); code != http.StatusCreated {
			t.Fatalf("post %q: %d", body, code)
		}
		if out != nil {
			*out = res.Message
		}
	}
	post(core, e.alex, "The capybara <script>alert(1)</script> migration plan", "", &root)
	post(core, e.mina, "Capybara migration looks fine to me", root.ID, &reply)
	post(other, e.alex, "Capybara elsewhere", "", &msg)
	post(secret, e.jonas, "Capybara secret", "", &hidden)

	// The sidebar has the search box on every app page.
	if w := e.get("/r/"+core, e.alex); !strings.Contains(w.Body.String(), `action="/search"`) || !strings.Contains(w.Body.String(), `name="here" value="core"`) ||
		strings.Contains(w.Body.String(), `name="scope"`) {
		t.Fatalf("no search box in the room: %s", clip(w.Body.String()))
	}
	// No query: just the form.
	if w := e.get("/search", e.alex); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "search-hit") {
		t.Fatalf("empty search: %d", w.Code)
	}

	w := e.get("/search?q=capy", e.alex)
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("search: %d %s", w.Code, clip(body))
	}
	if strings.Count(body, `class="search-hit"`) != 3 || strings.Contains(body, "secret") {
		t.Fatalf("results: %s", clip(body))
	}
	// Escaped, with the match marked.
	if strings.Contains(body, "<script>alert") || !strings.Contains(body, "<mark>capybara</mark>") && !strings.Contains(body, "<mark>Capybara</mark>") {
		t.Fatalf("snippet: %s", clip(body))
	}
	// Links: a message opens its room at it, a reply its thread.
	for _, want := range []string{
		html.EscapeString("/r/core?at=" + root.ID + "#m-" + root.ID),
		html.EscapeString("/r/core/t/" + root.ID + "?at=" + reply.ID + "#tm-" + reply.ID),
		html.EscapeString("/r/other?at=" + msg.ID + "#m-" + msg.ID),
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing link %s in %s", want, clip(body))
		}
	}
	// Room counts, and a room filter link.
	if !strings.Contains(body, "#core</span><span class=\"count\">2</span>") || !strings.Contains(body, "#other</span><span class=\"count\">1</span>") {
		t.Fatalf("room counts: %s", clip(body))
	}
	if w := e.get("/search?q=capy&in=other", e.alex); strings.Count(w.Body.String(), `class="search-hit"`) != 1 {
		t.Fatalf("in=other: %s", clip(w.Body.String()))
	}
	// The sidebar's scope select.
	if w := e.get("/search?q=capy&scope=room:core", e.alex); strings.Count(w.Body.String(), `class="search-hit"`) != 2 {
		t.Fatalf("scope: %s", clip(w.Body.String()))
	}
	// Kind filter and form filters.
	if w := e.get("/search?q=capy&kind=reply", e.alex); strings.Count(w.Body.String(), `class="search-hit"`) != 1 {
		t.Fatalf("kind: %s", clip(w.Body.String()))
	}
	if w := e.get("/search?q=capy&from=mina", e.alex); strings.Count(w.Body.String(), `class="search-hit"`) != 1 {
		t.Fatalf("from: %s", clip(w.Body.String()))
	}
	// A mistake is shown on the form, not a server error.
	if w := e.get("/search?q=capy+is:banana", e.alex); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "is:banana is not a kind") {
		t.Fatalf("bad: %d %s", w.Code, clip(w.Body.String()))
	}
	// Someone else sees only their own rooms.
	if w := e.get("/search?q=capy", e.jonas); strings.Count(w.Body.String(), `class="search-hit"`) != 1 {
		t.Fatalf("jonas: %s", clip(w.Body.String()))
	}

	// Paging: 25 a page, with a next link.
	for i := 0; i < 27; i++ {
		post(other, e.alex, fmt.Sprintf("Lemur note %d", i), "", nil)
	}
	w = e.get("/search?q=lemur&order=newest", e.alex)
	if strings.Count(w.Body.String(), `class="search-hit"`) != 25 || !strings.Contains(w.Body.String(), "Next page") {
		t.Fatalf("page 1: %s", clip(w.Body.String()))
	}
	i := strings.Index(w.Body.String(), "cursor=")
	j := strings.IndexAny(w.Body.String()[i:], `"&`)
	cursor, _ := url.QueryUnescape(html.UnescapeString(w.Body.String()[i+7 : i+j]))
	w = e.get("/search?q=lemur&order=newest&cursor="+url.QueryEscape(cursor), e.alex)
	if strings.Count(w.Body.String(), `class="search-hit"`) != 2 || !strings.Contains(w.Body.String(), "First page") || strings.Contains(w.Body.String(), "Next page") {
		t.Fatalf("page 2: %s", clip(w.Body.String()))
	}
}

// Opening a result loads the messages around it, not the latest page, and
// marks it; a reply opens in its thread with the reply marked (0026).
func TestRoomOpensAtMessage(t *testing.T) {
	e := newEnv(t)
	core := e.createRoom(e.alex, "core")
	var ids []string
	for i := 0; i < 120; i++ {
		var res struct {
			Message store.Message `json:"message"`
		}
		if code := e.apiJSON("POST", "/api/v1/rooms/"+core+"/messages", e.alex, map[string]any{"body": fmt.Sprintf("message number %d", i)}, &res); code != http.StatusCreated {
			t.Fatalf("post: %d", code)
		}
		ids = append(ids, res.Message.ID)
	}
	var reply struct {
		Message store.Message `json:"message"`
	}
	e.apiJSON("POST", "/api/v1/rooms/"+core+"/messages", e.alex, map[string]any{"body": "a reply", "thread_id": ids[10]}, &reply)

	// The latest page does not have message 10.
	if w := e.get("/r/"+core, e.alex); strings.Contains(w.Body.String(), `id="m-`+ids[10]+`"`) {
		t.Fatal("message 10 on the latest page")
	}
	w := e.get("/r/"+core+"?at="+ids[10], e.alex)
	body := w.Body.String()
	if w.Code != http.StatusOK {
		t.Fatalf("at: %d", w.Code)
	}
	if !strings.Contains(body, `class="msg has-actions is-hit" id="m-`+ids[10]+`"`) {
		t.Fatalf("not marked: %s", clip(body))
	}
	// Its neighbours are there, the room's latest message is not, and the
	// list says so: a link to the latest, data-newer for the live stream.
	if !strings.Contains(body, `id="m-`+ids[0]+`"`) || !strings.Contains(body, `id="m-`+ids[30]+`"`) || strings.Contains(body, `id="m-`+ids[119]+`"`) {
		t.Fatalf("window: %s", clip(body))
	}
	if !strings.Contains(body, "data-newer") || !strings.Contains(body, "Jump to the latest messages") {
		t.Fatalf("no way to the latest: %s", clip(body))
	}
	// A reply: its thread is open with the reply marked, and the room
	// around the thread's root.
	w = e.get("/r/"+core+"/t/"+ids[10]+"?at="+reply.Message.ID, e.alex)
	body = w.Body.String()
	if !strings.Contains(body, `is-hit" id="tm-`+reply.Message.ID+`"`) || !strings.Contains(body, `id="m-`+ids[10]+`"`) {
		t.Fatalf("reply: %s", clip(body))
	}
	// Near the end there is nothing newer to jump to.
	if w := e.get("/r/"+core+"?at="+ids[110], e.alex); strings.Contains(w.Body.String(), "data-newer") || !strings.Contains(w.Body.String(), `id="m-`+ids[119]+`"`) {
		t.Fatalf("near the end: %s", clip(w.Body.String()))
	}
	// A message of another room, or nonsense, opens the room as usual.
	if w := e.get("/r/"+core+"?at=nonsense", e.alex); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="m-`+ids[119]+`"`) {
		t.Fatalf("nonsense: %d", w.Code)
	}
}

// A search result for an old reply in a long thread opens the thread at
// it, although the thread panel shows only its latest page of replies
// (0025): the replies up to it, it, and every one after (0026).
func TestSearchOpensOldReply(t *testing.T) {
	e := newEnv(t)
	core := e.createRoom(e.alex, "core")
	var root struct {
		Message store.Message `json:"message"`
	}
	if code := e.apiJSON("POST", "/api/v1/rooms/"+core+"/messages", e.alex, map[string]any{"body": "long thread"}, &root); code != http.StatusCreated {
		t.Fatalf("root: %d", code)
	}
	var replies []string
	for i := 0; i < pageSize+20; i++ {
		var res struct {
			Message store.Message `json:"message"`
		}
		if code := e.apiJSON("POST", "/api/v1/rooms/"+core+"/messages", e.alex, map[string]any{"body": fmt.Sprintf("reply %d", i), "thread_id": root.Message.ID}, &res); code != http.StatusCreated {
			t.Fatalf("reply %d: %d", i, code)
		}
		replies = append(replies, res.Message.ID)
	}
	base := "/r/" + core + "/t/" + root.Message.ID
	// Without ?at= the panel shows the latest page only.
	if body := e.get(base, e.alex).Body.String(); strings.Contains(body, `id="tm-`+replies[5]+`"`) {
		t.Fatal("old reply on the thread's first page")
	}
	body := expect(t, e.get(base+"?at="+replies[5], e.alex), 200, `is-hit" id="tm-`+replies[5]+`"`, `id="tm-`+replies[0]+`"`, `id="tm-`+replies[len(replies)-1]+`"`)
	if strings.Contains(body, "replies_before=") {
		t.Error("offers earlier replies when they are all shown")
	}
	// A hit further in leaves earlier replies to page back to.
	expect(t, e.get(base+"?at="+replies[40], e.alex), 200, `is-hit" id="tm-`+replies[40]+`"`, `id="tm-`+replies[len(replies)-1]+`"`, "replies_before=")
}
