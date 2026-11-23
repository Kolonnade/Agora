package api

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// ParseSearchParams reads a search from query parameters: q (words and
// operators) plus the same filters as separate parameters, which win over
// the operators: kind (repeated or comma-separated), from, room (or in),
// team, has=file, after, before (YYYY-MM-DD or RFC 3339) and order
// (relevance or newest). The web search page uses it too.
func ParseSearchParams(v url.Values) (store.SearchQuery, error) {
	q, err := store.ParseSearch(v.Get("q"))
	if err != nil {
		return q, err
	}
	if s := strings.TrimSpace(v.Get("from")); s != "" {
		q.From = strings.TrimPrefix(s, "@")
	}
	for _, k := range []string{"in", "room"} {
		if s := strings.TrimSpace(v.Get(k)); s != "" {
			q.Room = strings.TrimPrefix(s, "#")
		}
	}
	if s := strings.TrimSpace(v.Get("team")); s != "" {
		q.Team = s
	}
	for _, list := range v["kind"] {
		for _, k := range strings.Split(list, ",") {
			if k = strings.TrimSpace(k); k == "" || k == "all" {
				continue
			}
			if err := q.AddKind(k); err != nil {
				return q, err
			}
		}
	}
	switch strings.ToLower(v.Get("has")) {
	case "":
	case "file", "files":
		q.HasFile = true
	default:
		return q, store.ErrBadSearch{Msg: "has must be file"}
	}
	if s := v.Get("after"); s != "" {
		if q.After, err = store.SearchDate(s, false); err != nil {
			return q, err
		}
	}
	if s := v.Get("before"); s != "" {
		if q.Before, err = store.SearchDate(s, false); err != nil {
			return q, err
		}
	}
	if s := v.Get("order"); s != "" {
		if err := q.SetOrder(s); err != nil {
			return q, err
		}
	}
	return q, nil
}

// HighlightAPI turns a snippet's match markers into <b>…</b>, as search
// snippets have always come.
func HighlightAPI(s string) string {
	return strings.NewReplacer(store.HitStart, "<b>", store.HitEnd, "</b>").Replace(s)
}

// search is GET /api/v1/search: messages, replies, tasks, pinned notes and
// file names in what the caller may see.
func (a *API) search(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	q, err := ParseSearchParams(qs)
	if err != nil {
		bad(w, err.Error())
		return
	}
	if q.Empty() {
		bad(w, "q is required: some words, or a filter such as from:@handle or is:task")
		return
	}
	p := principal(r)
	ctx := r.Context()
	// A room named outright must be one the caller may see; a room that is
	// not is the same 404 as everywhere else.
	if q.Room != "" {
		rm, err := a.st.RoomFor(ctx, q.Room, p.MemberID)
		if err != nil || !p.AllowsRoom(rm.ID) {
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				a.fail(w, r, err)
				return
			}
			notFound(w)
			return
		}
		q.Room = rm.ID
	}
	var sc store.SearchScope
	rooms, err := a.st.SearchRoomIDs(ctx, p.MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	for _, id := range rooms {
		if p.AllowsRoom(id) {
			sc.RoomIDs = append(sc.RoomIDs, id)
		}
	}
	if sc.TeamIDs, err = a.visibleTeams(ctx, p); err != nil {
		a.fail(w, r, err)
		return
	}
	// Artifacts the caller can open (0078), as ArtifactAccessFor decides:
	// with artifacts:read, and never through a key limited to rooms.
	if p.Has(authz.ArtifactsRead) && !(p.IsKey() && p.RoomIDs != nil) {
		sc.ArtifactMember, sc.ArtifactPerson = p.MemberID, p.Person()
	}
	page, err := a.st.Search(ctx, sc, q, store.SearchOptions{Cursor: qs.Get("cursor"), Limit: int(qint(r, "limit")), Counts: qs.Get("counts") == "1" || qs.Get("counts") == "true"})
	if err != nil {
		if store.IsBadSearch(err) {
			bad(w, err.Error())
			return
		}
		a.fail(w, r, err)
		return
	}
	for i := range page.Results {
		page.Results[i].Snippet = HighlightAPI(page.Results[i].Snippet)
	}
	writeJSON(w, http.StatusOK, page)
}
