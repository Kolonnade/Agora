package store

// The in-app notifications feed (issue 0030, docs/notifications.md#feed).
// A message in a room a person isn't viewing starts or extends that room's
// unread entry for them; reading the room (last_read_seq) marks it read,
// and a read entry is shown for FeedReadTTL more. Unlike notification items
// (away notifications), entries don't depend on being away or on the
// notify level: they're the in-app view of what happened.

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Feed timing.
const (
	// DefaultFeedReadTTL is how long a read entry stays in view.
	DefaultFeedReadTTL = 10 * time.Minute
	// FeedKeep is how long entries are kept after they're read (never
	// shown, only history).
	FeedKeep = 30 * 24 * time.Hour
	// feedSenders is how many of the latest senders an entry keeps.
	feedSenders = 3
)

func (s *Store) feedReadTTL() time.Duration {
	if s.FeedReadTTL > 0 {
		return s.FeedReadTTL
	}
	return DefaultFeedReadTTL
}

// FeedSender is one of an entry's latest senders.
type FeedSender struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
	Agent  bool   `json:"agent"`
}

// FeedEntry is one stretch of new messages in a room, for one person.
type FeedEntry struct {
	ID       int64  `json:"id"`
	RoomID   string `json:"room_id"`
	Room     string `json:"room"`
	RoomName string `json:"room_name"`
	// FirstMessageID is the first unread message of the stretch (the
	// link opens the room there), LastMessageID the newest.
	FirstMessageID string `json:"first_message_id,omitempty"`
	LastMessageID  string `json:"last_message_id,omitempty"`
	FirstSeq       int64  `json:"first_seq"`
	LastSeq        int64  `json:"last_seq"`
	Count          int    `json:"count"`
	// Senders are the latest senders, newest first (at most three).
	Senders []FeedSender `json:"senders"`
	// Body is the newest message's text (untrusted); the API and pages
	// show a one-line preview of it. Deleted when the message was.
	Body    string `json:"-"`
	Deleted bool   `json:"deleted,omitempty"`
	// Why the person is addressed: an @mention, a task assigned to them,
	// a reply in their thread.
	Mentioned bool `json:"mentioned"`
	Assigned  bool `json:"assigned"`
	Replied   bool `json:"replied"`
	// ThreadID and ThreadMessageID: the latest thread reply addressed to
	// them; the entry then links to that thread.
	ThreadID        string     `json:"thread_id,omitempty"`
	ThreadMessageID string     `json:"thread_message_id,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	ReadAt          *time.Time `json:"read_at,omitempty"`
	// HideAt is when a read entry leaves the feed.
	HideAt *time.Time `json:"hide_at,omitempty"`
}

// Read reports whether the entry was read.
func (e FeedEntry) Read() bool { return e.ReadAt != nil }

// Path is where the entry leads: the thread at the reply addressed to the
// person, else the room at the stretch's first unread message.
func (e FeedEntry) Path() string {
	room := "/r/" + pathEscape(e.Room)
	if e.ThreadID != "" {
		p := room + "/t/" + e.ThreadID
		if e.ThreadMessageID != "" {
			p += "?at=" + e.ThreadMessageID + "#tm-" + e.ThreadMessageID
		}
		return p
	}
	if e.FirstMessageID != "" {
		return room + "?at=" + e.FirstMessageID + "#m-" + e.FirstMessageID
	}
	return room
}

// pathEscape escapes a room slug for a path (slugs are already safe; this
// keeps it so if that changes).
func pathEscape(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// feedMessage records a new message in the feed of everyone in the room
// who isn't viewing it, inside the message's transaction. Inbox rows are
// already written: they say who is mentioned, assigned or replied to.
//
// Nobody gets an entry for their own message, an agent never gets one, and
// a muted room makes entries only for @mentions. "Viewing" is a visible,
// live page showing the room's chat (presence.room_id).
func (s *Store) feedMessage(ctx context.Context, tx pgx.Tx, msgID, roomID, authorID, threadID string, seq int64) error {
	now := s.now()
	rows, err := tx.Query(ctx, `
		WITH addressed AS (
			SELECT member_id, bool_or(reason = 'mention') AS m, bool_or(reason = 'reply') AS r, bool_or(reason = 'assignment') AS a
			FROM inbox WHERE message_id = $1 AND key_id IS NULL AND reason IN ('mention', 'reply', 'assignment')
			GROUP BY member_id),
		t AS (
			SELECT rm.member_id, COALESCE(a.m, false) AS m, COALESCE(a.r, false) AS r, COALESCE(a.a, false) AS a
			FROM room_members rm
			JOIN members mb ON mb.id = rm.member_id AND mb.kind = 'person' AND mb.status = 'active'
			LEFT JOIN addressed a ON a.member_id = rm.member_id
			WHERE rm.room_id = $2 AND rm.member_id <> $3 AND rm.last_read_seq < $4
			  AND (NOT rm.muted OR COALESCE(a.m, false))
			  AND NOT EXISTS (SELECT 1 FROM presence pr WHERE pr.member_id = rm.member_id AND pr.visible
			                  AND pr.room_id = $2 AND pr.last_seen > $7))
		INSERT INTO feed_entries AS f (member_id, room_id, first_message_id, last_message_id, first_seq, last_seq, count,
			sender_ids, mentioned, replied, assigned, thread_id, thread_message_id, created_at, updated_at)
		SELECT member_id, $2, $1, $1, $4, $4, 1, ARRAY[$3::uuid], m, r, a,
			CASE WHEN (m OR r OR a) THEN NULLIF($5, '')::uuid END,
			CASE WHEN (m OR r OR a) AND $5 <> '' THEN $1::uuid END, $6, $6
		FROM t
		ON CONFLICT (member_id, room_id) WHERE read_at IS NULL DO UPDATE SET
			last_message_id = EXCLUDED.last_message_id,
			last_seq = GREATEST(f.last_seq, EXCLUDED.last_seq),
			count = f.count + 1,
			sender_ids = (ARRAY[$3::uuid] || array_remove(f.sender_ids, $3::uuid))[1:`+strconv.Itoa(feedSenders)+`],
			mentioned = f.mentioned OR EXCLUDED.mentioned,
			replied = f.replied OR EXCLUDED.replied,
			assigned = f.assigned OR EXCLUDED.assigned,
			thread_id = COALESCE(EXCLUDED.thread_id, f.thread_id),
			thread_message_id = COALESCE(EXCLUDED.thread_message_id, f.thread_message_id),
			updated_at = EXCLUDED.updated_at
		RETURNING f.member_id::text, f.id, f.count, (xmax = 0)`,
		msgID, roomID, authorID, seq, threadID, now, now.Add(-PresenceTTL))
	if err != nil {
		return err
	}
	type touched struct {
		member string
		id     int64
		count  int
		isNew  bool
	}
	var got []touched
	for rows.Next() {
		var t touched
		if err := rows.Scan(&t.member, &t.id, &t.count, &t.isNew); err != nil {
			rows.Close()
			return err
		}
		got = append(got, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(got) == 0 {
		return err
	}
	var slug, sender string
	if err := tx.QueryRow(ctx, `SELECT r.slug, COALESCE(NULLIF(m.name, ''), m.handle) FROM rooms r, members m WHERE r.id = $1 AND m.id = $2`,
		roomID, authorID).Scan(&slug, &sender); err != nil {
		return err
	}
	for _, t := range got {
		unread, err := feedUnread(ctx, tx, t.member)
		if err != nil {
			return err
		}
		if _, err := emit(ctx, tx, "", t.member, "feed.updated", map[string]any{
			"id": t.id, "room": slug, "room_id": roomID, "new": t.isNew, "count": t.count, "sender": sender, "unread": unread,
		}); err != nil {
			return err
		}
	}
	return nil
}

// feedAssigned flags the unread entry that holds a task's announcement as
// an assignment of the person (the assignment is recorded after the
// message is posted).
func (s *Store) feedAssigned(ctx context.Context, tx pgx.Tx, memberID, roomID, msgID string) error {
	var id int64
	var count int
	var slug string
	err := tx.QueryRow(ctx, `UPDATE feed_entries f SET assigned = true
		FROM messages m, rooms r
		WHERE m.id = $3 AND r.id = f.room_id AND f.member_id = $1 AND f.room_id = $2 AND f.read_at IS NULL AND f.last_seq >= m.seq AND NOT f.assigned
		RETURNING f.id, f.count, r.slug`, memberID, roomID, msgID).Scan(&id, &count, &slug)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	unread, err := feedUnread(ctx, tx, memberID)
	if err != nil {
		return err
	}
	_, err = emit(ctx, tx, "", memberID, "feed.updated", map[string]any{"id": id, "room": slug, "room_id": roomID, "new": false, "count": count, "unread": unread})
	return err
}

// readFeed marks a person's entries in a room read up to lastRead (their
// room_members.last_read_seq), and clears that room's pending notification
// items up to it too: they've seen those messages, so neither a push nor
// the evening email should tell them again. Other pages and devices hear
// feed.read.
func (s *Store) readFeed(ctx context.Context, tx pgx.Tx, memberID, roomID string, lastRead int64) error {
	now := s.now()
	rows, err := tx.Query(ctx, `UPDATE feed_entries SET read_at = $4
		WHERE member_id = $1 AND room_id = $2 AND read_at IS NULL AND last_seq <= $3 RETURNING id`, memberID, roomID, lastRead, now)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE notification_items i SET cleared_at = $4 FROM messages m
		WHERE m.id = i.message_id AND i.member_id = $1 AND i.room_id = $2 AND i.cleared_at IS NULL AND m.seq <= $3`,
		memberID, roomID, lastRead, now); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	unread, err := feedUnread(ctx, tx, memberID)
	if err != nil {
		return err
	}
	_, err = emit(ctx, tx, "", memberID, "feed.read", map[string]any{"room_id": roomID, "ids": ids, "unread": unread})
	return err
}

