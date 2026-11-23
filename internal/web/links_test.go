package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
)

// Short links to a message and a thread (0074): /m/{id} opens the message
// where it is read, highlighted; /t/{id} opens its thread; someone who can't
// see the room gets a plain not-found. Every message offers "Copy link",
// and the API returns the link of a message it posts.
func TestMessageAndThreadLinks(t *testing.T) {
	e := newEnv(t)
	core := e.createRoom(e.alex, "core")
	e.addMember(core, e.alex, e.mina)

	post := func(m store.Member, body, thread string) (store.Message, string) {
		t.Helper()
		var res struct {
			Message store.Message `json:"message"`
			URL     string        `json:"url"`
		}
		in := map[string]any{"body": body}
		if thread != "" {
			in["thread_id"] = thread
		}
		if code := e.apiJSON("POST", "/api/v1/rooms/"+core+"/messages", m, in, &res); code != http.StatusCreated {
			t.Fatalf("post %q: %d", body, code)
		}
		return res.Message, res.URL
	}
	root, rootURL := post(e.alex, "The plan", "")
	reply, replyURL := post(e.mina, "Looks fine", root.ID)

	// The API hands back the short link, by the short id (0092).
	rootS, replyS := shortid.Of(root.ID), shortid.Of(reply.ID)
	if len(rootS) != 22 || !strings.HasSuffix(rootURL, "/m/"+rootS) || !strings.HasPrefix(rootURL, "http") || !strings.HasSuffix(replyURL, "/m/"+replyS) {
		t.Fatalf("API links: %q %q", rootURL, replyURL)
	}
	// An older link with the UUID moves to the short one.
	for _, p := range []string{"/m/", "/t/"} {
		w := e.get(p+root.ID, e.alex)
		if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != p+rootS {
			t.Fatalf("%s<uuid>: %d %q", p, w.Code, w.Header().Get("Location"))
		}
	}
	// The API reads a message by either id.
	for _, id := range []string{root.ID, rootS} {
		if code := e.apiJSON("GET", "/api/v1/messages/"+id, e.alex, nil, nil); code != http.StatusOK {
			t.Fatalf("GET message by %s: %d", id, code)
		}
	}

	redirect := func(path string, m store.Member) string {
		t.Helper()
		w := e.get(path, m)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("%s: %d, want 303 (%s)", path, w.Code, clip(w.Body.String()))
		}
		return w.Header().Get("Location")
	}
	// A message opens its room at it; a reply opens its thread at it.
	if got, want := redirect("/m/"+rootS, e.alex), "/r/core?at="+root.ID+"#m-"+root.ID; got != want {
		t.Fatalf("/m/root -> %q, want %q", got, want)
	}
	if got, want := redirect("/m/"+replyS, e.mina), "/r/core/t/"+root.ID+"?at="+reply.ID+"#tm-"+reply.ID; got != want {
		t.Fatalf("/m/reply -> %q, want %q", got, want)
	}
	// A thread link, from the root or from any reply in it.
	for _, id := range []string{rootS, replyS} {
		if got, want := redirect("/t/"+id, e.alex), "/r/core/t/"+root.ID; got != want {
			t.Fatalf("/t/%s -> %q, want %q", id, got, want)
		}
	}
	// Where the link lands, the message is highlighted.
	if body := e.get("/r/core?at="+root.ID, e.alex).Body.String(); !strings.Contains(body, `is-hit" id="m-`+root.ID) {
		t.Fatalf("the linked message is not highlighted: %s", clip(body))
	}

	// Not in the room, or no such message: not found, and no room name.
	for _, path := range []string{"/m/" + rootS, "/t/" + rootS, "/m/nope", "/t/nope", "/m/" + shortid.Of("0b6f3c1e-6a43-4c55-9a43-7b1f0f1f9a01")} {
		w := e.get(path, e.jonas)
		if w.Code != http.StatusNotFound || strings.Contains(w.Header().Get("Location"), "core") {
			t.Fatalf("%s for an outsider: %d %q", path, w.Code, w.Header().Get("Location"))
		}
	}

	// Copy link on every message, replies included, and on the thread.
	room := e.get("/r/core", e.alex).Body.String()
	if !strings.Contains(room, `href="/m/`+rootS+`" data-copy-link`) {
		t.Fatalf("no Copy link on the message: %s", clip(room))
	}
	thread := e.get("/r/core/t/"+root.ID, e.alex).Body.String()
	for _, want := range []string{`href="/m/` + replyS + `" data-copy-link`, `href="/t/` + rootS + `" data-copy-link aria-label="Copy link to this thread"`} {
		if !strings.Contains(thread, want) {
			t.Fatalf("thread page lacks %s: %s", want, clip(thread))
		}
	}
}

// Every page names the build that rendered it, for the stale-tab check
// (0080).
func TestPagesNameTheirBuild(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/search", "/r/" + e.createRoom(e.alex, "core")} {
		if body := e.get(path, e.alex).Body.String(); !strings.Contains(body, `<meta name="agora-build" content="test-build">`) {
			t.Fatalf("%s has no build meta: %s", path, clip(body))
		}
	}
}
