package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

func jumpSlugs(rs []jumpRoom) string {
	var s []string
	for _, r := range rs {
		s = append(s, r.Slug)
	}
	return strings.Join(s, " ")
}

func TestRankRooms(t *testing.T) {
	rooms := []jumpRoom{
		{Slug: "general", Name: "General"},
		{Slug: "agora-updates", Name: "Agora Updates", Team: "agora"},
		{Slug: "design", Name: "Design Reviews", Unread: 3},
		{Slug: "cafe", Name: "Café Talk"},
		{Slug: "old-updates", Name: "Old updates", Retired: true},
		{Slug: "release", Name: "Release Train", Mentions: 1},
		{Slug: "upstairs", Name: "Upstairs"},
	}
	cases := []struct {
		q      string
		recent []string
		want   string
	}{
		// Prefix of a name, then the start of a word, then fuzzy; the
		// retired room after the active one in the same tier.
		{"up", nil, "upstairs agora-updates old-updates"},
		{"UPD", nil, "agora-updates old-updates"},
		// Accents and case fold both ways.
		{"cafe", nil, "cafe"},
		{"CAFÉ", nil, "cafe"},
		// Fuzzy: letters in order, like Slack.
		{"agup", nil, "agora-updates"},
		{"rltr", nil, "release"},
		// A leading # is ignored; the slug matches as well as the name.
		{"#gen", nil, "general"},
		{"old-up", nil, "old-updates"},
		// Recency breaks ties within a tier.
		{"up", []string{"old-updates"}, "upstairs old-updates agora-updates"},
		// No match.
		{"zzz", nil, ""},
		// Empty: recent first, then mentions, unread, then by name; retired last.
		{"", []string{"general", "cafe"}, "general cafe release design agora-updates upstairs old-updates"},
		{"  ", nil, "release design agora-updates cafe general upstairs old-updates"},
	}
	for _, c := range cases {
		if got := jumpSlugs(rankRooms(rooms, c.q, c.recent)); got != c.want {
			t.Errorf("rankRooms(%q, %v) = %q, want %q", c.q, c.recent, got, c.want)
		}
	}
}

func TestJumpTier(t *testing.T) {
	for _, c := range []struct {
		s, q string
		want int
	}{
		{"agora updates", "agora", tierPrefix},
		{"agora updates", "upd", tierWord},
		{"agora-updates", "upd", tierWord},
		{"agora updates", "pdat", tierSubstring},
		{"agora updates", "aus", tierFuzzy},
		{"agora updates", "sua", tierNone},
		// A later occurrence at a word start counts.
		{"tupdate updates", "upd", tierWord},
	} {
		if got := jumpTier(c.s, c.q); got != c.want {
			t.Errorf("jumpTier(%q, %q) = %d, want %d", c.s, c.q, got, c.want)
		}
	}
}

// groupTitles renders groups as "Title(here,match): slugs | …".
func groupTitles(gs []jumpGroup) string {
	var out []string
	for _, g := range gs {
		t := g.Title
		if g.Here {
			t += "*"
		}
		if g.Match {
			t += "~"
		}
		out = append(out, t+": "+jumpSlugs(g.Rooms))
	}
	return strings.Join(out, " | ")
}

// The room picker's grouping (0122): Waiting first (mentions, then unread,
// from every floor, never the room you're in), then each floor with its
// rooms by name, the shown floor first, then retired rooms. Typing matches
// room names and floor names: a matching floor lists all its rooms.
func TestGroupRooms(t *testing.T) {
	floors := []store.Floor{{ID: "g", Name: "Ground floor", Ground: true}, {ID: "ag", Name: "Agora"}, {ID: "kb", Name: "Kandb"}, {ID: "e", Name: "Empty"}}
	rooms := []jumpRoom{
		{Slug: "general", Name: "general", Floor: "g", Unread: 3},
		{Slug: "design", Name: "design", Floor: "g"},
		{Slug: "launch", Name: "launch", Floor: "g", Unread: 1},
		{Slug: "agora-dev", Name: "agora-dev", Floor: "ag"},
		{Slug: "agora-updates", Name: "agora-updates", Floor: "ag", Unread: 5},
		{Slug: "kandb-web", Name: "kandb-web", Floor: "kb"},
		{Slug: "api", Name: "api", Floor: "kb", Mentions: 2, Unread: 4},
		{Slug: "old", Name: "old", Floor: "kb", Retired: true},
		{Slug: "stray", Name: "stray", Floor: "gone"},
	}
	cases := []struct{ here, current, q, want string }{
		// Nothing typed: Waiting (mentions, then unread), then floors,
		// the shown one first, empty floors left out, then Retired.
		{"ag", "agora-dev", "", "Waiting: api agora-updates general launch | Agora*: agora-dev agora-updates | Ground floor: design general launch | Kandb: api kandb-web | Rooms: stray | Retired: old"},
		// The room you're in is never waiting.
		{"g", "general", "", "Waiting: api agora-updates launch | Ground floor*: design general launch | Agora: agora-dev agora-updates | Kandb: api kandb-web | Rooms: stray | Retired: old"},
		// A floor's name matches: all its rooms, by name.
		{"g", "", "kand", "Kandb~: api kandb-web"},
		// A room's name and a floor's name both match: the best first.
		{"g", "", "agora", "Agora~: agora-dev agora-updates"},
		// Ties keep floor order, the shown floor first; a room on no known
		// floor comes last, under Rooms.
		{"g", "", "a", "Agora~: agora-dev agora-updates | Ground floor*: general launch | Kandb~: api kandb-web | Rooms: stray"},
		// Only rooms match: their floors, best match first.
		{"g", "", "upd", "Agora: agora-updates"},
		{"ag", "", "la", "Ground floor: launch"},
		// Floors don't match fuzzily; rooms do.
		{"g", "", "kdb", "Kandb: kandb-web"},
		{"g", "", "#zzz", ""},
	}
	for _, c := range cases {
		if got := groupTitles(groupRooms(rooms, floors, c.here, c.current, c.q, nil)); got != c.want {
			t.Errorf("groupRooms(here %q, in %q, %q) =\n  %s\nwant\n  %s", c.here, c.current, c.q, got, c.want)
		}
	}
}

