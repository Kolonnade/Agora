package web

// The notifications feed (issue 0030, docs/notifications.md#feed): the bell
// in the sidebar, the panel agora.js opens from it on wide screens, and the
// /notifications page (the bell's link, and the view on phones). The panel
// and the page's live updates load the list from /notifications/list, the
// same "feed-list" template the page renders.

import (
	"bytes"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
)

type feedData struct {
	Entries []feedEntryView
	// Unread: the page shows unread entries only (?unread=1).
	Unread bool
	// Older pages the list (?before=); AllHref and UnreadHref are the
	// filters.
	Older               string
	AllHref, UnreadHref string
	Error               string
}

type feedEntryView struct {
	ID              int64
	RoomID, Room    string
	URL             string
	Senders         string
	Preview         string
	Deleted         bool
	Count           string
	When, WhenISO   string
	Why             []string
	Mentioned, Read bool
	// HideAt (Unix ms) is when a read entry leaves the feed; agora.js
	// drops it then.
	HideAt int64
}

// senderNames is "Alex", "Alex and Sam" or "Alex, Sam and Kim" (newest
// first).
func senderNames(ss []store.FeedSender) string {
	names := make([]string, 0, len(ss))
	for _, s := range ss {
		n := s.Name
		if n == "" {
			n = "@" + s.Handle
		}
		names = append(names, n)
	}
	switch len(names) {
	case 0:
		return "Someone"
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

func feedView(e store.FeedEntry, v *viewer) feedEntryView {
	it := api.NewFeedItem(e)
	now := v.Now.In(v.Loc)
	t := e.UpdatedAt.In(v.Loc)
	fv := feedEntryView{ID: e.ID, RoomID: e.RoomID, Room: e.Room, URL: it.URL, Senders: senderNames(e.Senders), Preview: it.Preview,
		Deleted: e.Deleted, Count: plural(int64(e.Count), "new message", "new messages"), When: when(t, now),
		WhenISO: e.UpdatedAt.UTC().Format(time.RFC3339), Mentioned: e.Mentioned, Read: e.Read()}
	if e.Mentioned {
		fv.Why = append(fv.Why, "mentioned you")
	}
	if e.Assigned {
		fv.Why = append(fv.Why, "assigned you a task")
	}
	if e.Replied {
		fv.Why = append(fv.Why, "replied to you")
	}
	if e.HideAt != nil {
		fv.HideAt = e.HideAt.UnixMilli()
	}
	return fv
}

// feedList loads the list the page and the panel show.
func (u *UI) feedList(r *http.Request, v *viewer) (*feedData, error) {
	q := r.URL.Query()
	unread := q.Get("unread") == "1"
	entries, err := u.st.Feed(r.Context(), v.M.ID, store.FeedQuery{UnreadOnly: unread, Before: q.Get("before"), Limit: store.DefaultFeedLimit})
	if err == store.ErrBadCursor {
		entries, err = u.st.Feed(r.Context(), v.M.ID, store.FeedQuery{UnreadOnly: unread, Limit: store.DefaultFeedLimit})
	}
	if err != nil {
		return nil, err
	}
	d := &feedData{Unread: unread, AllHref: "/notifications", UnreadHref: "/notifications?unread=1"}
	for _, e := range entries {
		d.Entries = append(d.Entries, feedView(e, v))
	}
	if len(entries) == store.DefaultFeedLimit {
		o := url.Values{"before": {store.FeedCursor(entries[len(entries)-1])}}
		if unread {
			o.Set("unread", "1")
		}
		d.Older = "/notifications?" + o.Encode()
	}
	return d, nil
}

// notificationsPage is /notifications.
func (u *UI) notificationsPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	ctx := r.Context()
	side, _, err := u.sidebar(ctx, v, "", "notifications")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	d, err := u.feedList(r, v)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	d.Error = r.URL.Query().Get("error")
	if d.Error != "" {
		d.Error = "Marking everything read didn’t work. Try again."
	}
	p := &page{Title: "Notifications · Agora", Me: &v.M, Side: side, Heading: "Notifications", Data: d}
	cursor, _ := u.st.LatestEventID(ctx)
	p.Live = &liveData{Cursor: cursor, MeID: v.M.ID, Me: v.M.Handle, Page: "notifications"}
	u.render(w, r, http.StatusOK, "notifications", p)
}

// notificationsList is the list alone, for the panel and live updates.
func (u *UI) notificationsList(w http.ResponseWriter, r *http.Request, v *viewer) {
	d, err := u.feedList(r, v)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	var buf bytes.Buffer
	if err := u.pages["notifications"].ExecuteTemplate(&buf, "feed-list", d); err != nil {
		u.serverError(w, r, err)
		return
	}
	unread, err := u.st.FeedUnread(r.Context(), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Feed-Unread", strconv.Itoa(unread))
	_, _ = w.Write(buf.Bytes())
}

// readAllNotifications is the page's "Mark all read" without script.
func (u *UI) readAllNotifications(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, http.MethodPost, "/api/v1/feed/read-all", nil)
	next := "/notifications"
	if r.PostFormValue("unread") == "1" {
		next += "?unread=1"
	}
	if !res.OK() {
		next = "/notifications?error=1"
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}
