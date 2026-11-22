package api_test

import (
	"bytes"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// publicFixture is two rooms of alex's, one made public, with messages, a
// thread, a pin and a file each; bob is in both.
type publicFixture struct {
	e                   *tu.Env
	alex, bob           store.Member
	open, secret        store.Room
	openMsg, secretMsg  store.Message
	openReply           store.Message
	secretReply         store.Message
	openFile, secretFil store.Asset
	bobKey              string
}

func newPublicFixture(t *testing.T, o tu.Options) *publicFixture {
	t.Helper()
	if o.PublicRatePerMinute == 0 {
		o.PublicRatePerMinute = 100000
	}
	e := tu.NewEnv(t, o)
	f := &publicFixture{e: e, alex: e.Member("alex"), bob: e.Member("bob")}
	f.open = e.Room(f.alex, "open-house", f.bob)
	f.secret = e.Room(f.alex, "back-office", f.bob)
	a := e.As(f.alex)
	f.openFile = a.Upload(f.open.Slug, "notes.txt", "text/plain", []byte("open launch notes"))
	f.secretFil = a.Upload(f.secret.Slug, "codes.txt", "text/plain", []byte("secret launch codes"))
	f.openMsg = a.Post(f.open.Slug, "The launch is on Friday", map[string]any{"attachments": []string{f.openFile.ID}})
	f.secretMsg = a.Post(f.secret.Slug, "The secret launch password is hunter2", map[string]any{"attachments": []string{f.secretFil.ID}})
	f.openReply = e.As(f.bob).Post(f.open.Slug, "launch reply in the open", map[string]any{"thread_id": f.openMsg.ID})
	f.secretReply = e.As(f.bob).Post(f.secret.Slug, "launch reply in secret", map[string]any{"thread_id": f.secretMsg.ID})
	a.Do("POST", "/api/v1/rooms/"+f.open.Slug+"/pins", map[string]any{"body": "Open decision: launch Friday"}).Expect(t, http.StatusCreated)
	a.Do("POST", "/api/v1/rooms/"+f.secret.Slug+"/pins", map[string]any{"body": "Secret decision: launch codes rotate"}).Expect(t, http.StatusCreated)
	_, f.bobKey = e.AgentKey(f.bob, "bobbot")
	return f
}

func (f *publicFixture) publish(t *testing.T) {
	t.Helper()
	var out struct {
		Public bool   `json:"public"`
		URL    string `json:"url"`
	}
	f.e.As(f.alex).Do("PUT", "/api/v1/rooms/"+f.open.Slug+"/public", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if !out.Public || out.URL != f.e.URL+"/api/v1/public/rooms/"+f.open.Slug {
		t.Fatalf("publish answered %+v", out)
	}
}

func TestPublicNothingIsPublicByDefault(t *testing.T) {
	f := newPublicFixture(t, tu.Options{})
	anon := f.e.Anon()
	var list struct {
		Rooms []map[string]any `json:"rooms"`
	}
	anon.Do("GET", "/api/v1/public/rooms", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Rooms) != 0 {
		t.Fatalf("rooms public by default: %v", list.Rooms)
	}
	for _, p := range []string{"/rooms/" + f.open.Slug, "/rooms/" + f.open.Slug + "/messages", "/messages/" + f.openMsg.ID, "/assets/" + f.openFile.ID} {
		anon.Do("GET", "/api/v1/public"+p, nil).Expect(t, http.StatusNotFound)
	}
	m := f.e.As(f.bob).Do("GET", "/api/v1/rooms/"+f.open.Slug+"/public", nil).Expect(t, http.StatusOK).Map(t)
	if m["public"] != false {
		t.Fatalf("room state %v", m)
	}
	// The server's own description is always public.
	info := anon.Do("GET", "/api/v1/public", nil).Expect(t, http.StatusOK).Map(t)
	if info["api_version"] != "1" || info["public_rooms"] != float64(0) {
		t.Fatalf("info %v", info)
	}
}

func TestPublicPublishingIsTheOwnersFromABrowser(t *testing.T) {
	f := newPublicFixture(t, tu.Options{})
	e := f.e
	carol := e.Member("carol")
	_, alexKey := e.Key(f.alex, api.KeyRequest{Label: "alexbot", Scopes: []string{"rooms:read", "rooms:manage"}})
	// A key, even the owner's with rooms:manage, cannot publish.
	r := e.Bearer(alexKey).Do("PUT", "/api/v1/rooms/"+f.open.Slug+"/public", nil).Expect(t, http.StatusForbidden)
	if r.ErrCode() != "session_required" {
		t.Fatalf("key publish: %s", r.Body)
	}
	// A member who is not the owner cannot; a stranger gets 404.
	if r := e.As(f.bob).Do("PUT", "/api/v1/rooms/"+f.open.Slug+"/public", nil).Expect(t, http.StatusForbidden); r.ErrCode() != "owner_only" {
		t.Fatalf("member publish: %s", r.Body)
	}
	e.As(carol).Do("PUT", "/api/v1/rooms/"+f.open.Slug+"/public", nil).Expect(t, http.StatusNotFound)
	e.Anon().Do("GET", "/api/v1/public/rooms/"+f.open.Slug, nil).Expect(t, http.StatusNotFound)

	f.publish(t)
	// The room is told.
	var msgs struct {
		Messages []store.Message `json:"messages"`
	}
	e.As(f.bob).Do("GET", "/api/v1/rooms/"+f.open.Slug+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &msgs)
	last := msgs.Messages[len(msgs.Messages)-1]
	if !strings.Contains(last.Body, "Made this room public") {
		t.Fatalf("no notice: %q", last.Body)
	}
	e.Anon().Do("GET", "/api/v1/public/rooms/"+f.open.Slug, nil).Expect(t, http.StatusOK)

	// The owner's key may make it private again: that only narrows.
	m := e.Bearer(alexKey).Do("DELETE", "/api/v1/rooms/"+f.open.Slug+"/public", nil).Expect(t, http.StatusOK).Map(t)
	if m["public"] != false {
		t.Fatalf("unpublish %v", m)
	}
	e.Anon().Do("GET", "/api/v1/public/rooms/"+f.open.Slug, nil).Expect(t, http.StatusNotFound)
	e.Anon().Do("GET", "/api/v1/public/messages/"+f.openMsg.ID, nil).Expect(t, http.StatusNotFound)
	e.Anon().Do("GET", "/api/v1/public/assets/"+f.openFile.ID+"/content", nil).Expect(t, http.StatusNotFound)
	// bob's agent key lacks rooms:manage.
	e.Bearer(f.bobKey).Do("DELETE", "/api/v1/rooms/"+f.open.Slug+"/public", nil).Expect(t, http.StatusForbidden)
}

func TestPublicReadsShowOnlyPublicData(t *testing.T) {
	f := newPublicFixture(t, tu.Options{})
	e := f.e
	f.publish(t)
	anon := e.Anon()
	base := "/api/v1/public"

	r := anon.Do("GET", base+"/rooms", nil).Expect(t, http.StatusOK)
	if cc := r.Header.Get("Cache-Control"); !strings.HasPrefix(cc, "public") {
		t.Errorf("Cache-Control %q", cc)
	}
	if r.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("no CORS")
	}
	var list struct {
		Rooms []struct {
			Slug string `json:"slug"`
		} `json:"rooms"`
	}
	r.JSON(t, &list)
	if len(list.Rooms) != 1 || list.Rooms[0].Slug != f.open.Slug {
		t.Fatalf("public rooms %+v", list.Rooms)
	}

	var page struct {
		Messages []map[string]any `json:"messages"`
	}
	r = anon.Do("GET", base+"/rooms/"+f.open.Slug+"/messages", nil).Expect(t, http.StatusOK)
	r.JSON(t, &page)
	found := false
	for _, m := range page.Messages {
		if m["id"] == f.openMsg.ID {
			found = true
			atts, _ := m["attachments"].([]any)
			if len(atts) != 1 {
				t.Fatalf("attachments %v", m["attachments"])
			}
		}
	}
	if !found {
		t.Fatalf("message missing: %s", r.Body)
	}

	thread := anon.Do("GET", base+"/messages/"+f.openReply.ID+"/thread", nil).Expect(t, http.StatusOK)
	if !bytes.Contains(thread.Body, []byte("launch reply in the open")) || !bytes.Contains(thread.Body, []byte(f.openMsg.ID)) {
		t.Fatalf("thread %s", thread.Body)
	}
	anon.Do("GET", base+"/rooms/"+f.open.Slug+"/messages?thread="+f.openMsg.ID, nil).Expect(t, http.StatusOK)
	pins := anon.Do("GET", base+"/rooms/"+f.open.Slug+"/pins", nil).Expect(t, http.StatusOK)
	files := anon.Do("GET", base+"/rooms/"+f.open.Slug+"/assets", nil).Expect(t, http.StatusOK)
	meta := anon.Do("GET", base+"/assets/"+f.openFile.ID, nil).Expect(t, http.StatusOK)
	body := anon.Do("GET", base+"/assets/"+f.openFile.ID+"/content", nil).Expect(t, http.StatusOK)
	if string(body.Body) != "open launch notes" || body.Header.Get("Content-Disposition") == "" || body.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("download %q %v", body.Body, body.Header)
	}

	// Nothing private comes along: no member ids or emails, no key labels,
	// nothing from the other room.
	for name, b := range map[string][]byte{"rooms": r.Body, "thread": thread.Body, "pins": pins.Body, "files": files.Body, "meta": meta.Body} {
		for _, leak := range []string{f.alex.ID, f.bob.ID, "@example.test", "bobbot", f.secret.Slug, f.secret.ID, "hunter2", "codes.txt", `"owner_id"`, `"uploader_id"`, `"room_id"`, `"bytes_used"`, `"members"`, `"email"`, `"via"`, `"avatar"`} {
			if bytes.Contains(b, []byte(leak)) {
				t.Errorf("%s leaks %q: %s", name, leak, b)
			}
		}
	}

	// Search sees the public room only.
	s := anon.Do("GET", base+"/search?q=launch", nil).Expect(t, http.StatusOK)
	var res struct {
		Results []struct {
			Room string `json:"room"`
			Kind string `json:"kind"`
		} `json:"results"`
	}
	s.JSON(t, &res)
	if len(res.Results) == 0 {
		t.Fatalf("search found nothing: %s", s.Body)
	}
	for _, x := range res.Results {
		if x.Room != f.open.Slug {
			t.Errorf("search result from %s", x.Room)
		}
	}
	if bytes.Contains(s.Body, []byte("hunter2")) || bytes.Contains(s.Body, []byte("codes")) || bytes.Contains(s.Body, []byte(f.alex.ID)) {
		t.Fatalf("search leaks: %s", s.Body)
	}
	anon.Do("GET", base+"/search?q=launch&kind=task", nil).Expect(t, http.StatusBadRequest)
	anon.Do("GET", base+"/search?q=launch+team:anything", nil).Expect(t, http.StatusBadRequest)
}

