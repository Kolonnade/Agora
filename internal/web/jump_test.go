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

// TestJumpPage is the switcher without script (0052): /jump?q= lists the
// viewer's matching rooms, retired ones marked, pending deletion left out.
func TestJumpPage(t *testing.T) {
	e := newEnv(t)
	e.createRoom(e.alex, "Release Train")
	old := e.createRoom(e.alex, "Release Notes")
	gone := e.createRoom(e.alex, "Release Doomed")
	e.createRoom(e.alex, "Lunch")
	e.createRoom(e.mina, "Release Secret")
	if w := e.post("/r/"+old+"/retire", e.alex, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("retire: %d", w.Code)
	}
	if w := e.post("/r/"+gone+"/delete", e.alex, url.Values{"confirm": {gone}}); w.Code != http.StatusSeeOther {
		t.Fatalf("delete: %d", w.Code)
	}
	body := expect(t, e.get("/jump?q=rel", e.alex), 200, "Release Train", "Release Notes", "Retired", "2 of your", `href="/search?q=rel"`)
	// The results list, not the sidebar, is what matters.
	list := body[strings.Index(body, `class="card jump-page-list"`):]
	list = list[:strings.Index(list, "</ul>")]
	if n := strings.Count(list, `class="jump-page-link"`); n != 2 {
		t.Errorf("/jump?q=rel: %d results, want 2", n)
	}
	for _, no := range []string{"Release Doomed", "Release Secret", "Lunch"} {
		if strings.Contains(list, no) {
			t.Errorf("/jump?q=rel lists %q", no)
		}
	}
	expect(t, e.get("/jump", e.alex), 200, "Lunch", "Your 3 rooms.")
	// The sidebar carries what the script's switcher reads.
	expect(t, e.get("/sidebar", e.alex), 200, `data-slug="`+old+`"`, `data-retired="1"`)
	// Signed in only.
	if w := e.get("/jump", store.Member{}); w.Code == 200 {
		t.Errorf("/jump signed out: %d", w.Code)
	}
}
