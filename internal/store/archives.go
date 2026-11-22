package store

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"
)

// --- room archives (0033) ---
//
// A room archive is a zip of everything in a room, built in the background
// (internal/archive) and kept for a while (ROOM_ARCHIVE_HOURS) in its own
// exports bucket. Its row outlives the room: room_id becomes NULL when the
// room's rows are removed, and the slug, name and owner stay.

// Archive is one zip archive of a room.
type Archive struct {
	ID            string     `json:"id"`
	RoomID        string     `json:"room_id,omitempty"`
	Room          string     `json:"room"`
	RoomName      string     `json:"room_name"`
	OwnerID       string     `json:"-"`
	RequestedByID string     `json:"-"`
	RequestedBy   string     `json:"requested_by"`
	Status        string     `json:"status"` // preparing, ready, failed, expired
	Bucket        string     `json:"-"`
	Size          int64      `json:"size"`
	SHA256        string     `json:"sha256,omitempty"`
	Error         string     `json:"error,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	ReadyAt       *time.Time `json:"ready_at,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	// Path is the download route, relative to the server; URL is the same
	// with the server's origin (set by the API).
	Path string `json:"path"`
	URL  string `json:"url,omitempty"`
}

// ArchiveKey is the object key of an archive's zip in its bucket.
func ArchiveKey(id string) string { return id + "/archive.zip" }

const archiveCols = `x.id, COALESCE(x.room_id::text, ''), x.room_slug, x.room_name, COALESCE(x.owner_id::text, ''),
	COALESCE(x.requested_by::text, ''), COALESCE((SELECT handle FROM members WHERE id = x.requested_by), ''),
	x.status, x.bucket, x.size, x.sha256, x.error, x.created_at, x.ready_at, x.expires_at`

func scanArchive(row pgx.Row) (Archive, error) {
	var a Archive
	err := row.Scan(&a.ID, &a.RoomID, &a.Room, &a.RoomName, &a.OwnerID, &a.RequestedByID, &a.RequestedBy,
		&a.Status, &a.Bucket, &a.Size, &a.SHA256, &a.Error, &a.CreatedAt, &a.ReadyAt, &a.ExpiresAt)
	if err != nil {
		return a, notFound(err)
	}
	a.Path = "/api/v1/rooms/" + url.PathEscape(a.Room) + "/archives/" + a.ID
	return a, nil
}

func collectArchives(rows pgx.Rows, err error) ([]Archive, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Archive, error) { return scanArchive(r) })
}

// RequestArchive asks for an archive of a room (active, retired or pending
// deletion) for requesterID, to be stored in bkt. While the room already
// has one being prepared, that one is returned instead (created false).
func (s *Store) RequestArchive(ctx context.Context, roomID, requesterID, bkt string) (a Archive, created bool, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var id string
		err := tx.QueryRow(ctx, `INSERT INTO room_archives (room_id, room_slug, room_name, owner_id, requested_by, bucket)
			SELECT r.id, r.slug, r.name, r.owner_id, $2, $3 FROM rooms r WHERE r.id = $1 AND r.status IN ('active', 'pending_delete')
			ON CONFLICT (room_id) WHERE status = 'preparing' DO NOTHING RETURNING id`, roomID, requesterID, bkt).Scan(&id)
		switch {
		case err == nil:
			created = true
		case errors.Is(err, pgx.ErrNoRows):
			// Either the room is gone, or an archive is already being made.
			if err := tx.QueryRow(ctx, `SELECT id FROM room_archives WHERE room_id = $1 AND status = 'preparing'`, roomID).Scan(&id); err != nil {
				return notFound(err)
			}
		default:
			return notFound(err)
		}
		a, err = scanArchive(tx.QueryRow(ctx, `SELECT `+archiveCols+` FROM room_archives x WHERE x.id = $1`, id))
		return err
	})
	return a, created, err
}

// ArchiveByID returns one archive.
func (s *Store) ArchiveByID(ctx context.Context, id string) (Archive, error) {
	return scanArchive(s.Pool.QueryRow(ctx, `SELECT `+archiveCols+` FROM room_archives x WHERE x.id = $1`, id))
}

// RoomArchives lists a room's archives, newest first. With requesterID set,
// only the ones that member asked for.
func (s *Store) RoomArchives(ctx context.Context, roomID, requesterID string) ([]Archive, error) {
	return collectArchives(s.Pool.Query(ctx, `SELECT `+archiveCols+` FROM room_archives x
		WHERE x.room_id = $1 AND ($2 = '' OR x.requested_by::text = $2) ORDER BY x.created_at DESC LIMIT 50`, roomID, requesterID))
}

// ArchiveStale is how long a build may run before another builder takes the
// archive again (the server stopped part way).
const ArchiveStale = time.Hour

// ClaimArchive takes the oldest archive waiting to be built, at now, or
// returns ErrNotFound when there is none.
func (s *Store) ClaimArchive(ctx context.Context, now time.Time) (Archive, error) {
	return scanArchive(s.Pool.QueryRow(ctx, `UPDATE room_archives x SET started_at = $1
		WHERE x.id = (SELECT id FROM room_archives WHERE status = 'preparing' AND (started_at IS NULL OR started_at < $2)
			ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING `+archiveCols, now, now.Add(-ArchiveStale)))
}

