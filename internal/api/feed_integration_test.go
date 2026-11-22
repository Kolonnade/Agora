package api_test

// The notifications feed (issue 0030): entries only when not viewing the
// room, grouped per room, own messages and notices left out, mutes with
// the mention exception, read on visit (on every device), the 10-minute
// disappearance, Mark all read, and who may use it.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type feedOut struct {
	Entries []struct {
		ID              int64  `json:"id"`
		Room            string `json:"room"`
		RoomID          string `json:"room_id"`
		Count           int    `json:"count"`
		FirstMessageID  string `json:"first_message_id"`
		LastMessageID   string `json:"last_message_id"`
		Preview         string `json:"preview"`
		URL             string `json:"url"`
		Read            bool   `json:"read"`
		Mentioned       bool   `json:"mentioned"`
		Assigned        bool   `json:"assigned"`
		Replied         bool   `json:"replied"`
		ThreadID        string `json:"thread_id"`
		ThreadMessageID string `json:"thread_message_id"`
		Senders         []struct {
			Handle string `json:"handle"`
		} `json:"senders"`
	} `json:"entries"`
	Unread     int    `json:"unread"`
	NextBefore string `json:"next_before"`
}

func feedOf(t *testing.T, c *tu.Client, query string) feedOut {
	t.Helper()
	var out feedOut
	c.Do("GET", "/api/v1/feed"+query, nil).Expect(t, http.StatusOK).JSON(t, &out)
	return out
}

