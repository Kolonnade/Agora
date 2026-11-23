package web

import (
	"encoding/json"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
)

// The search page (issue 0026): one form, plain GET, so it works without
// script; kind and room filters are links that keep the rest of the query.
// It reads through store.Search with the viewer's rooms and teams, the
// same search the REST API and MCP use.

type searchData struct {
	Q, From, After, Before, Order string
	In, Team, Kind                string
	HasFile                       bool
	Searched                      bool
	Error                         string
	Kinds                         []searchFilter
	Rooms                         []searchFilter
	AllRooms                      []searchOption
	AllTeams                      []searchOption
	Results                       []searchRow
	Next, First                   string
	Summary                       string
	// Here is the room the search was made from (the sidebar box sends
	// it); Narrow offers "Only this room" and "Only this team" (0070).
	Here   string
	Chips  []searchChip
	Narrow []searchFilter
}

// searchChip is one active filter on the results page, with the search
// without it (0070).
type searchChip struct {
	Label, Remove string
}

type searchFilter struct {
	Label   string
	Href    string
	Count   int
	Current bool
}

type searchOption struct {
	Value, Label string
	Selected     bool
}

type searchRow struct {
	Kind, KindLabel string
	URL             string
	Room            string
	Author          string
	Agent           bool
	TimeISO, Time   string
	TimeTitle       string
	Title           string
	Status          string
	Snippet         template.HTML
	Pinned          bool
	FileMeta        string
}

var kindLabels = map[string]string{
	store.KindMessage: "Message", store.KindReply: "Reply", store.KindTask: "Task", store.KindPin: "Note", store.KindFile: "File", store.KindArtifact: "Artifact",
}

// highlight escapes a snippet and marks its matches.
func highlight(s string) template.HTML {
	s = template.HTMLEscapeString(strings.Join(strings.Fields(s), " "))
	return template.HTML(strings.NewReplacer(store.HitStart, "<mark>", store.HitEnd, "</mark>").Replace(s))
}

// searchOps are the operators in the query text that set the same filter
// as each parameter: changing the parameter drops them, so a link that
// removes or changes a filter does so wherever it was written (0070).
var searchOps = map[string][]string{
	"in": {"in"}, "kind": {"is"}, "team": {"team"}, "from": {"from"}, "has": {"has"},
	"after": {"after", "on"}, "before": {"before", "on"},
}

// dropOps removes the operators named in ops from the query text; with
// keep, only those it does not keep.
func dropOps(q string, ops []string, keep func(val string) bool) string {
	var out []string
	for _, tok := range store.SearchTokens(q) {
		if k, val, ok := strings.Cut(tok, ":"); ok && val != "" && !strings.HasPrefix(tok, `"`) {
			drop := false
			for _, op := range ops {
				if strings.EqualFold(k, op) {
					drop = keep == nil || !keep(val)
				}
			}
			if drop {
				continue
			}
		}
		out = append(out, tok)
	}
	return strings.Join(out, " ")
}

// searchHref is the search page for v with key set to val ("" removes it)
// and the cursor dropped. Operators in the query text for the same filter
// go too.
func searchHref(v url.Values, key, val string) string {
	n := url.Values{}
	for k, vs := range v {
		if k != "cursor" && k != key && !(key == "in" && k == "room") && len(vs) > 0 && vs[0] != "" {
			n.Set(k, vs[0])
		}
	}
	if ops := searchOps[key]; ops != nil {
		if q := dropOps(n.Get("q"), ops, nil); q != "" {
			n.Set("q", q)
		} else {
			n.Del("q")
		}
	}
	if val != "" {
		n.Set(key, val)
	}
	return "/search?" + n.Encode()
}

// kindOf is the kind an is: value or kind= names, or "".
func kindOf(s string) string {
	var q store.SearchQuery
	if q.AddKind(s) != nil {
		return ""
	}
	return q.Kinds[0]
}

// searchWithoutKind is the search page for v without the kind k, whether
// it came from is: or kind= (0070).
func searchWithoutKind(v url.Values, k string) string {
	n := url.Values{}
	for key, vs := range v {
		if key != "cursor" && key != "kind" && len(vs) > 0 && vs[0] != "" {
			n.Set(key, vs[0])
		}
	}
	var kinds []string
	for _, list := range v["kind"] {
		for _, s := range strings.Split(list, ",") {
			if s = strings.TrimSpace(s); s != "" && kindOf(s) != k {
				kinds = append(kinds, s)
			}
		}
	}
	if len(kinds) > 0 {
		n.Set("kind", strings.Join(kinds, ","))
	}
	if q := dropOps(n.Get("q"), []string{"is"}, func(val string) bool { return kindOf(val) != k }); q != "" {
		n.Set("q", q)
	} else {
		n.Del("q")
	}
	return "/search?" + n.Encode()
}

