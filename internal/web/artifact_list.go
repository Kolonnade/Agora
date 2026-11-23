package web

// Finding artifacts (0078): a card under each room message that links to
// an artifact, and the Artifacts page (/a) with its filters. A card shows
// the artifact's title only to a viewer who may open it: messages are
// rendered for each viewer (msgBuilder, and the live stream's partials),
// so nothing about an artifact reaches anyone else.

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
)

// principal is the viewer as the API sees a signed-in session.
func (v *viewer) principal() *authz.Principal {
	return &authz.Principal{MemberID: v.M.ID, Handle: v.M.Handle, OwnerID: v.M.OwnerID}
}

// person is the person whose artifacts the viewer owns.
func (v *viewer) person() string { return v.principal().Person() }

// maxArtifactCards bounds the cards under one message.
const maxArtifactCards = 3

// artifactLinkRE finds /a/{id} links: relative, or absolute on some origin
// (checked against Agora's own by artifactLinks).
var artifactLinkRE = regexp.MustCompile(`(?i)(https?://[a-z0-9.\-]+(?::[0-9]+)?)?/a/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[1-9a-z]{22})`)

// artifactLinks are the ids of the artifacts body links to, in order, each
// once, at most maxArtifactCards: /a/{id} on Agora's own origin, or a
// relative /a/{id} (not part of some other URL or word).
func artifactLinks(body, origin string) []string {
	var ids []string
	seen := map[string]bool{}
	for _, m := range artifactLinkRE.FindAllStringSubmatchIndex(body, -1) {
		start, end := m[0], m[1]
		if end < len(body) && isIDByte(body[end]) {
			continue // a longer id or word
		}
		if m[2] >= 0 {
			if !strings.EqualFold(body[m[2]:m[3]], origin) {
				continue
			}
		}
		if start > 0 && strings.IndexByte("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._~%-/:@", body[start-1]) >= 0 {
			continue // inside another URL or word
		}
		// The short id (0092) or the UUID; either is the same artifact.
		id, _, ok := shortid.Resolve(body[m[4]:m[5]])
		if !ok {
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
		if len(ids) == maxArtifactCards {
			break
		}
	}
	return ids
}

func isIDByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_'
}

// artifactCard is one card under a message. Allowed is false for an
// artifact the viewer cannot open, or one that doesn't exist: the card is
// then the same neutral "An artifact", with no title or anything else.
type artifactCard struct {
	ID, URL             string
	Allowed             bool
	Title, Description  string
	Owner               string
	Updated, UpdatedISO string
	UpdatedTitle        string
}

// artifactCards are the cards for the artifacts body links to, as v may
// see them. cache keeps each artifact's card for the rest of a page.
func (u *UI) artifactCards(ctx context.Context, v *viewer, body string, cache map[string]artifactCard) []artifactCard {
	ids := artifactLinks(body, u.origin())
	if len(ids) == 0 {
		return nil
	}
	out := make([]artifactCard, 0, len(ids))
	for _, id := range ids {
		c, ok := cache[id]
		if !ok {
			c = u.artifactCard(ctx, v, id)
			if cache != nil {
				cache[id] = c
			}
		}
		out = append(out, c)
	}
	return out
}