// viewing reports a visible page showing room's chat for m, as the page's
// socket does.
func viewing(t *testing.T, e *tu.Env, m store.Member, roomID string, visible bool) string {
	t.Helper()
	conn := store.NewUUID()
	if err := e.Store.SetPresenceIn(context.Background(), conn, m.ID, roomID, visible); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestFeedOnlyWhenNotViewingTheRoom(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	clk := withClock(e)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	other := e.Room(alex, "Other", blake)
	a, b := e.As(alex), e.As(blake)

	// Blake has the room open in a visible tab: no entry.
	conn := viewing(t, e, blake, rm.ID, true)
	a.Post(rm.Slug, "you're looking at this")
	if f := feedOf(t, b, ""); len(f.Entries) != 0 || f.Unread != 0 {
		t.Fatalf("viewing the room made entries: %+v", f)
	}
	// Viewing another room (active, so no away notification) still makes
	// one for this room.
	if err := e.Store.SetPresenceIn(ctx, conn, blake.ID, other.ID, true); err != nil {
		t.Fatal(err)
	}
	a.Post(rm.Slug, "while you're in #other")
	f := feedOf(t, b, "")
	if len(f.Entries) != 1 || f.Entries[0].Room != rm.Slug || f.Entries[0].Count != 1 || f.Unread != 1 {
		t.Fatalf("not viewing: %+v", f)
	}
	if n := len(pendingFor(t, e, blake)); n != 0 {
		t.Fatalf("active elsewhere still got %d away items", n)
	}
	// The room open in a hidden tab isn't viewing it.
	if _, err := e.Pool.Exec(ctx, `UPDATE feed_entries SET read_at = now()`); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.SetPresenceIn(ctx, conn, blake.ID, rm.ID, false); err != nil {
		t.Fatal(err)
	}
	a.Post(rm.Slug, "hidden tab")
	if f := feedOf(t, b, "?unread=1"); len(f.Entries) != 1 {
		t.Fatalf("hidden tab: %+v", f)
	}
	// A visible tab whose heartbeats stopped doesn't count either.
	if err := e.Store.SetPresenceIn(ctx, conn, blake.ID, rm.ID, true); err != nil {
		t.Fatal(err)
	}
	a.Post(rm.Slug, "still looking")
	if f := feedOf(t, b, "?unread=1"); f.Entries[0].Count != 1 {
		t.Fatalf("viewing again extended the entry: %+v", f.Entries[0])
	}
	clk.add(store.PresenceTTL + time.Second)
	a.Post(rm.Slug, "gone quiet")
	if f := feedOf(t, b, "?unread=1"); f.Entries[0].Count != 2 {
		t.Fatalf("missed heartbeat: %+v", f.Entries[0])
	}
	// A room id that isn't one is ignored (the page sends it).
	if err := e.Store.SetPresenceIn(ctx, conn, blake.ID, "not-a-uuid", true); err != nil {
		t.Fatal(err)
	}
}

func TestFeedGroupsPerRoom(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	clk := withClock(e)
	alex, blake, casey := e.Member("alex"), e.Member("blake"), e.Member("casey")
	rm := e.Room(alex, "Studio", blake, casey)
	two := e.Room(casey, "Garden", blake)
	a, b, c := e.As(alex), e.As(blake), e.As(casey)

	first := a.Post(rm.Slug, "one")
	clk.add(time.Second)
	c.Post(rm.Slug, "two")
	clk.add(time.Second)
	last := a.Post(rm.Slug, "**three**, with   markdown")
	f := feedOf(t, b, "")
	if len(f.Entries) != 1 {
		t.Fatalf("three messages in one room: %d entries", len(f.Entries))
	}
	en := f.Entries[0]
	if en.Count != 3 || en.FirstMessageID != first.ID || en.LastMessageID != last.ID || en.Read {
		t.Fatalf("entry %+v", en)
	}
	if len(en.Senders) != 2 || en.Senders[0].Handle != "alex" || en.Senders[1].Handle != "casey" {
		t.Fatalf("senders, newest first: %+v", en.Senders)
	}
	if en.Preview != "three, with markdown" {
		t.Fatalf("preview %q", en.Preview)
	}
	if en.URL != "/r/"+rm.Slug+"?at="+first.ID+"#m-"+first.ID {
		t.Fatalf("link to the first unread message: %q", en.URL)
	}
	// Another room: its own entry, newest first.
	clk.add(time.Second)
	c.Post(two.Slug, "over here")
	f = feedOf(t, b, "")
	if len(f.Entries) != 2 || f.Entries[0].Room != two.Slug || f.Entries[1].Room != rm.Slug || f.Unread != 2 {
		t.Fatalf("two rooms: %+v", f)
	}
	// More in the first room moves it back to the top, still one entry.
	clk.add(time.Second)
	a.Post(rm.Slug, "four")
	f = feedOf(t, b, "")
	if len(f.Entries) != 2 || f.Entries[0].Room != rm.Slug || f.Entries[0].Count != 4 {
		t.Fatalf("updated, not added: %+v", f)
	}
	// Paging: one at a time.
	p1 := feedOf(t, b, "?limit=1")
	if len(p1.Entries) != 1 || p1.NextBefore == "" {
		t.Fatalf("page 1 %+v", p1)
	}
	p2 := feedOf(t, b, "?limit=1&before="+p1.NextBefore)
	if len(p2.Entries) != 1 || p2.Entries[0].Room != two.Slug {
		t.Fatalf("page 2 %+v", p2)
	}
	b.Do("GET", "/api/v1/feed?before=nonsense", nil).Expect(t, http.StatusBadRequest)

	// Once read, the next message starts a new stretch.
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/read", map[string]any{"seq": 1 << 30}).Expect(t, http.StatusNoContent)
	clk.add(time.Second)
	five := a.Post(rm.Slug, "five")
	f = feedOf(t, b, "")
	if len(f.Entries) != 3 || f.Entries[0].Count != 1 || f.Entries[0].FirstMessageID != five.ID || f.Entries[0].Read {
		t.Fatalf("a new stretch after reading: %+v", f)
	}
	if f.Entries[1].Room != rm.Slug || !f.Entries[1].Read || f.Entries[1].Count != 4 || f.Entries[2].Read {
		t.Fatalf("the read stretch stays, as read: %+v", f.Entries)
	}
}

func TestFeedLeavesOutOwnMessagesNoticesAndAgents(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	withClock(e)
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Studio", blake)
	b := e.As(brennan)
	elliot := createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude", "scopes": agentScopesWithPrefs})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)

	// Own messages, also through the person's own key.
	b.Post(rm.Slug, "mine")
	_, sec := e.AgentKey(brennan, "cli")
	e.Bearer(sec).Post(rm.Slug, "posted by brennan's script")
	if f := feedOf(t, b, ""); len(f.Entries) != 0 {
		t.Fatalf("own messages made entries: %+v", f)
	}
	f := feedOf(t, e.As(blake), "")
	if len(f.Entries) != 1 || f.Entries[0].Count != 2 {
		t.Fatalf("blake: %+v", f)
	}
	e.As(blake).Do("POST", "/api/v1/feed/read-all", nil).Expect(t, http.StatusOK)

	// A pin notice wakes nobody and makes no entry.
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/pins", map[string]any{"body": "Billing uses Postgres."}).Expect(t, http.StatusCreated)
	if f := feedOf(t, e.As(blake), "?unread=1"); len(f.Entries) != 0 {
		t.Fatalf("a pin notice made an entry: %+v", f)
	}
	// Agents never get entries.
	var n int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM feed_entries WHERE member_id = $1`, elliot.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("agent entries %d %v", n, err)
	}
	// ...and can't read or change their owner's feed.
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	b.Post(rm.Slug, "@elliot hello")
	cl := claim(t, e.Bearer(rs))
	if cl == nil {
		t.Fatal("no run")
	}
	tok := e.Bearer(cl.Run.Token)
	for _, r := range []struct{ method, path string }{{"GET", "/api/v1/feed"}, {"POST", "/api/v1/feed/read"}, {"POST", "/api/v1/feed/read-all"}} {
		res := tok.Do(r.method, r.path, map[string]any{"room": rm.Slug})
		res.Expect(t, http.StatusForbidden)
		if !strings.Contains(string(res.Body), "people_only") {
			t.Errorf("%s %s: %s", r.method, r.path, res.Body)
		}
	}
	// A person's own key may use it (rooms:read).
	_, ro := e.Key(blake, api.KeyRequest{Label: "ro", Scopes: []string{"rooms:read"}})
	e.Bearer(ro).Do("GET", "/api/v1/feed", nil).Expect(t, http.StatusOK)
}

func TestFeedMutedRoomsKeepMentions(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	withClock(e)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	a, b := e.As(alex), e.As(blake)
	b.Do("PUT", "/api/v1/rooms/"+rm.Slug+"/mute", map[string]bool{"muted": true}).Expect(t, http.StatusOK)
	a.Post(rm.Slug, "plain message in a muted room")
	if f := feedOf(t, b, ""); len(f.Entries) != 0 {
		t.Fatalf("muted room made an entry: %+v", f)
	}
	m := a.Post(rm.Slug, "@blake this one matters")
	f := feedOf(t, b, "")
	if len(f.Entries) != 1 || !f.Entries[0].Mentioned || f.Entries[0].FirstMessageID != m.ID || f.Entries[0].Count != 1 {
		t.Fatalf("mention in a muted room: %+v", f)
	}
	// A reply in a muted room is not a mention: no entry, no change.
	root := b.Post(rm.Slug, "my thread")
	a.Post(rm.Slug, "a reply", map[string]any{"thread_id": root.ID})
	if f := feedOf(t, b, ""); f.Entries[0].Count != 1 || f.Entries[0].Replied {
		t.Fatalf("reply in a muted room: %+v", f.Entries[0])
	}
}

func TestFeedThreadRepliesAndAssignments(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	withClock(e)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.TeamRoom(alex, "Studio", blake)
	a, b := e.As(alex), e.As(blake)

	root := b.Post(rm.Slug, "my thread")
	reply := a.Post(rm.Slug, "a reply to you", map[string]any{"thread_id": root.ID})
	f := feedOf(t, b, "")
	en := f.Entries[0]
	if !en.Replied || en.ThreadID != root.ID || en.ThreadMessageID != reply.ID {
		t.Fatalf("thread reply: %+v", en)
	}
	if want := "/r/" + rm.Slug + "/t/" + root.ID + "?at=" + reply.ID + "#tm-" + reply.ID; en.URL != want {
		t.Fatalf("thread link %q, want %q", en.URL, want)
	}
	b.Do("POST", "/api/v1/feed/read", map[string]string{"room": rm.Slug}).Expect(t, http.StatusOK)

	a.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Review the draft", "assignee": "blake"}).Expect(t, http.StatusCreated)
	f = feedOf(t, b, "?unread=1")
	if len(f.Entries) != 1 || !f.Entries[0].Assigned || f.Entries[0].Mentioned {
		t.Fatalf("assignment: %+v", f)
	}
}

func TestFeedReadOnVisitEverywhere(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	withClock(e)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	two := e.Room(alex, "Garden", blake)
	a, b := e.As(alex), e.As(blake)
	setLevel(t, e, blake, "all")
	a.Post(rm.Slug, "one")
	a.Post(rm.Slug, "@blake two")
	a.Post(two.Slug, "elsewhere")
	if n := len(pendingFor(t, e, blake)); n != 3 {
		t.Fatalf("away items %d, want 3", n)
	}

	// Clear (back on a page) doesn't read the feed.
	b.Do("POST", "/api/v1/notifications/clear", map[string]string{}).Expect(t, http.StatusOK)
	if f := feedOf(t, b, "?unread=1"); len(f.Entries) != 2 {
		t.Fatalf("Clear read the feed: %+v", f)
	}
	a.Post(rm.Slug, "three")
	a.Post(two.Slug, "four")

	// Reading the room on one device (its read marker) reads its entry for
	// every device, and clears that room's pending items, not the other's.
	ev, err := e.Store.LatestEventID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/read", map[string]any{"seq": 1 << 30}).Expect(t, http.StatusNoContent)
	f := feedOf(t, b, "")
	if len(f.Entries) != 2 || f.Unread != 1 {
		t.Fatalf("after reading %s: %+v", rm.Slug, f)
	}
	for _, en := range f.Entries {
		if en.Read != (en.Room == rm.Slug) {
			t.Fatalf("entry %s read=%v", en.Room, en.Read)
		}
	}
	items := pendingFor(t, e, blake)
	if len(items) != 1 || items[0].RoomID != two.ID {
		t.Fatalf("pending after reading %s: %+v", rm.Slug, items)
	}
	evs, err := e.Store.EventsAfter(ctx, ev, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, x := range evs {
		var d struct {
			RoomID string `json:"room_id"`
			Unread int    `json:"unread"`
		}
		_ = json.Unmarshal(x.Data, &d)
		found = found || (x.Type == "feed.read" && x.MemberID == blake.ID && d.RoomID == rm.ID && d.Unread == 1)
	}
	if !found {
		t.Fatalf("no feed.read for blake's other devices: %+v", evs)
	}
	// Reading partway leaves the entry unread.
	a.Post(two.Slug, "five")
	b.Do("POST", "/api/v1/rooms/"+two.Slug+"/read", map[string]any{"seq": 1}).Expect(t, http.StatusNoContent)
	if f := feedOf(t, b, "?unread=1"); len(f.Entries) != 1 {
		t.Fatalf("partial read: %+v", f)
	}
	// POST /feed/read reads the room, as a visit does.
	b.Do("POST", "/api/v1/feed/read", map[string]string{"room": two.Slug}).Expect(t, http.StatusOK)
	if f := feedOf(t, b, "?unread=1"); len(f.Entries) != 0 || f.Unread != 0 {
		t.Fatalf("feed/read: %+v", f)
	}
	if n := len(pendingFor(t, e, blake)); n != 0 {
		t.Fatalf("pending after feed/read: %d", n)
	}
	b.Do("POST", "/api/v1/feed/read", map[string]string{"room": "nowhere"}).Expect(t, http.StatusNotFound)
	b.Do("POST", "/api/v1/feed/read", map[string]string{}).Expect(t, http.StatusBadRequest)

	// Mark all read reads every room: the sidebar's counts follow.
	a.Post(rm.Slug, "six")
	a.Post(two.Slug, "@blake seven")
	var out struct {
		Rooms  int `json:"rooms"`
		Unread int `json:"unread"`
	}
	b.Do("POST", "/api/v1/feed/read-all", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Rooms != 2 || out.Unread != 0 {
		t.Fatalf("read-all %+v", out)
	}
	rooms, err := e.Store.RoomsFor(ctx, blake.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rooms {
		if r.Unread != 0 || r.Mentions != 0 {
			t.Fatalf("room %s after Mark all read: %d unread, %d mentions", r.Slug, r.Unread, r.Mentions)
		}
	}
}

func TestFeedReadEntriesLeaveAfterTTL(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	clk := withClock(e)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	two := e.Room(alex, "Garden", blake)
	a, b := e.As(alex), e.As(blake)
	a.Post(rm.Slug, "read soon")
	a.Post(two.Slug, "never read")
	b.Do("POST", "/api/v1/feed/read", map[string]string{"room": rm.Slug}).Expect(t, http.StatusOK)

	clk.add(store.DefaultFeedReadTTL - time.Minute)
	f := feedOf(t, b, "")
	if len(f.Entries) != 2 || !f.Entries[1].Read && !f.Entries[0].Read {
		t.Fatalf("a read entry stays for 10 minutes: %+v", f)
	}
	clk.add(2 * time.Minute)
	f = feedOf(t, b, "")
	if len(f.Entries) != 1 || f.Entries[0].Room != two.Slug || f.Entries[0].Read {
		t.Fatalf("after 10 minutes only the unread entry is shown: %+v", f)
	}
	// Unread entries never leave.
	clk.add(40 * 24 * time.Hour)
	if f := feedOf(t, b, ""); len(f.Entries) != 1 {
		t.Fatalf("an unread entry expired: %+v", f)
	}
	// History is kept 30 days after reading, then deleted.
	var n int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM feed_entries WHERE member_id = $1`, blake.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("history after 40 days: %d %v", n, err)
	}

	// FEED_READ_TTL is configurable.
	e.Store.FeedReadTTL = time.Minute
	b.Do("POST", "/api/v1/feed/read", map[string]string{"room": two.Slug}).Expect(t, http.StatusOK)
	clk.add(30 * time.Second)
	if f := feedOf(t, b, ""); len(f.Entries) != 1 || !f.Entries[0].Read {
		t.Fatalf("within a 1m TTL: %+v", f)
	}
	clk.add(time.Minute)
	if f := feedOf(t, b, ""); len(f.Entries) != 0 {
		t.Fatalf("after a 1m TTL: %+v", f)
	}
}

func TestFeedRoomsLeft(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	withClock(e)
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	a, b := e.As(alex), e.As(blake)
	a.Post(rm.Slug, "hello")
	if f := feedOf(t, b, ""); f.Unread != 1 {
		t.Fatalf("%+v", f)
	}
	a.Do("DELETE", "/api/v1/rooms/"+rm.Slug+"/members/blake", nil).Expect(t, http.StatusNoContent)
	if f := feedOf(t, b, ""); len(f.Entries) != 0 || f.Unread != 0 {
		t.Fatalf("a room they left still shows: %+v", f)
	}
}
