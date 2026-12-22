// Package stream delivers the event log over WebSocket. One Postgres LISTEN
// connection per process feeds every subscriber, so replicas need no Redis:
// each one hears every NOTIFY and filters for its own connections.
package stream

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/Kolonnade/Krepis/listen"
	"github.com/Kolonnade/Krepis/wake"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// Hub serves the event log to WebSocket connections. Its listen.Hub hears
// Postgres: call Run to start listening.
type Hub struct {
	*listen.Hub[store.Event]

	st  *store.Store
	log *slog.Logger

	// Recheck reports whether a principal is still allowed (key not revoked,
	// member not disabled). Connections are rechecked every RecheckEvery
	// (default a minute).
	Recheck      func(ctx context.Context, p *authz.Principal) bool
	RecheckEvery time.Duration
	// PresenceGrace is how long a page still counts as present after the
	// hub disconnected it (default 10 s): agora.js is back within about two
	// seconds (0198).
	PresenceGrace time.Duration
	// Origins allowed for browser WebSocket connections.
	Origins []string
	// Build is the running server's version, sent in every hello so an open
	// tab that reconnects after a deploy learns it is stale (0080).
	Build string
	// Claims is woken with an owner's id whenever Postgres announces
	// claimable work for that owner on store.ClaimsNotify (0118), so runner
	// claims wait instead of polling.
	Claims *wake.Waker
}

// New returns a hub. Call Run to start listening.
func New(st *store.Store, log *slog.Logger) (*Hub, error) {
	h := &Hub{st: st, log: log, Claims: wake.New()}
	var err error
	h.Hub, err = listen.New(listen.Config[store.Event]{
		Pool:    st.Pool,
		Channel: store.Notify,
		Decode:  h.load,
		On:      map[string]func(string){store.ClaimsNotify: h.Claims.Wake},
		// Announcements may have been missed while not listening: every
		// waiting claim looks again, and every connection is closed, so its
		// client reconnects with its cursor and the replay fills the gap
		// (0198).
		OnListen:       h.Claims.WakeAll,
		ResyncOnListen: true,
		Log:            log,
	})
	if err != nil {
		return nil, err
	}
	return h, nil
}

// load turns a notification, an event's id, into the event.
func (h *Hub) load(ctx context.Context, payload string) (store.Event, error) {
	id, err := strconv.ParseInt(payload, 10, 64)
	if err != nil {
		return store.Event{}, errors.New("the payload is not an event id")
	}
	ev, err := h.st.EventByID(ctx, id)
	if err != nil {
		return ev, skipGone(err)
	}
	// Hydrate live "status" upserts once per broadcast from
	// room_status_entries so step text is never stored in events (0101).
	if ev.Type == "status" {
		var d store.StatusEventData
		if json.Unmarshal(ev.Data, &d) == nil && d.Action == "upsert" && d.ID != "" {
			e, err := h.st.StatusEntryByID(ctx, d.ID)
			if err != nil {
				return ev, skipGone(err) // removed or pruned since
			}
			ev.StatusEntry = &e
		}
	}
	return ev, nil
}

// skipGone makes the hub pass over a row that no longer exists without
// logging it.
func skipGone(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return listen.ErrSkip
	}
	return err
}

// filter decides which events one connection sees.
type filter struct {
	p        *authz.Principal
	firehose bool
	rooms    map[string]bool
	st       *store.Store
}

func (f *filter) refresh(ctx context.Context) error {
	ids, err := f.st.RoomIDsFor(ctx, f.p.MemberID)
	if err != nil {
		return err
	}
	f.rooms = map[string]bool{}
	for id := range ids {
		if f.p.AllowsRoom(id) {
			f.rooms[id] = true
		}
	}
	return nil
}

type inboxData struct {
	KeyID string `json:"key_id"`
}

type memberData struct {
	Member struct {
		ID string `json:"id"`
	} `json:"member"`
	MemberID string `json:"member_id"`
}

type runData struct {
	Agent struct {
		OwnerID string `json:"owner_id"`
	} `json:"agent"`
}

