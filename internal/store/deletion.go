package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Deleting a room waits (0032). Deleting schedules it: the room becomes
// pending_delete, which hides it from every member at once (every query
// that serves or changes a room asks for status 'active'), stops its agent
// runs and checks, and keeps its row, files and bucket, and so its slug,
// until delete_at. Its owner can cancel until then (RestoreRoom), which
// makes it active again exactly as it was. The server's deletion worker
// begins the deletion of rooms past delete_at (BeginDueDeletions), and
// removes their storage and rows as before (RoomsDeleting,
// FinishRoomDeletion).

// ErrNotPending is returned when restoring a room that is not pending
// deletion.
var ErrNotPending = errors.New("store: the room is not pending deletion")

// DeletionLabel is the via label of the server's own audit entries and
// inbox items about deleting rooms.
const DeletionLabel = "deletion"

// RoomRef is a room found by slug or id whatever its members, for the
// deletion endpoints: they act on rooms that are hidden from members.
type RoomRef struct {
	ID       string     `json:"id"`
	Slug     string     `json:"slug"`
	Name     string     `json:"name"`
	OwnerID  string     `json:"-"`
	Status   string     `json:"status"`
	DeleteAt *time.Time `json:"delete_at,omitempty"`
}

// RoomToDelete returns an active or pending room by slug or id.
func (s *Store) RoomToDelete(ctx context.Context, ref string) (RoomRef, error) {
	var r RoomRef
	err := s.Pool.QueryRow(ctx, `SELECT id, slug, name, owner_id, status, delete_at FROM rooms
		WHERE status IN ('active', 'pending_delete') AND (slug = $1 OR id::text = $1)`, ref).
		Scan(&r.ID, &r.Slug, &r.Name, &r.OwnerID, &r.Status, &r.DeleteAt)
	return r, notFound(err)
}

// ScheduleRoomDeletion makes an active room pending deletion at deleteAt,
// requested by byID. Its queued agent runs are cancelled, and a room.deleted
// event (with delete_at) tells every client the room is gone for them. A
// room that is not active is ErrNotFound.
func (s *Store) ScheduleRoomDeletion(ctx context.Context, roomID, byID string, deleteAt time.Time) (RoomRef, error) {
	var r RoomRef
	err := s.tx(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `UPDATE rooms SET status = 'pending_delete', delete_at = $2, deleted_by = NULLIF($3, '')::uuid,
				deletion_requested_at = now(), deletion_reminded_at = NULL, updated_at = now()
			WHERE id = $1 AND status = 'active' RETURNING id, slug, name, owner_id, status, delete_at`, roomID, deleteAt, byID).
			Scan(&r.ID, &r.Slug, &r.Name, &r.OwnerID, &r.Status, &r.DeleteAt)
		if err != nil {
			return notFound(err)
		}
		rows, err := tx.Query(ctx, `UPDATE agent_runs SET status = 'cancelled', error = 'the room is being deleted', finished_at = now()
			WHERE room_id = $1 AND status = 'queued' RETURNING id`, roomID)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := emitRun(ctx, tx, id); err != nil {
				return err
			}
		}
		_, err = emit(ctx, tx, roomID, "", "room.deleted", map[string]any{"room": r.Slug, "delete_at": deleteAt, "scheduled": true})
		return err
	})
	return r, err
}