// TestPublicPrivateIsIndistinguishable: everything private answers exactly
// as something that never existed, whoever asks.
func TestPublicPrivateIsIndistinguishable(t *testing.T) {
	f := newPublicFixture(t, tu.Options{})
	e := f.e
	f.publish(t)
	const missing = "00000000-0000-4000-8000-000000000000"
	base := "/api/v1/public"
	esc := url.QueryEscape
	pairs := [][2]string{
		{"/rooms/" + f.secret.Slug, "/rooms/no-such-room"},
		{"/rooms/" + f.secret.ID, "/rooms/" + missing},
		{"/rooms/" + f.secret.Slug + "/messages", "/rooms/no-such-room/messages"},
		{"/rooms/" + f.secret.Slug + "/pins", "/rooms/no-such-room/pins"},
		{"/rooms/" + f.secret.Slug + "/assets", "/rooms/no-such-room/assets"},
		{"/messages/" + f.secretMsg.ID, "/messages/" + missing},
		{"/messages/" + f.secretReply.ID + "/thread", "/messages/" + missing + "/thread"},
		{"/messages/" + f.secretMsg.ID, "/messages/not-a-uuid"},
		{"/assets/" + f.secretFil.ID, "/assets/" + missing},
		{"/assets/" + f.secretFil.ID + "/content", "/assets/" + missing + "/content"},
		{"/assets/" + f.secretFil.ID + "/content/thumb", "/assets/" + missing + "/content/thumb"},
		{"/search?q=launch&room=" + esc(f.secret.Slug), "/search?q=launch&room=no-such-room"},
		{"/search?q=" + esc("launch in:#"+f.secret.Slug), "/search?q=" + esc("launch in:#no-such-room")},
		// A public room's thread id does not open a private thread.
		{"/rooms/" + f.open.Slug + "/messages?thread=" + f.secretMsg.ID, "/rooms/" + f.open.Slug + "/messages?thread=" + missing},
	}
	// Credentials change nothing: bob is in the private room, and his key
	// and session are ignored here.
	callers := map[string]*tu.Client{"anon": e.Anon(), "key": e.Bearer(f.bobKey), "session": e.As(f.bob)}
	for who, c := range callers {
		for _, p := range pairs {
			priv := c.Do("GET", base+p[0], nil)
			none := c.Do("GET", base+p[1], nil)
			if priv.Status != none.Status || !bytes.Equal(priv.Body, none.Body) {
				t.Errorf("%s: %s answered %d %s, but %s answered %d %s", who, p[0], priv.Status, priv.Body, p[1], none.Status, none.Body)
			}
			if priv.Status == http.StatusOK && !strings.Contains(p[0], "thread=") {
				t.Errorf("%s: %s is readable", who, p[0])
			}
		}
	}
	// The thread pair answers 200 with no messages for both.
	r := e.Anon().Do("GET", base+"/rooms/"+f.open.Slug+"/messages?thread="+f.secretMsg.ID, nil).Expect(t, http.StatusOK)
	if bytes.Contains(r.Body, []byte("hunter2")) || bytes.Contains(r.Body, []byte("launch reply in secret")) {
		t.Fatalf("thread filter leaks: %s", r.Body)
	}

	// A public room pending deletion is gone at once.
	e.As(f.alex).Do("DELETE", "/api/v1/rooms/"+f.open.Slug+"?confirm="+f.open.Slug, nil).Expect(t, http.StatusAccepted)
	gone := e.Anon().Do("GET", base+"/rooms/"+f.open.Slug, nil)
	never := e.Anon().Do("GET", base+"/rooms/no-such-room", nil)
	if gone.Status != http.StatusNotFound || !bytes.Equal(gone.Body, never.Body) {
		t.Fatalf("deleted public room: %d %s", gone.Status, gone.Body)
	}
	e.Anon().Do("GET", base+"/messages/"+f.openMsg.ID, nil).Expect(t, http.StatusNotFound)
	info := e.Anon().Do("GET", base, nil).Expect(t, http.StatusOK).Map(t)
	if info["public_rooms"] != float64(0) {
		t.Fatalf("deleted room still counted: %v", info)
	}
}