// searchChips are the active filters of q, each with a link that removes
// it (0070).
func searchChips(qs url.Values, q store.SearchQuery, teams []store.Team) []searchChip {
	var out []searchChip
	if q.Room != "" {
		out = append(out, searchChip{"In #" + q.Room, searchHref(qs, "in", "")})
	}
	if q.Team != "" {
		name := q.Team
		for _, t := range teams {
			if t.Slug == q.Team || t.ID == q.Team {
				name = t.Name
			}
		}
		out = append(out, searchChip{"Team " + name, searchHref(qs, "team", "")})
	}
	if q.From != "" {
		out = append(out, searchChip{"From @" + q.From, searchHref(qs, "from", "")})
	}
	for _, k := range q.Kinds {
		out = append(out, searchChip{"Only " + strings.ToLower(kindPlural(k)), searchWithoutKind(qs, k)})
	}
	if q.HasFile {
		out = append(out, searchChip{"With files", searchHref(qs, "has", "")})
	}
	if q.After != nil {
		out = append(out, searchChip{"On or after " + q.After.UTC().Format("2006-01-02"), searchHref(qs, "after", "")})
	}
	if q.Before != nil {
		out = append(out, searchChip{"Before " + q.Before.UTC().Format("2006-01-02"), searchHref(qs, "before", "")})
	}
	return out
}

// kindPlural is the label of a kind's filter: "Messages", "Replies".
func kindPlural(k string) string {
	switch k {
	case store.KindReply:
		return "Replies"
	case store.KindPin:
		return "Pins"
	}
	return kindLabels[k] + "s"
}

// roomFromHash is the room a query of just "#slug" names: the one room of
// the viewer's whose slug, or name, it is exactly. Without script, the
// search box jumps there like the switcher (0070).
func roomFromHash(q string, rooms []store.Room) (string, bool) {
	q = strings.TrimSpace(q)
	if len(q) < 2 || q[0] != '#' || strings.ContainsAny(q[1:], " \t\n#") {
		return "", false
	}
	want := foldJump(q[1:])
	found := ""
	n := 0
	for _, rm := range rooms {
		if foldJump(rm.Slug) == want || foldJump(rm.Name) == want {
			found = rm.Slug
			n++
		}
	}
	return found, n == 1
}

// onlyQ reports whether qs asks only for words (q), with nothing else
// that would make a jump surprising.
func onlyQ(qs url.Values) bool {
	for k, vs := range qs {
		if k != "q" && k != "here" && len(vs) > 0 && vs[0] != "" {
			return false
		}
	}
	return true
}

// searchNarrow offers "Only #room" and "Only team …" for the room the
// search was made from, when no room or team filter is set (0070).
func searchNarrow(qs url.Values, q store.SearchQuery, here string, rooms []store.Room, teams []store.Team) []searchFilter {
	if here == "" || q.Room != "" {
		return nil
	}
	var out []searchFilter
	for _, rm := range rooms {
		if rm.Slug != here {
			continue
		}
		out = append(out, searchFilter{Label: "Only #" + rm.Slug, Href: searchHref(qs, "in", rm.Slug)})
		if rm.Team != nil && q.Team == "" {
			for _, t := range teams {
				if t.Slug == *rm.Team || t.ID == *rm.Team {
					out = append(out, searchFilter{Label: "Only team " + t.Name, Href: searchHref(qs, "team", t.Slug)})
				}
			}
		}
	}
	return out
}

// suggestPerson and suggestTeam are what the search box's autocomplete
// fetches once a page (0070): the people and agents in the viewer's rooms,
// and the viewer's teams. Rooms come from the sidebar already on the page.
type suggestPerson struct {
	Handle string `json:"handle"`
	Name   string `json:"name"`
	Agent  bool   `json:"agent,omitempty"`
}