// RestoreRoom cancels a pending deletion: the room is active again with its
// members, messages, tasks and files, retired or not as it was. A
// room.restored event goes out, and notice (its Body) is posted in the
// room as a notice that wakes nobody. A room that exists but is not pending
// is ErrNotPending.
func (s *Store) RestoreRoom(ctx context.Context, roomID string, notice Post) (Room, error) {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var slug string
		err := tx.QueryRow(ctx, `UPDATE rooms SET status = 'active', delete_at = NULL, deleted_by = NULL,
				deletion_requested_at = NULL, deletion_reminded_at = NULL, updated_at = now()
			WHERE id = $1 AND status = 'pending_delete' RETURNING slug`, roomID).Scan(&slug)
		if err == pgx.ErrNoRows {
			var exists bool
			_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM rooms WHERE id = $1 AND status = 'active')`, roomID).Scan(&exists)
			if exists {
				return ErrNotPending
			}
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		_, err = emit(ctx, tx, roomID, "", "room.restored", map[string]any{"room": slug})
		return err
	})
	if err != nil {
		return Room{}, err
	}
	s.postNotice(ctx, roomID, notice)
	return s.roomByID(ctx, roomID)
}

// PendingRoom is a room waiting to be deleted, as its owner sees it.
type PendingRoom struct {
	ID          string    `json:"id"`
	Slug        string    `json:"slug"`
	Name        string    `json:"name"`
	Topic       string    `json:"topic"`
	DeleteAt    time.Time `json:"delete_at"`
	RequestedAt time.Time `json:"deletion_requested_at"`
	// DeletedBy is the handle of who asked for the deletion.
	DeletedBy *string `json:"deleted_by"`
	Retired   bool    `json:"retired"`
}

// PendingDeletions lists the rooms ownerID owns that are pending deletion,
// soonest first.
func (s *Store) PendingDeletions(ctx context.Context, ownerID string) ([]PendingRoom, error) {
	rows, err := s.Pool.Query(ctx, `SELECT r.id, r.slug, r.name, r.topic, r.delete_at, COALESCE(r.deletion_requested_at, r.updated_at),
			(SELECT handle FROM members WHERE id = r.deleted_by), r.retired_at IS NOT NULL
		FROM rooms r WHERE r.owner_id = $1 AND r.status = 'pending_delete' ORDER BY r.delete_at, lower(r.name)`, ownerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PendingRoom, error) {
		var p PendingRoom
		err := row.Scan(&p.ID, &p.Slug, &p.Name, &p.Topic, &p.DeleteAt, &p.RequestedAt, &p.DeletedBy, &p.Retired)
		return p, err
	})
}

// DueRoom is a pending room whose time has come, or nearly.
type DueRoom struct {
	ID, Slug, OwnerID string
	DeleteAt          time.Time
}

func (s *Store) dueRooms(ctx context.Context, q string, args ...any) ([]DueRoom, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, slug, owner_id, delete_at FROM rooms WHERE status = 'pending_delete' AND `+q+` ORDER BY delete_at`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (DueRoom, error) {
		var d DueRoom
		err := row.Scan(&d.ID, &d.Slug, &d.OwnerID, &d.DeleteAt)
		return d, err
	})
}

// RoomsDueDeletion lists the pending rooms whose delete_at is at or before now.
func (s *Store) RoomsDueDeletion(ctx context.Context, now time.Time) ([]DueRoom, error) {
	return s.dueRooms(ctx, `delete_at <= $1`, now)
}

// RoomsToRemind lists the pending rooms whose owner has not been reminded
// and that are deleted within before of now (and not yet due).
func (s *Store) RoomsToRemind(ctx context.Context, now time.Time, before time.Duration) ([]DueRoom, error) {
	return s.dueRooms(ctx, `deletion_reminded_at IS NULL AND delete_at > $1 AND delete_at <= $1::timestamptz + make_interval(secs => $2)`,
		now, before.Seconds())
}

// RemindDeletion puts an inbox item (reason deletion) in the owner's inbox
// for a pending room, once. It reports whether it did.
func (s *Store) RemindDeletion(ctx context.Context, roomID string) (bool, error) {
	sent := false
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var owner string
		err := tx.QueryRow(ctx, `UPDATE rooms SET deletion_reminded_at = now()
			WHERE id = $1 AND status = 'pending_delete' AND deletion_reminded_at IS NULL RETURNING owner_id`, roomID).Scan(&owner)
		if err == pgx.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		sent = true
		return insertInbox(ctx, tx, recipient{memberID: owner, reason: "deletion"}, roomID, "", "")
	})
	return sent, err
}