func TestPublicIsReadOnly(t *testing.T) {
	f := newPublicFixture(t, tu.Options{})
	f.publish(t)
	for _, c := range []*tu.Client{f.e.Anon(), f.e.Bearer(f.bobKey), f.e.As(f.bob)} {
		for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
			r := c.Do(m, "/api/v1/public/rooms/"+f.open.Slug+"/messages", map[string]any{"body": "spam"})
			if r.Status != http.StatusMethodNotAllowed || r.ErrCode() != "method_not_allowed" {
				t.Errorf("%s: %d %s", m, r.Status, r.Body)
			}
		}
	}
	var page struct {
		Messages []store.Message `json:"messages"`
	}
	f.e.As(f.alex).Do("GET", "/api/v1/rooms/"+f.open.Slug+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &page)
	for _, m := range page.Messages {
		if m.Body == "spam" {
			t.Fatal("a public write got through")
		}
	}
}

func TestPublicRateLimitPerAddress(t *testing.T) {
	f := newPublicFixture(t, tu.Options{PublicRatePerMinute: 3})
	anon := f.e.Anon()
	from := func(ip string) http.Header { return http.Header{"X-Forwarded-For": {ip}} }
	for i := 0; i < 3; i++ {
		anon.DoHeader("GET", "/api/v1/public/rooms", nil, from("203.0.113.7")).Expect(t, http.StatusOK)
	}
	r := anon.DoHeader("GET", "/api/v1/public/rooms", nil, from("203.0.113.7")).Expect(t, http.StatusTooManyRequests)
	if r.ErrCode() != "rate_limited" || r.Header.Get("Retry-After") == "" {
		t.Fatalf("429 %v %s", r.Header, r.Body)
	}
	// A key does not lift the public limit (credentials are ignored here)...
	f.e.Bearer(f.bobKey).DoHeader("GET", "/api/v1/public/rooms", nil, from("203.0.113.7")).Expect(t, http.StatusTooManyRequests)
	// ...another address has its own allowance...
	anon.DoHeader("GET", "/api/v1/public/rooms", nil, from("198.51.100.9")).Expect(t, http.StatusOK)
	// ...an IPv6 client counts by its /64...
	for i := 0; i < 3; i++ {
		anon.DoHeader("GET", "/api/v1/public", nil, from("2001:db8:1:2::"+string(rune('a'+i)))).Expect(t, http.StatusOK)
	}
	anon.DoHeader("GET", "/api/v1/public", nil, from("2001:db8:1:2::ff")).Expect(t, http.StatusTooManyRequests)
	// ...and the authenticated API is untouched.
	f.e.Bearer(f.bobKey).DoHeader("GET", "/api/v1/rooms", nil, from("203.0.113.7")).Expect(t, http.StatusOK)
}

func TestPublicAuthenticatedAPIUnchanged(t *testing.T) {
	f := newPublicFixture(t, tu.Options{})
	f.publish(t)
	// Publishing a room does not open the authenticated API to strangers.
	carol := f.e.Member("carol")
	f.e.As(carol).Do("GET", "/api/v1/rooms/"+f.open.Slug+"/messages", nil).Expect(t, http.StatusNotFound)
	f.e.Anon().Do("GET", "/api/v1/rooms/"+f.open.Slug+"/messages", nil).Expect(t, http.StatusUnauthorized)
	f.e.Anon().Do("GET", "/api/v1/assets/"+f.openFile.ID+"/content", nil).Expect(t, http.StatusUnauthorized)
	f.e.Bearer(f.bobKey).Do("GET", "/api/v1/rooms/"+f.secret.Slug+"/messages", nil).Expect(t, http.StatusOK)
	m := f.e.Bearer(f.bobKey).Do("GET", "/api/v1/rooms/"+f.open.Slug+"/public", nil).Expect(t, http.StatusOK).Map(t)
	if m["public"] != true {
		t.Fatalf("state %v", m)
	}
}
