package web

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/Kolonnade/Agora/internal/store"
)

// The room picker (issues 0052, 0122). Cmd/Ctrl+K, /, the sidebar's search
// box or the floor's name opens a dialog that lists the viewer's rooms from
// the sidebar already on the page, grouped by floor, and narrows them as
// they type; agora.js does that with the same grouping and ranking as
// groupRooms and rankRooms below: keep the two in step. Without script
// those are links to /jump?q=, which groups and ranks on the server.
//
// You always choose a room, never a floor (0122): floors are headings.
// With nothing typed the picker lists Waiting (rooms with mentions, then
// unread, from every floor, but not the room you are in), then every floor
// with its rooms by name, the shown floor first, then retired rooms.
// Typed text matches room names and floor names: a floor whose name
// matches lists all its rooms; other floors only their matching rooms.
//
// Ranking of matching rooms, best first: the query is a prefix of the name or slug; it starts
// a word of either; it appears elsewhere in either; its letters appear in
// order (fuzzy, like Slack). Within a tier: recently visited rooms first,
// then active rooms before retired ones (0024), then rooms with mentions or
// unread messages, then by name. Rooms pending deletion (0032) are never in
// the list: the sidebar's rooms are active ones only.

// jumpRoom is one room the picker can offer.
type jumpRoom struct {
	Slug, Name, Team string
	Retired          bool
	Unread, Mentions int64
	// Floor is the id of the viewer's floor it is on (0122); FloorName
	// names it on a Waiting row.
	Floor, FloorName string
	recent           int // index in the recent list, or -1
	tier             int
}

// jumpGroup is one heading of the picker and its rooms (0122): Waiting, a
// floor, or Retired. Only rooms can be chosen.
type jumpGroup struct {
	Title string
	// Waiting rows name their floor; Here marks the floor the sidebar
	// shows; Match says the floor's own name matches what was typed, so
	// all its rooms are listed.
	Waiting, Here, Match bool
	Rooms                []jumpRoom
	best                 int // best match tier among its rooms
	order                int // the floor's place, the shown floor first
}

// groupRooms groups the viewer's rooms for the picker (0122). floors are
// the viewer's floors in order; here is the floor the sidebar shows (or
// ""), current the room the viewer is in (or "").
func groupRooms(rooms []jumpRoom, floors []store.Floor, here, current, q string, recent []string) []jumpGroup {
	fq := foldJump(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(q), "#")))
	byName := func(rs []jumpRoom) {
		sort.SliceStable(rs, func(i, j int) bool { return foldJump(rs[i].Name) < foldJump(rs[j].Name) })
	}
	// The floors, the shown one first; rooms on no known floor (none, in
	// practice) under "Rooms" last.
	type fl struct {
		id, name string
	}
	var order []fl
	known := map[string]bool{}
	for _, f := range floors {
		known[f.ID] = true
		if f.ID == here {
			order = append([]fl{{f.ID, f.Name}}, order...)
		} else {
			order = append(order, fl{f.ID, f.Name})
		}
	}
	order = append(order, fl{"", "Rooms"})
	var active, retired []jumpRoom
	for _, r := range rooms {
		if !known[r.Floor] {
			r.Floor = ""
		}
		if r.Retired {
			retired = append(retired, r)
		} else {
			active = append(active, r)
		}
	}
	var out []jumpGroup
	if fq == "" {
		var waiting []jumpRoom
		for _, r := range active {
			if r.Slug != current && (r.Mentions > 0 || r.Unread > 0) {
				waiting = append(waiting, r)
			}
		}
		sort.SliceStable(waiting, func(i, j int) bool {
			a, b := waiting[i], waiting[j]
			if a.Mentions != b.Mentions {
				return a.Mentions > b.Mentions
			}
			if a.Unread != b.Unread {
				return a.Unread > b.Unread
			}
			return foldJump(a.Name) < foldJump(b.Name)
		})
		if len(waiting) > 0 {
			out = append(out, jumpGroup{Title: "Waiting", Waiting: true, Rooms: waiting})
		}
		for i, f := range order {
			var rs []jumpRoom
			for _, r := range active {
				if r.Floor == f.id {
					rs = append(rs, r)
				}
			}
			if len(rs) == 0 {
				continue
			}
			byName(rs)
			out = append(out, jumpGroup{Title: f.name, Here: f.id != "" && f.id == here, Rooms: rs, order: i})
		}
		if len(retired) > 0 {
			byName(retired)
			out = append(out, jumpGroup{Title: "Retired", Rooms: retired})
		}
		return out
	}
	for i, f := range order {
		var rs []jumpRoom
		for _, r := range active {
			if r.Floor == f.id {
				rs = append(rs, r)
			}
		}
		if len(rs) == 0 {
			continue
		}
		g := jumpGroup{Title: f.name, Here: f.id != "" && f.id == here, order: i}
		// A floor's name matches by prefix, word or substring, not
		// fuzzily: a floor's every room is a lot to list on a hunch.
		if t := jumpTier(foldJump(f.name), fq); f.id != "" && t < tierFuzzy {
			g.Match, g.best, g.Rooms = true, t, rs
			byName(g.Rooms)
		} else {
			g.Rooms = rankRooms(rs, q, recent)
			if len(g.Rooms) == 0 {
				continue
			}
			g.best = g.Rooms[0].tier
		}
		out = append(out, g)
	}
	// The best match first, so Enter opens it: groups by their best
	// tier, then in floor order.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].best != out[j].best {
			return out[i].best < out[j].best
		}
		return out[i].order < out[j].order
	})
	if rs := rankRooms(retired, q, recent); len(rs) > 0 {
		out = append(out, jumpGroup{Title: "Retired", Rooms: rs})
	}
	return out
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
	Groups  []jumpGroup
	Matches int // rooms listed (a room under Waiting counts once)
	Total   int
	Floors  bool // the viewer has more than one floor
}

// jumpPage is the picker without script: GET /jump?q= lists the viewer's
// rooms grouped as the picker does (0122), each a link.
func (u *UI) jumpPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	ctx := r.Context()
	d := &jumpData{Q: r.URL.Query().Get("q")}
	p := &page{Title: "Find a room · Agora", Me: &v.M, Heading: "Find a room", Data: d}
	var err error
	if p.Side, _, err = u.sidebar(ctx, v, "", "jump"); err != nil {
		u.serverError(w, r, err)
		return
	}
	var rooms []jumpRoom
	// Every room, not only the sidebar's floor: the picker's own data.
	var all []sideRoom
	if err := json.Unmarshal([]byte(p.Side.RoomsData), &all); err != nil {
		u.serverError(w, r, err)
		return
	}
	names := map[string]string{}
	for _, f := range p.Side.Floors {
		names[f.ID] = f.Name
	}
	for _, s := range all {
		rooms = append(rooms, jumpRoom{Slug: s.Slug, Name: s.Name, Team: s.Team, Retired: s.Retired, Unread: s.Unread, Mentions: s.Mentions,
			Floor: s.Floor, FloorName: names[s.Floor]})
	}
	d.Total = len(rooms)
	d.Floors = len(p.Side.Floors) > 1
	d.Groups = groupRooms(rooms, p.Side.Floors, p.Side.FloorChoice, "", d.Q, nil)
	seen := map[string]bool{}
	for _, g := range d.Groups {
		for _, rm := range g.Rooms {
			seen[rm.Slug] = true
		}
	}
	d.Matches = len(seen)
	u.render(w, r, http.StatusOK, "jump", p)
}
