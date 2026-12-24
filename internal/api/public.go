package api

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// The public API (0019; docs/api.md): read-only, no account, under
// /api/v1/public. It serves only what a room's owner made public, and the
// server's own description. It never looks at credentials: a request with a
// key or a session gets exactly what an anonymous one gets, so a response
// is the same for everyone and can be cached. Each client address is rate
// limited. Every refusal of a room, message or file is the same 404, from
// one query that does the same work whether the thing is private, deleted
// or never existed.

// PublicPrefix is where the public API lives.
const PublicPrefix = "/api/v1/public"

// PublicRoutes lists the public API, in the order the docs show it. They
// need no credentials and are GET only.
var PublicRoutes = []Route{
	{"GET", "/api/v1/public", "", false, "The server: name, API version, the public room count and where the docs, OpenAPI and both MCP endpoints are"},
	{"GET", "/api/v1/public/rooms", "", false, "Public rooms, by slug: ?after=<slug> for the next page, ?limit= (at most 100)"},
	{"GET", "/api/v1/public/rooms/{room}", "", false, "One public room"},
	{"GET", "/api/v1/public/rooms/{room}/messages", "", false, "A public room's messages: the latest page, ?before=seq, ?since=seq, ?thread=id, ?limit= (at most 100)"},
	{"GET", "/api/v1/public/rooms/{room}/pins", "", false, "A public room's pinned notes, oldest first"},
	{"GET", "/api/v1/public/rooms/{room}/assets", "", false, "A public room's files, newest first: ?before=<RFC 3339 time>, ?limit= (at most 100)"},
	{"GET", "/api/v1/public/messages/{id}", "", false, "One message in a public room"},
	{"GET", "/api/v1/public/messages/{id}/thread", "", false, "A message in a public room and its replies (?since=seq)"},
	{"GET", "/api/v1/public/assets/{id}", "", false, "A public room's file: metadata and download URL"},
	{"GET", "/api/v1/public/assets/{id}/content", "", false, "Download a public room's file. A photo, video or recording comes without its location and other metadata"},
	{"GET", "/api/v1/public/assets/{id}/content/{variant}", "", false, "Download an image variant (thumb, display) of a public room's file"},
	{"GET", "/api/v1/public/search", "", false, "Search public rooms: messages, replies, pinned notes and file names. ?q= (words and from:, in:, has:file, after:, before:), ?kind=, ?room=, ?cursor=, ?limit= (at most 25). No tasks and no team: filter"},
}

// Limits of the public API.
const (
	publicPageMax   = 100
	publicSearchMax = 25
	// DefaultPublicRate is requests per minute per client address.
	DefaultPublicRate = 120
)

func (a *API) publicRoutes() {
	h := map[string]http.HandlerFunc{
		"GET /api/v1/public":                               a.publicInfo,
		"GET /api/v1/public/rooms":                         a.publicRooms,
		"GET /api/v1/public/rooms/{room}":                  a.publicRoom,
		"GET /api/v1/public/rooms/{room}/messages":         a.publicMessages,
		"GET /api/v1/public/rooms/{room}/pins":             a.publicPins,
		"GET /api/v1/public/rooms/{room}/assets":           a.publicAssets,
		"GET /api/v1/public/messages/{id}":                 a.publicMessage,
		"GET /api/v1/public/messages/{id}/thread":          a.publicThread,
		"GET /api/v1/public/assets/{id}":                   a.publicAsset,
		"GET /api/v1/public/assets/{id}/content":           a.publicDownload,
		"GET /api/v1/public/assets/{id}/content/{variant}": a.publicDownload,
		"GET /api/v1/public/search":                        a.publicSearch,
	}
	a.pub = http.NewServeMux()
	for _, rt := range PublicRoutes {
		pat := rt.Method + " " + rt.Path
		fn, ok := h[pat]
		if !ok {
			panic("api: no handler for " + pat)
		}
		a.pub.HandleFunc(pat, fn)
	}
	a.pub.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { notFound(w) })
}

// IsPublicPath reports whether path is in the public API.
func IsPublicPath(path string) bool {
	return path == PublicPrefix || strings.HasPrefix(path, PublicPrefix+"/")
}