// allow reports whether ev goes to this connection, updating the room set
// for membership changes.
func (f *filter) allow(ctx context.Context, ev store.Event) bool {
	if ev.MemberID != "" {
		if ev.MemberID != f.p.MemberID || !f.p.AllowsRoom(ev.RoomID) {
			return false
		}
		var d inboxData
		_ = json.Unmarshal(ev.Data, &d)
		return d.KeyID == f.p.KeyID
	}
	switch ev.Type {
	case "member.added", "room.created", "room.restored":
		// room.restored: a room whose deletion was cancelled is back for
		// its members (0032).
		var d memberData
		_ = json.Unmarshal(ev.Data, &d)
		if !f.rooms[ev.RoomID] {
			_ = f.refresh(ctx)
		}
	case "room.deleted":
		// Sent when a deletion is scheduled (with delete_at) or done at
		// once: either way the room is gone for its members.
		ok := f.rooms[ev.RoomID]
		delete(f.rooms, ev.RoomID)
		return ok
	case "agent.run":
		// The agents activity page (0038) follows the caller's own agents
		// in every room, including rooms the caller is not in. Only for a
		// signed-in person: keys keep their inbox and room firehose.
		if !f.p.IsKey() && !f.rooms[ev.RoomID] {
			var d runData
			_ = json.Unmarshal(ev.Data, &d)
			return d.Agent.OwnerID != "" && d.Agent.OwnerID == f.p.MemberID
		}
	case "member.removed":
		ok := f.rooms[ev.RoomID]
		var d memberData
		_ = json.Unmarshal(ev.Data, &d)
		if d.MemberID == f.p.MemberID {
			delete(f.rooms, ev.RoomID)
		}
		if !ok || (f.p.IsKey() && !f.firehose && d.MemberID != f.p.MemberID) {
			return false
		}
		return true
	}
	if !f.rooms[ev.RoomID] {
		return false
	}
	// Keys get their inbox by default; the room firehose is opt-in.
	return !f.p.IsKey() || f.firehose
}

// prepare tailors an allowed event for this connection. System status
// upserts (0101) hydrate the live entry (from ev.StatusEntry on broadcast,
// or room_status_entries on ?since= replay), strip step text for viewers
// other than the agent's owner (unless share_steps is on), and compute
// can_stop per viewer. Returns false when a replayed status entry no longer
// exists (removed or pruned).
func (f *filter) prepare(ctx context.Context, ev store.Event) (store.Event, bool) {
	if ev.Type != "status" {
		return ev, true
	}
	var d store.StatusEventData
	if json.Unmarshal(ev.Data, &d) != nil {
		return ev, true
	}
	if d.Action != "upsert" {
		return ev, true
	}
	var raw store.StatusEntry
	if ev.StatusEntry != nil {
		raw = *ev.StatusEntry
	} else if d.ID != "" {
		e, err := f.st.StatusEntryByID(ctx, d.ID)
		if err != nil {
			return ev, false
		}
		raw = e
	} else {
		return ev, false
	}
	tailored := raw.Tailor(f.p.Person(), !f.p.IsAgent())
	out := store.StatusEventData{
		Action:   "upsert",
		Entry:    &tailored,
		ID:       d.ID,
		RunID:    d.RunID,
		ThreadID: d.ThreadID,
	}
	if b, err := json.Marshal(out); err == nil {
		ev.Data = b
	}
	return ev, true
}

// Handler serves GET /api/v1/stream. The principal is already on the context.
func (h *Hub) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := authz.From(r.Context())
		opts := &websocket.AcceptOptions{OriginPatterns: h.Origins}
		if p.IsKey() {
			// A bearer token is not ambient authority, so any origin may use it.
			opts.InsecureSkipVerify = true
		}
		since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
		f := &filter{p: p, firehose: r.URL.Query().Get("firehose") == "1", st: h.st}
		if err := f.refresh(r.Context()); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		c, err := websocket.Accept(w, r, opts)
		if err != nil {
			return
		}
		defer c.CloseNow()
		base := context.WithoutCancel(r.Context())
		// A person's own page reports presence (visible, hidden, heartbeat)
		// for away notifications. Keys and agents are not people on a page:
		// their sockets stay write-only.
		if p.IsKey() || p.IsAgent() {
			h.serve(c.CloseRead(base), c, f, since)
			return
		}
		ctx, cancel := context.WithCancel(base)
		defer cancel()
		connID := store.NewUUID()
		resync := false
		defer func() {
			gone := func() {
				if err := h.st.PresenceGone(base, connID); err != nil {
					h.log.Warn("presence gone", "err", err)
				}
			}
			if resync {
				// The page didn't leave, the hub cut it off. Until it is
				// back, its person isn't away: a message in between must
				// not notify them.
				grace := h.PresenceGrace
				if grace <= 0 {
					grace = 10 * time.Second
				}
				time.AfterFunc(grace, gone)
				return
			}
			gone()
		}()
		go h.readPresence(ctx, cancel, c, p.MemberID, connID)
		resync = h.serve(ctx, c, f, since)
	})
}

