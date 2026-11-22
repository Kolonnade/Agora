package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Public rooms (0019). A room is public while it has a public_rooms row; its
// owner publishes it. Every query here joins public_rooms and checks the
// room is active, so a private, pending-deletion or missing room is one and
// the same ErrNotFound, from one query that does the same work either way.

// PublicRoom is a public room as anyone sees it: no members, no team, no
// owner, no storage numbers.
type PublicRoom struct {
	ID          string     `json:"-"`
	Bucket      string     `json:"-"`
	Slug        string     `json:"slug"`
	Name        string     `json:"name"`
	Topic       string     `json:"topic"`
	LastSeq     int64      `json:"last_seq"`
	CreatedAt   time.Time  `json:"created_at"`
	PublishedAt time.Time  `json:"published_at"`
	RetiredAt   *time.Time `json:"retired_at,omitempty"`
}

const publicRoomCols = `r.id, r.bucket, r.slug, r.name, r.topic, r.last_seq, r.created_at, pr.published_at, r.retired_at`

const publicRoomFrom = ` FROM rooms r JOIN public_rooms pr ON pr.room_id = r.id WHERE r.status = 'active'`

func scanPublicRoom(row pgx.Row) (PublicRoom, error) {
	var r PublicRoom
	err := row.Scan(&r.ID, &r.Bucket, &r.Slug, &r.Name, &r.Topic, &r.LastSeq, &r.CreatedAt, &r.PublishedAt, &r.RetiredAt)
	return r, notFound(err)
}

// IsUUID reports whether s looks like a UUID. Callers check ids taken from
// a request before looking them up, so a malformed id is the same 404 as a
// missing one, without a failed cast in SQL.
func IsUUID(s string) bool { return isUUID(s) }

// PublishRoom makes a room public. Publishing a public room again keeps its
// first published_at.
func (s *Store) PublishRoom(ctx context.Context, roomID, by string) (time.Time, error) {
	var at time.Time
	err := s.Pool.QueryRow(ctx, `INSERT INTO public_rooms (room_id, published_by) VALUES ($1, $2)
		ON CONFLICT (room_id) DO UPDATE SET room_id = EXCLUDED.room_id RETURNING published_at`, roomID, by).Scan(&at)
	return at, err
}

// UnpublishRoom makes a room private again; false when it was not public.
func (s *Store) UnpublishRoom(ctx context.Context, roomID string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM public_rooms WHERE room_id = $1`, roomID)
	return tag.RowsAffected() > 0, err
}

// RoomPublishedAt is when a room was made public, or nil when it is private.
func (s *Store) RoomPublishedAt(ctx context.Context, roomID string) (*time.Time, error) {
	var at time.Time
	err := s.Pool.QueryRow(ctx, `SELECT published_at FROM public_rooms WHERE room_id = $1`, roomID).Scan(&at)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &at, nil
}

// PublicRooms lists public rooms by slug, after the slug after.
func (s *Store) PublicRooms(ctx context.Context, after string, limit int) ([]PublicRoom, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+publicRoomCols+publicRoomFrom+` AND r.slug > $1 ORDER BY r.slug LIMIT $2`, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (PublicRoom, error) { return scanPublicRoom(r) })
}

// PublicRoomCount counts public rooms.
func (s *Store) PublicRoomCount(ctx context.Context) (int64, error) {
	var n int64
	err := s.Pool.QueryRow(ctx, `SELECT count(*)`+publicRoomFrom).Scan(&n)
	return n, err
}

// PublicRoomIDs are the ids of every public room, for search.
func (s *Store) PublicRoomIDs(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT r.id`+publicRoomFrom)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// PublicRoomByRef returns a public room by slug or id.
func (s *Store) PublicRoomByRef(ctx context.Context, ref string) (PublicRoom, error) {
	return scanPublicRoom(s.Pool.QueryRow(ctx, `SELECT `+publicRoomCols+publicRoomFrom+` AND (r.slug = $1 OR r.id::text = $1)`, ref))
}

// PublicMessage returns a message in a public room, with its room.
func (s *Store) PublicMessage(ctx context.Context, id string) (Message, PublicRoom, error) {
	if !isUUID(id) {
		return Message{}, PublicRoom{}, ErrNotFound
	}
	var roomID string
	err := s.Pool.QueryRow(ctx, `SELECT m.room_id FROM messages m JOIN rooms r ON r.id = m.room_id
		JOIN public_rooms pr ON pr.room_id = r.id WHERE m.id = $1 AND r.status = 'active'`, id).Scan(&roomID)
	if err != nil {
		return Message{}, PublicRoom{}, notFound(err)
	}
	rm, err := s.PublicRoomByRef(ctx, roomID)
	if err != nil {
		return Message{}, rm, err
	}
	m, err := s.MessageByID(ctx, id)
	return m, rm, err
}

// PublicAsset returns a ready file in a public room, with its room (for the
// bucket).
func (s *Store) PublicAsset(ctx context.Context, id string) (Asset, PublicRoom, error) {
	if !isUUID(id) {
		return Asset{}, PublicRoom{}, ErrNotFound
	}
	var roomID string
	err := s.Pool.QueryRow(ctx, `SELECT s.room_id FROM assets s JOIN rooms r ON r.id = s.room_id
		JOIN public_rooms pr ON pr.room_id = r.id WHERE s.id = $1 AND s.status = 'ready' AND r.status = 'active'`, id).Scan(&roomID)
	if err != nil {
		return Asset{}, PublicRoom{}, notFound(err)
	}
	rm, err := s.PublicRoomByRef(ctx, roomID)
	if err != nil {
		return Asset{}, rm, err
	}
	a, err := s.Asset(ctx, id)
	return a, rm, err
}
