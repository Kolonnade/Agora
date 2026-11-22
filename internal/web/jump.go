package web

import (
	"net/http"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// The quick switcher (issue 0052). Cmd/Ctrl+K opens a dialog that lists the
// viewer's rooms from the sidebar already on the page and narrows them as
// they type; agora.js does that with the same ranking as rankRooms below.
// Without script the sidebar's "Jump to…" button is a link to /jump?q=,
// which ranks on the server and lists the matches.
//
// Ranking, best first: the query is a prefix of the name or slug; it starts
// a word of either; it appears elsewhere in either; its letters appear in
// order (fuzzy, like Slack). Within a tier: recently visited rooms first,
// then active rooms before retired ones (0024), then rooms with mentions or
// unread messages, then by name. Rooms pending deletion (0032) are never in
// the list: the sidebar's rooms are active ones only.

// jumpRoom is one room the switcher can offer.
type jumpRoom struct {
	Slug, Name, Team string
	Retired          bool
	Unread, Mentions int64
	recent           int // index in the recent list, or -1
	tier             int
}

// Match tiers, best first.
const (
	tierPrefix = iota
	tierWord
	tierSubstring
	tierFuzzy
	tierNone
)

// foldJump lower-cases s and strips accents, so "Café" matches "cafe".
func foldJump(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(s) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// isWordSep reports whether r separates words in a room name or slug.
func isWordSep(r byte) bool {
	return r == ' ' || r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == '#' || r == '(' || r == '['
}

// jumpTier is how well folded query q matches folded field s.
func jumpTier(s, q string) int {
	if q == "" {
		return tierPrefix
	}
	if strings.HasPrefix(s, q) {
		return tierPrefix
	}
	if i := strings.Index(s, q); i >= 0 {
		for ; i >= 0; i = nextIndex(s, q, i) {
			if i > 0 && isWordSep(s[i-1]) {
				return tierWord
			}
		}
		return tierSubstring
	}
	// Fuzzy: q's runes in order in s.
	sr, qr := []rune(s), []rune(q)
	j := 0
	for _, r := range sr {
		if j < len(qr) && r == qr[j] {
			j++
		}
	}
	if j == len(qr) {
		return tierFuzzy
	}
	return tierNone
}

// nextIndex is the next index of q in s after i, or -1.
func nextIndex(s, q string, i int) int {
	if k := strings.Index(s[i+1:], q); k >= 0 {
		return i + 1 + k
	}
	return -1
}

// rankRooms returns the rooms matching q, best first. recent lists room
// slugs most recently visited first (the browser keeps it; the server has
// none). With an empty q it lists recent rooms, then rooms with mentions or
// unread messages, then the rest by name.
func rankRooms(rooms []jumpRoom, q string, recent []string) []jumpRoom {
	q = foldJump(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(q), "#")))
	pos := make(map[string]int, len(recent))
	for i, s := range recent {
		if _, ok := pos[s]; !ok {
			pos[s] = i
		}
	}
	out := make([]jumpRoom, 0, len(rooms))
	for _, r := range rooms {
		r.tier = min(jumpTier(foldJump(r.Name), q), jumpTier(foldJump(r.Slug), q))
		if r.tier == tierNone {
			continue
		}
		r.recent = -1
		if i, ok := pos[r.Slug]; ok {
			r.recent = i
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.tier != b.tier {
			return a.tier < b.tier
		}
		if (a.recent >= 0) != (b.recent >= 0) {
			return a.recent >= 0
		}
		if a.recent != b.recent {
			return a.recent < b.recent
		}
		if a.Retired != b.Retired {
			return !a.Retired
		}
		if (a.Mentions > 0) != (b.Mentions > 0) {
			return a.Mentions > 0
		}
		if (a.Unread > 0) != (b.Unread > 0) {
			return a.Unread > 0
		}
		return foldJump(a.Name) < foldJump(b.Name)
	})
	return out
}

type jumpData struct {
	Q       string
	Results []jumpRoom
	Total   int
}

// jumpPage is the switcher without script: GET /jump?q= lists matching rooms.
func (u *UI) jumpPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	ctx := r.Context()
	d := &jumpData{Q: r.URL.Query().Get("q")}
	p := &page{Title: "Jump to a room · Agora", Me: &v.M, Heading: "Jump to a room", Data: d}
	var err error
	if p.Side, _, err = u.sidebar(ctx, v, "", "jump"); err != nil {
		u.serverError(w, r, err)
		return
	}
	var rooms []jumpRoom
	for _, list := range [][]sideRoom{p.Side.Rooms, p.Side.Retired} {
		for _, s := range list {
			rooms = append(rooms, jumpRoom{Slug: s.Slug, Name: s.Name, Team: s.Team, Retired: s.Retired, Unread: s.Unread, Mentions: s.Mentions})
		}
	}
	d.Total = len(rooms)
	d.Results = rankRooms(rooms, d.Q, nil)
	u.render(w, r, http.StatusOK, "jump", p)
}
