package api

// The in-app notifications feed (issue 0030, docs/notifications.md#feed):
// one entry per stretch of new messages in a room the person wasn't
// viewing. People only: agents have their inbox.

import (
	"errors"
	"net/http"

	"github.com/Kolonnade/Agora/internal/push"
	"github.com/Kolonnade/Agora/internal/store"
)

// FeedPreviewLen is about how many characters of the newest message an
// entry shows.
const FeedPreviewLen = 120

// FeedItem is one entry as the API returns it: the entry, a one-line
// preview of its newest message, its link and whether it was read.
type FeedItem struct {
	store.FeedEntry
	Preview string `json:"preview"`
	URL     string `json:"url"`
	Read    bool   `json:"read"`
}

// NewFeedItem adds the preview and the link to an entry.
func NewFeedItem(e store.FeedEntry) FeedItem {
	return FeedItem{FeedEntry: e, Preview: push.Preview(e.Body, FeedPreviewLen), URL: e.Path(), Read: e.Read()}
}

// getFeed lists the caller's feed, newest first: ?unread=1 for unread
// entries only, ?before= (next_before of the last page) and ?limit=.
func (a *API) getFeed(w http.ResponseWriter, r *http.Request) {
	if !personOnly(w, r) {
		return
	}
	p := principal(r)
	q := r.URL.Query()
	limit := int(qint(r, "limit"))
	if limit <= 0 || limit > store.MaxFeedLimit {
		limit = store.DefaultFeedLimit
	}
	entries, err := a.st.Feed(r.Context(), p.MemberID, store.FeedQuery{UnreadOnly: q.Get("unread") == "1" || q.Get("unread") == "true",
		Before: q.Get("before"), Limit: limit})
	if errors.Is(err, store.ErrBadCursor) {
		bad(w, "before is not a cursor from this feed; start again without it")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	unread, err := a.st.FeedUnread(r.Context(), p.MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	items := []FeedItem{}
	for _, e := range entries {
		if p.AllowsRoom(e.RoomID) {
			items = append(items, NewFeedItem(e))
		}
	}
	out := map[string]any{"entries": items, "unread": unread}
	if len(entries) == limit {
		out["next_before"] = store.FeedCursor(entries[len(entries)-1])
	}
	writeJSON(w, http.StatusOK, out)
}

// readFeedRoom marks a room's entries read, as visiting it does: the room
// is read to its newest message and its mentions acknowledged.
func (a *API) readFeedRoom(w http.ResponseWriter, r *http.Request) {
	if !personOnly(w, r) {
		return
	}
	var in struct {
		Room string `json:"room"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Room == "" {
		bad(w, "room is required (its slug or id)")
		return
	}
	p := principal(r)
	rm, err := a.st.RoomFor(r.Context(), in.Room, p.MemberID)
	if err != nil || !p.AllowsRoom(rm.ID) {
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			a.fail(w, r, err)
			return
		}
		notFound(w)
		return
	}
	if err := a.st.MarkRead(r.Context(), rm.ID, p.MemberID, rm.LastSeq); err != nil {
		a.fail(w, r, err)
		return
	}
	if err := a.st.AckRoom(r.Context(), p.MemberID, rm.ID); err != nil {
		a.fail(w, r, err)
		return
	}
	a.feedCounts(w, r, map[string]any{"room": rm.Slug})
}

// readFeedAll is "Mark all read".
func (a *API) readFeedAll(w http.ResponseWriter, r *http.Request) {
	if !personOnly(w, r) {
		return
	}
	p := principal(r)
	n, err := a.st.ReadAllFeed(r.Context(), p.MemberID, p.AllowsRoom)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.feedCounts(w, r, map[string]any{"rooms": n})
}

func (a *API) feedCounts(w http.ResponseWriter, r *http.Request, out map[string]any) {
	unread, err := a.st.FeedUnread(r.Context(), principal(r).MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out["unread"] = unread
	writeJSON(w, http.StatusOK, out)
}
