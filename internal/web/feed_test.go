package web

// The notifications feed in the web UI (issue 0030): the bell and its
// count, the panel's markup, the /notifications page and its list
// partial, opening a room reading its entry, and Mark all read.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

func TestFeedWeb(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	slug := e.createRoom(e.alex, "studio")
	e.addMember(slug, e.alex, e.mina)
	other := e.createRoom(e.alex, "garden")
	e.addMember(other, e.alex, e.mina)

	roomTag := func(s string) string { return `<span class="truncate">` + s + `</span>` }
	// Nothing yet: the bell has no number, the page says so.
	body := expect(t, e.get("/settings/keys", e.mina), 200, `id="feed-bell"`, `href="/notifications"`, `title="Notifications"`,
		`aria-label="Notifications"`, `data-feed-panel`, `data-feed-announce`, `aria-live="polite"`)
	if strings.Contains(body, `aria-label="Notifications, `) {
		t.Fatal("bell counts with nothing unread")
	}
	expect(t, e.get("/notifications", e.mina), 200, "Nothing new.", `aria-current="page"`)

	// Alex posts in both rooms; one message is untrusted markup.
	e.post("/r/"+slug+"/messages", e.alex, url.Values{"body": {"hello @mina <script>alert(1)</script>"}})
	e.post("/r/"+slug+"/messages", e.alex, url.Values{"body": {"second"}})
	e.post("/r/"+other+"/messages", e.alex, url.Values{"body": {"over here"}})
	body = expect(t, e.get("/settings/keys", e.mina), 200, `aria-label="Notifications, 2 unread"`, `data-feed-count>2</span>`)
	body = expect(t, e.get("/notifications", e.mina), 200, roomTag(slug), roomTag(other), "2 new messages", "1 new message", "mentioned you",
		"Alex Rivera", "Mark all read", `action="/notifications/read-all"`, `data-feed-page`)
	if strings.Contains(body, "<script>alert") {
		t.Fatal("a message's markup reached the page unescaped")
	}
	// Newest first.
	if strings.Index(body, roomTag(other)) > strings.Index(body, roomTag(slug)) {
		t.Fatal("entries not newest first")
	}
	// The list alone, for the panel and live updates.
	w := e.get("/notifications/list", e.mina)
	part := expect(t, w, 200, `class="feed-list"`, `data-feed-id=`)
	if strings.Contains(part, "<html") || w.Header().Get("X-Feed-Unread") != "2" {
		t.Fatalf("partial: %q %s", w.Header().Get("X-Feed-Unread"), clip(part))
	}
	expect(t, e.get("/notifications?unread=1", e.mina), 200, `href="/notifications?unread=1" aria-current="true"`)

	// Opening the room reads its entry; it stays, as read.
	expect(t, e.get("/r/"+slug, e.mina), 200)
	body = expect(t, e.get("/notifications", e.mina), 200, `feed-entry is-read is-mention`, `data-hide-at=`, ">Read<")
	if n, _ := e.st.FeedUnread(ctx, e.mina.ID); n != 1 {
		t.Fatalf("unread after visiting: %d", n)
	}
	if strings.Contains(expect(t, e.get("/notifications?unread=1", e.mina), 200), roomTag(slug)) {
		t.Fatal("the read entry is listed as unread")
	}

	// Mark all read, without script.
	w = e.post("/notifications/read-all", e.mina, url.Values{})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/notifications" {
		t.Fatalf("read-all: %d %q", w.Code, w.Header().Get("Location"))
	}
	if n, _ := e.st.FeedUnread(ctx, e.mina.ID); n != 0 {
		t.Fatalf("unread after Mark all read: %d", n)
	}
	expect(t, e.get("/settings/keys", e.mina), 200, `aria-label="Notifications"`, `data-feed-count hidden>0</span>`)
	// Cross-site posts are refused, as for every form.
	if w := e.req(http.MethodPost, "/notifications/read-all", e.mina, url.Values{}, "https://evil.example"); w.Code == http.StatusSeeOther {
		t.Fatal("read-all accepted a cross-site post")
	}
	// Signed out: sign in first.
	if w := e.get("/notifications", store.Member{}); w.Code == http.StatusOK {
		t.Fatal("signed-out notifications page")
	}
}