// servePublic is the front of the public API: GET and HEAD only, any
// origin (nothing is credentialed), rate limited per client address.
func (a *API) servePublic(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	if r.Method == http.MethodOptions {
		h.Set("Access-Control-Allow-Methods", "GET, HEAD")
		h.Set("Access-Control-Max-Age", "86400")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "the public API is read-only")
		return
	}
	if !a.pubRate.allow(a.clientAddr(r)) {
		h.Set("Retry-After", "30")
		writeErr(w, http.StatusTooManyRequests, "rate_limited", "too many requests from this address; slow down, or use an API key")
		return
	}
	a.pub.ServeHTTP(w, r)
}

// clientAddr is the address the public rate limit counts: the peer, or,
// behind a trusted reverse proxy, the last address in X-Forwarded-For that
// is not itself a trusted proxy. An IPv6 client counts by its /64, since one
// host usually holds the whole prefix.
func (a *API) clientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	ip = ip.Unmap()
	if a.trustedProxy(ip) {
		var hops []string
		for _, v := range r.Header.Values("X-Forwarded-For") {
			hops = append(hops, strings.Split(v, ",")...)
		}
		for i := len(hops) - 1; i >= 0; i-- {
			hop, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
			if err != nil {
				break
			}
			ip = hop.Unmap()
			if !a.trustedProxy(ip) {
				break
			}
		}
	}
	if ip.Is6() {
		p, _ := ip.Prefix(64)
		return p.String()
	}
	return ip.String()
}

func (a *API) trustedProxy(ip netip.Addr) bool {
	if a.cfg.TrustedProxies == nil {
		return ip.IsLoopback()
	}
	for _, p := range a.cfg.TrustedProxies {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// writePublic answers a public read: the same for every caller, so shared
// caches may keep it briefly (an unpublished room drops out within a minute).
func writePublic(w http.ResponseWriter, v any) {
	w.Header().Set("Cache-Control", "public, max-age=30")
	writeJSON(w, http.StatusOK, v)
}

// publicFail answers a failed public lookup: not found for anything the
// store does not return, logged 500 for real errors.
func (a *API) publicFail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrNotFound) {
		notFound(w)
		return
	}
	a.fail(w, r, err)
}

// --- public shapes: only what a public reader may see ---