type suggestTeam struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// searchSuggest is GET /search/suggest, for the signed-in session only
// (API keys use /api/v1).
func (u *UI) searchSuggest(w http.ResponseWriter, r *http.Request, v *viewer) {
	ctx := r.Context()
	people, err := u.st.SearchPeople(ctx, v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	teams, err := u.st.TeamsFor(ctx, v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	out := struct {
		People []suggestPerson `json:"people"`
		Teams  []suggestTeam   `json:"teams"`
	}{People: []suggestPerson{}, Teams: []suggestTeam{}}
	for _, m := range people {
		if m.Handle != "" {
			out.People = append(out.People, suggestPerson{Handle: m.Handle, Name: m.Name, Agent: m.Kind == "agent"})
		}
	}
	for _, t := range teams {
		out.Teams = append(out.Teams, suggestTeam{Slug: t.Slug, Name: t.Name})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (u *UI) searchPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	ctx := r.Context()
	qs := r.URL.Query()
	// The sidebar box sent scope=room:slug or team:slug until 0070; old
	// links still work.
	if sc := qs.Get("scope"); sc != "" {
		if k, val, ok := strings.Cut(sc, ":"); ok && (k == "room" || k == "team") {
			if k == "room" {
				k = "in"
			}
			qs.Set(k, val)
		}
		qs.Del("scope")
	}
	if qs.Get("has") == "on" {
		qs.Set("has", "file")
	}
	d := &searchData{Q: qs.Get("q"), From: qs.Get("from"), After: qs.Get("after"), Before: qs.Get("before"), Order: qs.Get("order"),
		In: qs.Get("in"), Team: qs.Get("team"), Kind: qs.Get("kind"), HasFile: qs.Get("has") == "file", Here: qs.Get("here")}

	p := &page{Title: "Search · Agora", Me: &v.M, Heading: "Search", Data: d}
	var err error
	var rooms []store.Room
	if p.Side, rooms, err = u.sidebar(ctx, v, "", "search"); err != nil {
		u.serverError(w, r, err)
		return
	}
	// Just "#slug": go to that room, as the box does with script (0070).
	if onlyQ(qs) {
		if slug, ok := roomFromHash(d.Q, rooms); ok {
			http.Redirect(w, r, roomURL(slug), http.StatusSeeOther)
			return
		}
	}
	d.AllRooms = append(d.AllRooms, searchOption{Value: "", Label: "All your rooms", Selected: d.In == ""})
	for _, rm := range rooms {
		d.AllRooms = append(d.AllRooms, searchOption{Value: rm.Slug, Label: "#" + rm.Slug, Selected: d.In == rm.Slug})
	}
	teams, err := u.st.TeamsFor(ctx, v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	d.AllTeams = append(d.AllTeams, searchOption{Value: "", Label: "Any team", Selected: d.Team == ""})
	for _, t := range teams {
		d.AllTeams = append(d.AllTeams, searchOption{Value: t.Slug, Label: t.Name, Selected: d.Team == t.Slug})
	}
	q, err := api.ParseSearchParams(qs)
	if err == nil && q.Empty() {
		// Nothing asked yet: just the form.
		u.render(w, r, http.StatusOK, "search", p)
		return
	}
	// The facets show what is in effect, typed or chosen.
	curKind := ""
	if len(q.Kinds) == 1 {
		curKind = q.Kinds[0]
	}
	d.Kinds = append(d.Kinds, searchFilter{Label: "All", Href: searchHref(qs, "kind", ""), Current: len(q.Kinds) == 0})
	for _, k := range store.SearchKinds {
		d.Kinds = append(d.Kinds, searchFilter{Label: kindPlural(k), Href: searchHref(qs, "kind", k), Current: curKind == k})
	}
	d.Searched = true
	status := http.StatusOK
	if err == nil {
		d.Chips = searchChips(qs, q, teams)
		d.Narrow = searchNarrow(qs, q, d.Here, rooms, teams)
		err = u.runSearch(r, v, d, qs, q, rooms)
	}
	if err != nil {
		if !store.IsBadSearch(err) {
			u.serverError(w, r, err)
			return
		}
		d.Error = err.Error()
		// A sentence, unless it starts with what was typed ("is:banana is
		// not a kind"), which stays as typed.
		if first, _, _ := strings.Cut(d.Error, " "); !strings.Contains(first, ":") {
			d.Error = strings.ToUpper(d.Error[:1]) + d.Error[1:]
		}
		d.Error += "."
		status = http.StatusUnprocessableEntity
	}
	p.Title = "Search: " + d.Q + " · Agora"
	u.render(w, r, status, "search", p)
}

func (u *UI) runSearch(r *http.Request, v *viewer, d *searchData, qs url.Values, q store.SearchQuery, rooms []store.Room) error {
	ctx := r.Context()
	var sc store.SearchScope
	var err error
	if sc.RoomIDs, err = u.st.SearchRoomIDs(ctx, v.M.ID); err != nil {
		return err
	}
	if sc.TeamIDs, err = u.st.TeamIDsFor(ctx, v.M.ID); err != nil {
		return err
	}
	sc.ArtifactMember, sc.ArtifactPerson = v.M.ID, v.person()
	inRoom := map[string]bool{}
	for _, rm := range rooms {
		inRoom[rm.ID] = true
	}
	page, err := u.st.Search(ctx, sc, q, store.SearchOptions{Cursor: qs.Get("cursor"), Limit: 25, Counts: true})
	if err != nil {
		return err
	}
	d.Order = page.Order
	total := 0
	for _, c := range page.Rooms {
		total += c.Count
	}
	d.Rooms = append(d.Rooms, searchFilter{Label: "All rooms", Href: searchHref(qs, "in", ""), Count: total, Current: q.Room == ""})
	for _, c := range page.Rooms {
		d.Rooms = append(d.Rooms, searchFilter{Label: "#" + c.Room, Href: searchHref(qs, "in", c.Room), Count: c.Count, Current: q.Room == c.Room || q.Room == c.RoomID})
	}
	now := v.Now.In(v.Loc)
	for _, res := range page.Results {
		t := res.CreatedAt.In(v.Loc)
		row := searchRow{Kind: res.Kind, KindLabel: kindLabels[res.Kind], Room: res.Room, Author: nameOf(res.Author), Agent: res.Author.Kind == "agent",
			TimeISO: res.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), Time: when(t, now), TimeTitle: t.Format("Mon 2 Jan 2006 15:04 MST"),
			Title: res.Title, Status: res.Status, Snippet: highlight(res.Snippet), Pinned: res.Pinned && res.Kind != store.KindPin}
		row.URL = resultURL(res, inRoom[res.RoomID])
		if res.Kind == store.KindFile {
			row.FileMeta = humanSize(res.Size)
			row.Snippet = ""
		}
		if (res.Kind == store.KindTask || res.Kind == store.KindArtifact) && res.Snippet == res.Title {
			row.Snippet = ""
		}
		d.Results = append(d.Results, row)
	}
	if page.Next != "" {
		n := url.Values{}
		for k, vs := range qs {
			if len(vs) > 0 && vs[0] != "" {
				n.Set(k, vs[0])
			}
		}
		n.Set("cursor", page.Next)
		d.Next = "/search?" + n.Encode()
	}
	if qs.Get("cursor") != "" {
		d.First = searchHref(qs, "cursor", "")
	}
	switch {
	case len(d.Results) == 0 && qs.Get("cursor") != "":
		d.Summary = "No more results."
	case len(d.Results) == 0:
		d.Summary = "Nothing matches."
	case d.Order == "newest":
		d.Summary = "Newest first."
	default:
		d.Summary = "Best matches first."
	}
	return nil
}

// resultURL opens a result where it lives: a message in its room, scrolled
// to it among its neighbours; a reply in its thread; a task in its thread
// (or its team's page, when the viewer is not in the task's room); a note
// on the Pins tab; a file at the message it is attached to; an artifact
// at its page.
func resultURL(res store.SearchResult, inRoom bool) string {
	base := roomURL(res.Room)
	switch {
	case res.Kind == store.KindArtifact:
		return "/a/" + shortid.Of(res.ID)
	case res.Kind == store.KindPin:
		return base + "/pins#pin-" + url.PathEscape(res.ID)
	case res.Kind == store.KindTask && !inRoom:
		if res.Team != nil {
			return teamURL(*res.Team)
		}
		return "/teams"
	case res.MessageID == nil:
		return base
	}
	id := url.PathEscape(*res.MessageID)
	if res.ThreadID != nil {
		return base + "/t/" + url.PathEscape(*res.ThreadID) + "?at=" + id + "#tm-" + id
	}
	if res.Kind == store.KindTask {
		return base + "/t/" + id + "?at=" + id + "#m-" + id
	}
	return base + "?at=" + id + "#m-" + id
}