func (u *UI) artifactCard(ctx context.Context, v *viewer, id string) artifactCard {
	c := artifactCard{ID: id, URL: "/a/" + shortid.Of(id)}
	art, err := u.st.GetArtifact(ctx, id)
	if err != nil {
		return c
	}
	acc, err := u.cfg.API.ArtifactAccessFor(ctx, v.principal(), art)
	if err != nil || (!acc.View && !art.Public) { // a public artifact's card shows to anyone (0092)
		return c
	}
	c.Allowed, c.Title, c.Description, c.Owner = true, art.Title, art.Description, art.Owner.Name
	if c.Owner == "" {
		c.Owner = "@" + art.Owner.Handle
	}
	c.Updated = lowerFirst(ago(art.UpdatedAt, v.Now))
	c.UpdatedISO = art.UpdatedAt.UTC().Format(time.RFC3339)
	c.UpdatedTitle = art.UpdatedAt.In(v.Loc).Format("Mon 2 Jan 2006 15:04 MST")
	return c
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// origin is Agora's own origin (scheme and host), for absolute links.
func (u *UI) origin() string {
	p, err := url.Parse(u.cfg.BaseURL)
	if err != nil || p.Host == "" {
		return ""
	}
	return p.Scheme + "://" + p.Host
}

// --- the Artifacts page ---

// artifactListData is /a.
type artifactListData struct {
	Show, Room, Team, Q string
	Error               string
	Tabs                []searchFilter
	Rooms               []searchOption
	Teams               []searchOption
	Rows                []artifactRow
	Filtered            bool // a filter or words are set: the empty text says so
	// Pending are the viewer's artifacts pending deletion (0077), with
	// Restore.
	Pending []pendingArtifactView
}

// artifactRow is one artifact on /a.
type artifactRow struct {
	ID, URL, Title, Description string
	Owner, OwnerHandle          string
	Mine                        bool
	Role                        string
	Updated, UpdatedISO         string
	UpdatedTitle                string
	UpdatedBy                   string
}

// artifactListHref is /a with key set to val ("" removes it).
func artifactListHref(qs url.Values, key, val string) string {
	n := url.Values{}
	for k, vs := range qs {
		if k != key && len(vs) > 0 && vs[0] != "" {
			n.Set(k, vs[0])
		}
	}
	if val != "" {
		n.Set(key, val)
	}
	if len(n) == 0 {
		return "/a"
	}
	return "/a?" + n.Encode()
}

// artifactList is GET /a: the artifacts the viewer can open, newest first,
// filtered by show (mine, shared), room, team and words. The words may
// carry in:#room and team:slug, as in search.
func (u *UI) artifactList(w http.ResponseWriter, r *http.Request, v *viewer) {
	ctx := r.Context()
	qs := r.URL.Query()
	d := &artifactListData{Show: qs.Get("show"), Room: strings.TrimPrefix(qs.Get("room"), "#"), Team: qs.Get("team"), Q: qs.Get("q")}
	if d.Show != store.ArtifactsMine && d.Show != store.ArtifactsShared {
		d.Show = store.ArtifactsAll
	}
	side, rooms, err := u.sidebar(ctx, v, "", "artifacts")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	teams, err := u.st.TeamsFor(ctx, v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	if d.Pending, err = u.pendingArtifacts(ctx, v); err != nil {
		u.serverError(w, r, err)
		return
	}
	q := store.ArtifactListQuery{MemberID: v.M.ID, PersonID: v.person(), Show: d.Show, Room: d.Room, Team: d.Team, Limit: 200}
	status := http.StatusOK
	if d.Q != "" {
		sq, err := store.ParseSearch(d.Q)
		if err != nil {
			d.Error = err.Error()
		}
		q.Text = sq.Text
		if sq.Room != "" && q.Room == "" {
			q.Room = sq.Room
		}
		if sq.Team != "" && q.Team == "" {
			q.Team = sq.Team
		}
	}
	d.Filtered = d.Show != "" || q.Room != "" || q.Team != "" || q.Text != ""
	for _, t := range []struct{ label, val string }{{"All", ""}, {"Mine", store.ArtifactsMine}, {"Shared with me", store.ArtifactsShared}} {
		d.Tabs = append(d.Tabs, searchFilter{Label: t.label, Href: artifactListHref(qs, "show", t.val), Current: d.Show == t.val})
	}
	d.Rooms = append(d.Rooms, searchOption{Value: "", Label: "Any room", Selected: d.Room == ""})
	for _, rm := range rooms {
		d.Rooms = append(d.Rooms, searchOption{Value: rm.Slug, Label: "#" + rm.Slug, Selected: strings.EqualFold(d.Room, rm.Slug)})
	}
	d.Teams = append(d.Teams, searchOption{Value: "", Label: "Any team", Selected: d.Team == ""})
	for _, t := range teams {
		d.Teams = append(d.Teams, searchOption{Value: t.Slug, Label: t.Name, Selected: d.Team == t.Slug})
	}
	if d.Error == "" {
		list, err := u.st.ListArtifacts(ctx, q)
		if err != nil {
			u.serverError(w, r, err)
			return
		}
		now := v.Now
		for _, a := range list {
			row := artifactRow{ID: a.ID, URL: "/a/" + shortid.Of(a.ID), Title: a.Title, Description: a.Description,
				Owner: a.Owner.Name, OwnerHandle: a.Owner.Handle, Mine: a.Role == "owner", Role: a.Role,
				Updated: lowerFirst(ago(a.UpdatedAt, now)), UpdatedISO: a.UpdatedAt.UTC().Format(time.RFC3339),
				UpdatedTitle: a.UpdatedAt.In(v.Loc).Format("Mon 2 Jan 2006 15:04 MST")}
			if a.UpdatedBy.ID != a.Owner.ID {
				row.UpdatedBy = a.UpdatedBy.Name
				if row.UpdatedBy == "" {
					row.UpdatedBy = "@" + a.UpdatedBy.Handle
				}
			}
			if row.Owner == "" {
				row.Owner = "@" + a.Owner.Handle
			}
			d.Rows = append(d.Rows, row)
		}
	} else {
		status = http.StatusUnprocessableEntity
		if first, _, _ := strings.Cut(d.Error, " "); !strings.Contains(first, ":") {
			d.Error = strings.ToUpper(d.Error[:1]) + d.Error[1:]
		}
		d.Error += "."
	}
	u.render(w, r, status, "artifacts", &page{Title: "Artifacts · Agora", Me: &v.M, Side: side, Heading: "Artifacts", Data: d})
}
