package web

import (
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/Kolonnade/Agora/internal/api"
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
	store.KindMessage: "Message", store.KindReply: "Reply", store.KindTask: "Task", store.KindPin: "Note", store.KindFile: "File",
}

// highlight escapes a snippet and marks its matches.
func highlight(s string) template.HTML {
	s = template.HTMLEscapeString(strings.Join(strings.Fields(s), " "))
	return template.HTML(strings.NewReplacer(store.HitStart, "<mark>", store.HitEnd, "</mark>").Replace(s))
}

// searchHref is the search page for v with key set to val ("" removes it)
// and the cursor dropped.
func searchHref(v url.Values, key, val string) string {
	n := url.Values{}
	for k, vs := range v {
		if k != "cursor" && k != key && len(vs) > 0 && vs[0] != "" {
			n.Set(k, vs[0])
		}
	}
	if val != "" {
		n.Set(key, val)
	}
	return "/search?" + n.Encode()
}

func (u *UI) searchPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	ctx := r.Context()
	qs := r.URL.Query()
	// The sidebar box sends scope=room:slug or team:slug.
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
		In: qs.Get("in"), Team: qs.Get("team"), Kind: qs.Get("kind"), HasFile: qs.Get("has") == "file"}

	p := &page{Title: "Search · Agora", Me: &v.M, Heading: "Search", Data: d}
	var err error
	var rooms []store.Room
	if p.Side, rooms, err = u.sidebar(ctx, v, "", "search"); err != nil {
		u.serverError(w, r, err)
		return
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
	d.Kinds = append(d.Kinds, searchFilter{Label: "All", Href: searchHref(qs, "kind", ""), Current: d.Kind == ""})
	for _, k := range store.SearchKinds {
		label := kindLabels[k] + "s"
		if k == store.KindReply {
			label = "Replies"
		} else if k == store.KindPin {
			label = "Pins"
		}
		d.Kinds = append(d.Kinds, searchFilter{Label: label, Href: searchHref(qs, "kind", k), Current: d.Kind == k})
	}

	q, err := api.ParseSearchParams(qs)
	if err == nil && q.Empty() {
		// Nothing asked yet: just the form.
		u.render(w, r, http.StatusOK, "search", p)
		return
	}
	d.Searched = true
	status := http.StatusOK
	if err == nil {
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
	d.Rooms = append(d.Rooms, searchFilter{Label: "All rooms", Href: searchHref(qs, "in", ""), Count: total, Current: d.In == ""})
	for _, c := range page.Rooms {
		d.Rooms = append(d.Rooms, searchFilter{Label: "#" + c.Room, Href: searchHref(qs, "in", c.Room), Count: c.Count, Current: d.In == c.Room || d.In == c.RoomID})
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
		if res.Kind == store.KindTask && res.Snippet == res.Title {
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
// on the Pins tab; a file at the message it is attached to.
func resultURL(res store.SearchResult, inRoom bool) string {
	base := roomURL(res.Room)
	switch {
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