// PublicAuthor is who wrote something, as the public sees them: no member
// id, email or avatar.
type PublicAuthor struct {
	Handle string `json:"handle"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
}

// PublicFile is a public room's file.
type PublicFile struct {
	ID          string    `json:"id"`
	Filename    string    `json:"filename"`
	ContentType string    `json:"content_type"`
	Size        int64     `json:"size"`
	Kind        string    `json:"kind"`
	Width       *int      `json:"width,omitempty"`
	Height      *int      `json:"height,omitempty"`
	Variants    []string  `json:"variants"`
	CreatedAt   time.Time `json:"created_at"`
	URL         string    `json:"url"`
}

// PublicMessage is a message in a public room.
type PublicMessage struct {
	ID          string       `json:"id"`
	Room        string       `json:"room"`
	Seq         int64        `json:"seq"`
	ThreadID    *string      `json:"thread_id"`
	Author      PublicAuthor `json:"author"`
	Body        string       `json:"body"`
	Attachments []PublicFile `json:"attachments"`
	ReplyCount  int          `json:"reply_count"`
	LastReplyAt *time.Time   `json:"last_reply_at"`
	CreatedAt   time.Time    `json:"created_at"`
	EditedAt    *time.Time   `json:"edited_at"`
	Deleted     bool         `json:"deleted"`
}

// PublicPin is a public room's pinned note.
type PublicPin struct {
	ID        string       `json:"id"`
	Kind      string       `json:"kind"`
	MessageID *string      `json:"message_id"`
	Body      string       `json:"body"`
	Author    PublicAuthor `json:"author"`
	CreatedAt time.Time    `json:"created_at"`
}

// PublicResult is one public search match.
type PublicResult struct {
	Kind        string       `json:"kind"`
	ID          string       `json:"id"`
	Room        string       `json:"room"`
	MessageID   *string      `json:"message_id"`
	ThreadID    *string      `json:"thread_id"`
	Seq         int64        `json:"seq"`
	Author      PublicAuthor `json:"author"`
	Title       string       `json:"title,omitempty"`
	Pinned      bool         `json:"pinned"`
	Snippet     string       `json:"snippet"`
	CreatedAt   time.Time    `json:"created_at"`
	ContentType string       `json:"content_type,omitempty"`
	Size        int64        `json:"size,omitempty"`
}

func publicAuthor(a store.Author) PublicAuthor {
	return PublicAuthor{Handle: a.Handle, Name: a.Name, Kind: a.Kind}
}

func (a *API) publicFile(s store.Asset) PublicFile {
	f := PublicFile{ID: s.ID, Filename: s.Filename, ContentType: s.ContentType, Size: s.Size, Kind: s.Kind,
		Width: s.Width, Height: s.Height, Variants: []string{}, CreatedAt: s.CreatedAt,
		URL: strings.TrimSuffix(a.cfg.BaseURL, "/") + PublicPrefix + "/assets/" + s.ID + "/content"}
	for _, v := range s.Variants {
		f.Variants = append(f.Variants, v.Name)
	}
	return f
}

func (a *API) publicMessageOf(m store.Message) PublicMessage {
	out := PublicMessage{ID: m.ID, Room: m.Room, Seq: m.Seq, ThreadID: m.ThreadID, Author: publicAuthor(m.Author), Body: m.Body,
		Attachments: []PublicFile{}, ReplyCount: m.ReplyCount, LastReplyAt: m.LastReplyAt, CreatedAt: m.CreatedAt, EditedAt: m.EditedAt, Deleted: m.Deleted}
	for _, s := range m.Attachments {
		if s.Status == "ready" {
			out.Attachments = append(out.Attachments, a.publicFile(s))
		}
	}
	return out
}

func (a *API) publicMessageList(ms []store.Message) []PublicMessage {
	out := make([]PublicMessage, 0, len(ms))
	for _, m := range ms {
		out = append(out, a.publicMessageOf(m))
	}
	return out
}

func (a *API) publicRoomURL(slug string) string {
	return strings.TrimSuffix(a.cfg.BaseURL, "/") + PublicPrefix + "/rooms/" + slug
}

func (a *API) publicRoomOut(rm store.PublicRoom) map[string]any {
	return map[string]any{"slug": rm.Slug, "name": rm.Name, "topic": rm.Topic, "last_seq": rm.LastSeq, "created_at": rm.CreatedAt,
		"published_at": rm.PublishedAt, "retired": rm.RetiredAt != nil, "url": a.publicRoomURL(rm.Slug)}
}

// publicLimit reads ?limit=, defaulting to def and capped at max.
func publicLimit(r *http.Request, def, max int) int {
	n := int(qint(r, "limit"))
	if n <= 0 {
		return def
	}
	return min(n, max)
}

// --- handlers ---

func (a *API) publicInfo(w http.ResponseWriter, r *http.Request) {
	n, err := a.st.PublicRoomCount(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	base := strings.TrimSuffix(a.cfg.BaseURL, "/")
	writePublic(w, map[string]any{
		"name":         "Agora",
		"api_version":  "1",
		"public_rooms": n,
		"links": map[string]string{
			"public_api":  base + PublicPrefix,
			"openapi":     base + "/api/v1/openapi.json",
			"llms_txt":    base + "/llms.txt",
			"agent_guide": base + "/docs/agents.md",
			"mcp_public":  base + "/mcp/public",
			"mcp":         base + "/mcp",
		},
		"access": "Public rooms are readable here without an account; everything else needs an API key (Authorization: Bearer agora_...) made by a member.",
	})
}

func (a *API) publicRooms(w http.ResponseWriter, r *http.Request) {
	limit := publicLimit(r, 50, publicPageMax)
	rooms, err := a.st.PublicRooms(r.Context(), r.URL.Query().Get("after"), limit+1)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	next := ""
	if len(rooms) > limit {
		rooms = rooms[:limit]
		next = rooms[limit-1].Slug
	}
	out := make([]map[string]any, 0, len(rooms))
	for _, rm := range rooms {
		out = append(out, a.publicRoomOut(rm))
	}
	writePublic(w, map[string]any{"rooms": out, "next_after": next})
}

// pubRoom loads the public room named in the path.
func (a *API) pubRoom(w http.ResponseWriter, r *http.Request) (store.PublicRoom, bool) {
	rm, err := a.st.PublicRoomByRef(r.Context(), r.PathValue("room"))
	if err != nil {
		a.publicFail(w, r, err)
		return rm, false
	}
	return rm, true
}

func (a *API) publicRoom(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.pubRoom(w, r)
	if !ok {
		return
	}
	writePublic(w, map[string]any{"room": a.publicRoomOut(rm)})
}

func (a *API) publicMessages(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.pubRoom(w, r)
	if !ok {
		return
	}
	thread := r.URL.Query().Get("thread")
	if thread != "" && !store.IsUUID(thread) {
		notFound(w)
		return
	}
	o := store.ListOptions{ThreadID: thread, Since: qint(r, "since"), Before: qint(r, "before"), Limit: publicLimit(r, 50, publicPageMax)}
	msgs, err := a.st.ListMessages(r.Context(), rm.ID, o)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writePublic(w, map[string]any{"room": rm.Slug, "messages": a.publicMessageList(msgs), "last_seq": rm.LastSeq})
}

func (a *API) publicPins(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.pubRoom(w, r)
	if !ok {
		return
	}
	pins, err := a.st.ListPins(r.Context(), rm.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := make([]PublicPin, 0, len(pins))
	for _, p := range pins {
		out = append(out, PublicPin{ID: p.ID, Kind: p.Kind, MessageID: p.MessageID, Body: p.Body, Author: publicAuthor(p.Author), CreatedAt: p.CreatedAt})
	}
	writePublic(w, map[string]any{"room": rm.Slug, "pins": out})
}

func (a *API) publicAssets(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.pubRoom(w, r)
	if !ok {
		return
	}
	var before time.Time
	if s := r.URL.Query().Get("before"); s != "" {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			bad(w, "before must be an RFC 3339 time")
			return
		}
		before = t
	}
	list, err := a.st.ListAssets(r.Context(), rm.ID, before, publicLimit(r, 50, publicPageMax))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := make([]PublicFile, 0, len(list))
	for _, s := range list {
		out = append(out, a.publicFile(s))
	}
	writePublic(w, map[string]any{"room": rm.Slug, "assets": out})
}

func (a *API) publicMessage(w http.ResponseWriter, r *http.Request) {
	m, _, err := a.st.PublicMessage(r.Context(), r.PathValue("id"))
	if err != nil {
		a.publicFail(w, r, err)
		return
	}
	writePublic(w, map[string]any{"message": a.publicMessageOf(m)})
}

func (a *API) publicThread(w http.ResponseWriter, r *http.Request) {
	m, rm, err := a.st.PublicMessage(r.Context(), r.PathValue("id"))
	if err != nil {
		a.publicFail(w, r, err)
		return
	}
	root := m
	if m.ThreadID != nil {
		// A reply: its root is in the same (public) room.
		if root, err = a.st.MessageByID(r.Context(), *m.ThreadID); err != nil || root.RoomID != rm.ID {
			if err == nil {
				err = store.ErrNotFound
			}
			a.publicFail(w, r, err)
			return
		}
	}
	replies, err := a.st.ListMessages(r.Context(), rm.ID, store.ListOptions{ThreadID: root.ID, Since: qint(r, "since"), Limit: 200})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writePublic(w, map[string]any{"message": a.publicMessageOf(root), "replies": a.publicMessageList(replies)})
}

func (a *API) publicAsset(w http.ResponseWriter, r *http.Request) {
	s, rm, err := a.st.PublicAsset(r.Context(), r.PathValue("id"))
	if err != nil {
		a.publicFail(w, r, err)
		return
	}
	writePublic(w, map[string]any{"asset": a.publicFile(s), "room": rm.Slug})
}

func (a *API) publicDownload(w http.ResponseWriter, r *http.Request) {
	s, rm, err := a.st.PublicAsset(r.Context(), r.PathValue("id"))
	if err != nil {
		a.publicFail(w, r, err)
		return
	}
	a.sendAsset(w, r, s, rm.Bucket, "public, max-age=300", "cross-origin", true)
}

func (a *API) publicSearch(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	q, err := ParseSearchParams(qs)
	if err != nil {
		bad(w, err.Error())
		return
	}
	if q.Team != "" {
		bad(w, "team: is not available in public search")
		return
	}
	for _, k := range q.Kinds {
		if k == store.KindTask {
			bad(w, "tasks are never public; kind must be message, reply, pin or file")
			return
		}
	}
	if q.Empty() {
		bad(w, "q is required: some words, or a filter such as from:@handle or in:#room")
		return
	}
	ctx := r.Context()
	if q.Room != "" {
		rm, err := a.st.PublicRoomByRef(ctx, q.Room)
		if err != nil {
			a.publicFail(w, r, err)
			return
		}
		q.Room = rm.ID
	}
	ids, err := a.st.PublicRoomIDs(ctx)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	// Only rooms: no TeamIDs, so tasks never match.
	page, err := a.st.Search(ctx, store.SearchScope{RoomIDs: ids}, q, store.SearchOptions{Cursor: qs.Get("cursor"), Limit: publicLimit(r, 25, publicSearchMax)})
	if err != nil {
		if store.IsBadSearch(err) {
			bad(w, err.Error())
			return
		}
		a.fail(w, r, err)
		return
	}
	out := make([]PublicResult, 0, len(page.Results))
	for _, s := range page.Results {
		if s.Kind == store.KindTask {
			continue
		}
		out = append(out, PublicResult{Kind: s.Kind, ID: s.ID, Room: s.Room, MessageID: s.MessageID, ThreadID: s.ThreadID, Seq: s.Seq,
			Author: publicAuthor(s.Author), Title: s.Title, Pinned: s.Pinned, Snippet: HighlightAPI(s.Snippet), CreatedAt: s.CreatedAt,
			ContentType: s.ContentType, Size: s.Size})
	}
	writePublic(w, map[string]any{"results": out, "next_cursor": page.Next, "order": page.Order})
}

// --- publishing (authenticated) ---

func (a *API) publicState(w http.ResponseWriter, r *http.Request, rm store.Room) {
	at, err := a.st.RoomPublishedAt(r.Context(), rm.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := map[string]any{"room": rm.Slug, "public": at != nil, "published_at": at}
	if at != nil {
		out["url"] = a.publicRoomURL(rm.Slug)
	}
	writeJSON(w, http.StatusOK, out)
}

// getRoomPublic is GET /api/v1/rooms/{room}/public.
func (a *API) getRoomPublic(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	a.publicState(w, r, rm)
}

// publishRoom is PUT /api/v1/rooms/{room}/public: the owner, from a browser
// session (never a key: an agent reading untrusted messages must not be
// able to publish a room), makes the room readable by anyone.
func (a *API) publishRoom(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok || !ownerOnly(w, rm) {
		return
	}
	was, err := a.st.RoomPublishedAt(r.Context(), rm.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if _, err := a.st.PublishRoom(r.Context(), rm.ID, principal(r).MemberID); err != nil {
		a.fail(w, r, err)
		return
	}
	if was == nil {
		a.audit(r, "room.publish", rm.ID, rm.Slug)
		a.publicNotice(r, rm, "**Made this room public.** Anyone, without an account, can now read its messages, pinned notes and files, at "+
			a.publicRoomURL(rm.Slug)+" and through Agora's public MCP. Its members, tasks and runs stay private. The owner can make it private again in the room's settings.")
	}
	a.publicState(w, r, rm)
}

// unpublishRoom is DELETE /api/v1/rooms/{room}/public: the owner makes the
// room private again. A key with rooms:manage may: it only narrows.
func (a *API) unpublishRoom(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok || !ownerOnly(w, rm) {
		return
	}
	was, err := a.st.UnpublishRoom(r.Context(), rm.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if was {
		a.audit(r, "room.unpublish", rm.ID, rm.Slug)
		a.publicNotice(r, rm, "**Made this room private again.** It can no longer be read without an account.")
	}
	a.publicState(w, r, rm)
}

// publicNotice tells the room it was published or made private: a notice
// wakes nobody. A retired room still takes it, as the server's own notice.
func (a *API) publicNotice(r *http.Request, rm store.Room, body string) {
	p := principal(r)
	post := store.Post{RoomID: rm.ID, AuthorID: p.MemberID, KeyID: p.KeyID, KeyLabel: p.KeyLabel, Body: body, Notice: true, System: rm.RetiredAt != nil}
	if _, err := a.st.PostMessage(r.Context(), post, a.cfg.Limits); err != nil {
		a.log.Warn("public notice", "room", rm.Slug, "err", err)
	}
}

// PublicHandler serves the public API in-process without the per-address
// limit, for the public MCP, which applies the limit to its own requests.
// Never mount it: Handler serves the public API to the network.
func (a *API) PublicHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !IsPublicPath(r.URL.Path) || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			notFound(w)
			return
		}
		a.pub.ServeHTTP(w, r)
	})
}

// ClientAddr is the client address the public rate limit counts for r.
func (a *API) ClientAddr(r *http.Request) string { return a.clientAddr(r) }

// AllowPublic counts one public request from addr and reports whether it is
// within the limit.
func (a *API) AllowPublic(addr string) bool { return a.pubRate.allow(addr) }