// TestJumpPage is the picker without script (0052, 0122): /jump?q= lists
// the viewer's matching rooms grouped by floor, retired ones marked,
// pending deletion left out.
func TestJumpPage(t *testing.T) {
	e := newEnv(t)
	e.createRoom(e.alex, "Release Train")
	old := e.createRoom(e.alex, "Release Notes")
	gone := e.createRoom(e.alex, "Release Doomed")
	lunch := e.createRoom(e.alex, "Lunch")
	e.createRoom(e.mina, "Release Secret")
	if w := e.post("/r/"+old+"/retire", e.alex, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("retire: %d", w.Code)
	}
	if w := e.post("/r/"+gone+"/delete", e.alex, url.Values{"confirm": {gone}}); w.Code != http.StatusSeeOther {
		t.Fatalf("delete: %d", w.Code)
	}
	body := expect(t, e.get("/jump?q=rel", e.alex), 200, "Release Train", "Release Notes", "Retired", "2 of your", `href="/search?q=rel"`)
	// The results, not the sidebar, are what matters.
	list := body[strings.Index(body, `id="jump-summary"`):]
	list = list[:strings.Index(list, "</section>")]
	if n := strings.Count(list, `class="jump-page-link"`); n != 2 {
		t.Errorf("/jump?q=rel: %d results, want 2", n)
	}
	for _, no := range []string{"Release Doomed", "Release Secret", "Lunch"} {
		if strings.Contains(list, no) {
			t.Errorf("/jump?q=rel lists %q", no)
		}
	}
	expect(t, e.get("/jump", e.alex), 200, "Lunch", "Your 3 rooms.")

	// Floors are headings: a second floor with Lunch on it; typing its
	// name lists its rooms; with nothing typed, Waiting comes first and
	// names the room's floor.
	var made struct {
		Floor struct{ ID string }
	}
	if c := e.apiJSON("POST", "/api/v1/me/floors", e.alex, map[string]string{"name": "Kitchen"}, &made); c != http.StatusCreated {
		t.Fatalf("create floor: %d", c)
	}
	if c := e.apiJSON("PUT", "/api/v1/floors/"+made.Floor.ID+"/rooms/"+lunch, e.alex, nil, nil); c != http.StatusOK {
		t.Fatalf("move lunch: %d", c)
	}
	body = expect(t, e.get("/jump?q=kitch", e.alex), 200, `<h2 class="jump-page-head is-match" id="jump-g0">Kitchen</h2>`, "Lunch", "1 of your")
	if strings.Contains(body[strings.Index(body, `id="jump-summary"`):], "Release Train") {
		t.Error("/jump?q=kitch lists a room on another floor")
	}
	e.addMember(lunch, e.alex, e.mina)
	if w := e.post("/r/"+lunch+"/messages", e.mina, url.Values{"body": {"soup @alex"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("post: %d", w.Code)
	}
	body = expect(t, e.get("/jump", e.alex), 200, `id="jump-g0">Waiting</h2>`, `<span class="room-name">Lunch</span><span class="jump-team text-faint">Kitchen</span><span class="count count-mention">@1`,
		`>Ground floor</h2>`, `>Kitchen</h2>`, `>Retired</h2>`)
	// The sidebar carries what the script's picker reads.
	expect(t, e.get("/sidebar", e.alex), 200, `data-slug="`+old+`"`, `data-retired="1"`, `data-floors=`)
	// Signed in only.
	if w := e.get("/jump", store.Member{}); w.Code == 200 {
		t.Errorf("/jump signed out: %d", w.Code)
	}
}