// feedVisible is the condition for an entry the person can see: its room is
// active (not pending deletion) and they're still in it.
const feedVisible = `EXISTS (SELECT 1 FROM rooms r JOIN room_members rm ON rm.room_id = r.id
	WHERE r.id = f.room_id AND r.status = 'active' AND rm.member_id = f.member_id)`

func feedUnread(ctx context.Context, q querier, memberID string) (int, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT count(*) FROM feed_entries f WHERE f.member_id = $1 AND f.read_at IS NULL AND `+feedVisible, memberID).Scan(&n)
	return n, err
}

// FeedUnread counts a person's unread entries (the bell's number).
func (s *Store) FeedUnread(ctx context.Context, memberID string) (int, error) {
	return feedUnread(ctx, s.Pool, memberID)
}

// A feed page holds DefaultFeedLimit entries, or ?limit= up to MaxFeedLimit.
const (
	DefaultFeedLimit = 50
	MaxFeedLimit     = 100
)

// FeedQuery pages a feed.
type FeedQuery struct {
	UnreadOnly bool
	// Before is the cursor of the last entry of the previous page.
	Before string
	Limit  int
}

// FeedCursor is an entry's place in the feed, for ?before=.
func FeedCursor(e FeedEntry) string {
	return strconv.FormatInt(e.UpdatedAt.UnixMicro(), 10) + "." + strconv.FormatInt(e.ID, 10)
}

func parseFeedCursor(c string) (time.Time, int64, bool) {
	a, b, ok := strings.Cut(c, ".")
	if !ok {
		return time.Time{}, 0, false
	}
	us, err1 := strconv.ParseInt(a, 10, 64)
	id, err2 := strconv.ParseInt(b, 10, 64)
	if err1 != nil || err2 != nil {
		return time.Time{}, 0, false
	}
	return time.UnixMicro(us), id, true
}

// Feed lists a person's entries, newest first: every unread one, and read
// ones until FeedReadTTL after they were read. Entries read longer ago than
// FeedKeep are deleted on the way.
func (s *Store) Feed(ctx context.Context, memberID string, q FeedQuery) ([]FeedEntry, error) {
	now := s.now()
	if _, err := s.Pool.Exec(ctx, `DELETE FROM feed_entries WHERE member_id = $1 AND read_at < $2`, memberID, now.Add(-FeedKeep)); err != nil {
		return nil, err
	}
	if q.Limit <= 0 || q.Limit > MaxFeedLimit {
		q.Limit = DefaultFeedLimit
	}
	args := []any{memberID, now.Add(-s.feedReadTTL()), q.Limit}
	where := ``
	if q.UnreadOnly {
		where += ` AND f.read_at IS NULL`
	}
	if q.Before != "" {
		at, id, ok := parseFeedCursor(q.Before)
		if !ok {
			return nil, ErrBadCursor
		}
		args = append(args, at, id)
		where += ` AND (f.updated_at, f.id) < ($4, $5)`
	}
	rows, err := s.Pool.Query(ctx, `SELECT f.id, f.room_id::text, r.slug, r.name, COALESCE(f.first_message_id::text, ''), COALESCE(f.last_message_id::text, ''),
			f.first_seq, f.last_seq, f.count, f.mentioned, f.assigned, f.replied,
			COALESCE(f.thread_id::text, ''), COALESCE(f.thread_message_id::text, ''), f.created_at, f.updated_at, f.read_at,
			COALESCE(lm.body, ''), lm.id IS NULL OR lm.deleted_at IS NOT NULL,
			COALESCE((SELECT json_agg(json_build_object('id', m.id, 'handle', m.handle, 'name', m.name, 'agent', m.kind <> 'person') ORDER BY s.n)
				FROM unnest(f.sender_ids) WITH ORDINALITY AS s(id, n) JOIN members m ON m.id = s.id), '[]')
		FROM feed_entries f
		JOIN rooms r ON r.id = f.room_id AND r.status = 'active'
		JOIN room_members rm ON rm.room_id = f.room_id AND rm.member_id = f.member_id
		LEFT JOIN messages lm ON lm.id = f.last_message_id
		WHERE f.member_id = $1 AND (f.read_at IS NULL OR f.read_at > $2)`+where+`
		ORDER BY f.updated_at DESC, f.id DESC LIMIT $3`, args...)
	if err != nil {
		return nil, err
	}
	ttl := s.feedReadTTL()
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (FeedEntry, error) {
		var e FeedEntry
		err := r.Scan(&e.ID, &e.RoomID, &e.Room, &e.RoomName, &e.FirstMessageID, &e.LastMessageID, &e.FirstSeq, &e.LastSeq, &e.Count,
			&e.Mentioned, &e.Assigned, &e.Replied, &e.ThreadID, &e.ThreadMessageID, &e.CreatedAt, &e.UpdatedAt, &e.ReadAt,
			&e.Body, &e.Deleted, &e.Senders)
		if e.Deleted {
			e.Body = ""
		}
		if e.ReadAt != nil {
			h := e.ReadAt.Add(ttl)
			e.HideAt = &h
		}
		return e, err
	})
}

// ReadAllFeed is "Mark all read": every room with an unread entry is read
// to its newest message, as if visited (its mentions acknowledged too), so
// the sidebar's counts and the feed agree. It returns how many rooms it
// read.
//
// allow, when set, limits it to the rooms it allows (a key's rooms).
func (s *Store) ReadAllFeed(ctx context.Context, memberID string, allow func(roomID string) bool) (int, error) {
	n := 0
	err := s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT DISTINCT f.room_id::text FROM feed_entries f WHERE f.member_id = $1 AND f.read_at IS NULL`, memberID)
		if err != nil {
			return err
		}
		rooms, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, roomID := range rooms {
			if allow != nil && !allow(roomID) {
				continue
			}
			var lastRead int64
			err := tx.QueryRow(ctx, `UPDATE room_members rm SET last_read_seq = GREATEST(rm.last_read_seq, r.last_seq)
				FROM rooms r WHERE r.id = rm.room_id AND rm.room_id = $1 AND rm.member_id = $2 RETURNING rm.last_read_seq`,
				roomID, memberID).Scan(&lastRead)
			if err == pgx.ErrNoRows {
				// They left the room: its entry just goes.
				if _, err := tx.Exec(ctx, `UPDATE feed_entries SET read_at = $3 WHERE member_id = $1 AND room_id = $2 AND read_at IS NULL`,
					memberID, roomID, s.now()); err != nil {
					return err
				}
				continue
			}
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE inbox SET acked_at = now() WHERE member_id = $1 AND room_id = $2 AND key_id IS NULL AND acked_at IS NULL`,
				memberID, roomID); err != nil {
				return err
			}
			if err := s.readFeed(ctx, tx, memberID, roomID, lastRead); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}