// serve sends events until the connection ends. It reports whether the hub
// ended it, for a client that is expected back at once.
func (h *Hub) serve(ctx context.Context, c *websocket.Conn, f *filter, since int64) (resync bool) {
	live, stop := h.Subscribe()
	defer stop()

	send := func(v any) bool {
		b, _ := json.Marshal(v)
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return c.Write(wctx, websocket.MessageText, b) == nil
	}

	head, err := h.st.LatestEventID(ctx)
	if err != nil {
		return false
	}
	last := since
	if since <= 0 {
		last = head
	}
	if !send(map[string]any{"type": "hello", "cursor": last, "member": f.p.Handle, "key": f.p.KeyLabel, "build": h.Build}) {
		return false
	}
	// Replay anything after the client's cursor. Live events that arrive
	// meanwhile wait in the subscription buffer and are deduped below.
	sent := map[int64]bool{}
	replayed := map[int64]bool{}
	var replayedTo int64
	for since > 0 {
		page, err := h.st.EventsAfter(ctx, last, 500)
		if err != nil {
			return false
		}
		for _, ev := range page {
			last, replayedTo = ev.ID, ev.ID
			replayed[ev.ID] = true
			if f.allow(ctx, ev) {
				if out, ok := f.prepare(ctx, ev); ok && !send(out) {
					return false
				}
			}
		}
		if len(page) < 500 {
			break
		}
	}

	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()
	every := h.RecheckEvery
	if every <= 0 {
		every = time.Minute
	}
	recheck := time.NewTicker(every)
	defer recheck.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case ev, ok := <-live:
			if !ok {
				// The client was too slow, or listening was interrupted.
				_ = c.Close(websocket.StatusTryAgainLater, "fell behind; reconnect with ?since=")
				return true
			}
			// Transactions can commit out of id order, so a lower id may
			// arrive after a higher one: dedupe by id rather than skipping
			// everything below a high-water mark.
			// A client without a cursor starts at the hello cursor: a
			// notification for an older event that reaches the hub only
			// after this connection subscribed is not news to it.
			if sent[ev.ID] || (since > 0 && ev.ID <= replayedTo && replayed[ev.ID]) || (since <= 0 && ev.ID <= head) {
				continue
			}
			sent[ev.ID] = true
			if len(sent) > 4096 {
				sent = map[int64]bool{ev.ID: true}
			}
			if ev.ID > last {
				last = ev.ID
			}
			if f.allow(ctx, ev) {
				if out, ok := f.prepare(ctx, ev); ok && !send(out) {
					return false
				}
			}
		case <-ping.C:
			if !send(map[string]any{"type": "ping", "cursor": last}) {
				return false
			}
		case <-recheck.C:
			if h.Recheck != nil && !h.Recheck(ctx, f.p) {
				_ = c.Close(websocket.StatusPolicyViolation, "credentials no longer valid")
				return false
			}
		}
	}
}

// presenceMsg is what a page sends: {"type":"presence","visible":true}
// on load, on visibilitychange and as its heartbeat. A room's chat page
// adds "room" (its id), so its messages don't make feed entries (0030).
type presenceMsg struct {
	Type    string  `json:"type"`
	Visible *bool   `json:"visible"`
	Room    *string `json:"room"`
}

// readPresence reads the page's presence reports until the socket closes,
// then cancels ctx (the read side doubles as close detection, as CloseRead
// did). Each report is stored with the time it arrived; a socket silent for
// store.PresenceTTL counts as gone even if this process dies.
func (h *Hub) readPresence(ctx context.Context, cancel context.CancelFunc, c *websocket.Conn, memberID, connID string) {
	defer cancel()
	c.SetReadLimit(1024)
	if err := h.st.PrunePresence(ctx); err != nil {
		h.log.Warn("presence prune", "err", err)
	}
	visible, room := false, ""
	for {
		typ, b, err := c.Read(ctx)
		if err != nil {
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		var m presenceMsg
		if json.Unmarshal(b, &m) != nil || (m.Type != "presence" && m.Type != "heartbeat") {
			continue
		}
		if m.Visible != nil {
			visible = *m.Visible
		}
		if m.Room != nil {
			room = *m.Room
		}
		if err := h.st.SetPresenceIn(ctx, connID, memberID, room, visible); err != nil && ctx.Err() == nil {
			h.log.Warn("presence", "err", err)
		}
	}
}

// Wait blocks until ctx ends, or returns true when it is time to look in p's
// inbox: an event for it arrived, or one may have been missed. It backs the
// long-poll form of GET /api/v1/inbox?wait=.
func (h *Hub) Wait(ctx context.Context, p *authz.Principal) bool {
	live, stop := h.Subscribe()
	defer stop()
	f := &filter{p: p, st: h.st, rooms: map[string]bool{}}
	for {
		select {
		case <-ctx.Done():
			return false
		case ev, ok := <-live:
			if !ok {
				return true
			}
			if ev.MemberID != "" && f.allow(ctx, ev) {
				return true
			}
		}
	}
}