// FinishArchive marks an archive ready until expiresAt.
func (s *Store) FinishArchive(ctx context.Context, id string, size int64, sha string, readyAt, expiresAt time.Time) (Archive, error) {
	return scanArchive(s.Pool.QueryRow(ctx, `UPDATE room_archives x SET status = 'ready', size = $2, sha256 = $3, ready_at = $4, expires_at = $5
		WHERE x.id = $1 AND x.status = 'preparing' RETURNING `+archiveCols, id, size, sha, readyAt, expiresAt))
}

// FailArchive marks an archive failed with a message for the requester.
func (s *Store) FailArchive(ctx context.Context, id, msg string) (Archive, error) {
	return scanArchive(s.Pool.QueryRow(ctx, `UPDATE room_archives x SET status = 'failed', error = $2
		WHERE x.id = $1 AND x.status = 'preparing' RETURNING `+archiveCols, id, msg))
}

// ArchivesToExpire lists ready archives whose time is up at now.
func (s *Store) ArchivesToExpire(ctx context.Context, now time.Time) ([]Archive, error) {
	return collectArchives(s.Pool.Query(ctx, `SELECT `+archiveCols+` FROM room_archives x
		WHERE x.status = 'ready' AND x.expires_at <= $1 ORDER BY x.expires_at LIMIT 100`, now))
}

// ExpireArchive marks an archive expired once its zip is deleted.
func (s *Store) ExpireArchive(ctx context.Context, id string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE room_archives SET status = 'expired', expires_at = LEAST(expires_at, now()) WHERE id = $1`, id)
	return err
}

// NotifyArchive puts an inbox item (reason archive) in the requester's inbox
// for a ready or failed archive, pointing at msgID (the room notice) when
// there is one. A room whose rows are gone gets none.
func (s *Store) NotifyArchive(ctx context.Context, a Archive, msgID string) error {
	if a.RoomID == "" || a.RequestedByID == "" {
		return nil
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		var inboxID int64
		err := tx.QueryRow(ctx, `INSERT INTO inbox (member_id, room_id, message_id, archive_id, reason, event_id)
			VALUES ($1, $2, NULLIF($3,'')::uuid, $4, 'archive', 0) RETURNING id`, a.RequestedByID, a.RoomID, msgID, a.ID).Scan(&inboxID)
		if err != nil {
			return err
		}
		evID, err := emit(ctx, tx, a.RoomID, a.RequestedByID, "inbox.item", map[string]any{
			"inbox_id": inboxID, "key_id": "", "reason": "archive", "message_id": msgID, "task_id": "", "archive_id": a.ID,
		})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE inbox SET event_id = $2 WHERE id = $1`, inboxID, evID)
		return err
	})
}

// ArchiveRoom is what an archive's room.json says about the room.
type ArchiveRoom struct {
	ID        string     `json:"id"`
	Slug      string     `json:"slug"`
	Name      string     `json:"name"`
	Topic     string     `json:"topic"`
	Owner     string     `json:"owner"`
	OwnerName string     `json:"owner_name"`
	Team      *string    `json:"team"`
	TeamName  *string    `json:"team_name"`
	OpenedBy  *string    `json:"opened_by,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	RetiredAt *time.Time `json:"retired_at"`
	RetiredBy *string    `json:"retired_by"`
	Bucket    string     `json:"-"`
	Status    string     `json:"-"`
}

// RoomForArchive returns a room to archive, active, retired or pending
// deletion, whoever asks: the caller has checked who may.
func (s *Store) RoomForArchive(ctx context.Context, roomID string) (ArchiveRoom, error) {
	var r ArchiveRoom
	err := s.Pool.QueryRow(ctx, `SELECT r.id, r.slug, r.name, r.topic, o.handle, o.name, t.slug, t.name,
			(SELECT handle FROM members WHERE id = r.opened_by), r.created_at, r.retired_at,
			(SELECT handle FROM members WHERE id = r.retired_by), r.bucket, r.status
		FROM rooms r JOIN members o ON o.id = r.owner_id LEFT JOIN teams t ON t.id = r.team_id
		WHERE r.id = $1 AND r.status IN ('active', 'pending_delete')`, roomID).
		Scan(&r.ID, &r.Slug, &r.Name, &r.Topic, &r.Owner, &r.OwnerName, &r.Team, &r.TeamName, &r.OpenedBy,
			&r.CreatedAt, &r.RetiredAt, &r.RetiredBy, &r.Bucket, &r.Status)
	return r, notFound(err)
}

// AllMessages pages through every message of a room, thread replies
// included, oldest first: up to limit messages after seq after.
func (s *Store) AllMessages(ctx context.Context, roomID string, after int64, limit int) ([]Message, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+msgCols+msgFrom+` WHERE m.room_id = $1 AND m.seq > $2 ORDER BY m.seq LIMIT $3`, roomID, after, limit)
	if err != nil {
		return nil, err
	}
	msgs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Message, error) { return scanMessage(r) })
	if err != nil {
		return nil, err
	}
	return msgs, s.fill(ctx, s.Pool, msgs)
}

// RoomTasks lists the tasks announced in a room, oldest first.
func (s *Store) RoomTasks(ctx context.Context, roomID string) ([]Task, error) {
	ts, err := s.tasksWhere(ctx, s.Pool, `t.room_id = $1`, roomID)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(ts)-1; i < j; i, j = i+1, j-1 {
		ts[i], ts[j] = ts[j], ts[i]
	}
	return ts, nil
}
