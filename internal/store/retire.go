package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Retired rooms (0024). Retiring a room archives it: it takes no messages,
// replies, edits, uploads, pins, tasks, claims, invites or new members, and
// wakes no agents, but it is kept for good, still listed (apart) in its
// members' room lists, and can be read, searched and downloaded from. Its
// owner may un-retire it at any time. Retiring never deletes anything;
// deleting a room is a separate action.

// ErrRetired is returned for a change to a retired (read-only) room.
var ErrRetired = errors.New("store: the room is retired")

// ErrNotRetired is returned when un-retiring a room that is not retired.
var ErrNotRetired = errors.New("store: the room is not retired")

// RetireLabel is the via label of the server's notice when it retires a
// work room on its own.
const RetireLabel = "retirement"

// writable returns ErrRetired for a retired room and ErrNotFound for one
// that does not exist or is not active (pending deletion or deleting).
func writable(ctx context.Context, q querier, roomID string) error {
	var retired bool
	if err := q.QueryRow(ctx, `SELECT retired_at IS NOT NULL FROM rooms WHERE id = $1 AND status = 'active'`, roomID).Scan(&retired); err != nil {
		return notFound(err)
	}
	if retired {
		return ErrRetired
	}
	return nil
}

// RoomWritable reports ErrRetired when the room is retired.
func (s *Store) RoomWritable(ctx context.Context, roomID string) error {
	return writable(ctx, s.Pool, roomID)
}

// RetireRoom retires a room: it becomes read-only and is kept. byID is who
// retired it ("" when the server did). Queued agent runs in the room are
// cancelled. A room.retired event goes to the room, and notice (its Body)
// is posted there as a notice that wakes nobody. A room already retired is
// ErrRetired.
func (s *Store) RetireRoom(ctx context.Context, roomID, byID string, notice Post) (Room, error) {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var slug string
		var at time.Time
		err := tx.QueryRow(ctx, `UPDATE rooms SET retired_at = now(), retired_by = NULLIF($2, '')::uuid, updated_at = now()
			WHERE id = $1 AND status = 'active' AND retired_at IS NULL RETURNING slug, retired_at`, roomID, byID).Scan(&slug, &at)
		if err == pgx.ErrNoRows {
			if err := writable(ctx, tx, roomID); err != nil {
				return err
			}
			return ErrNotFound
		}
		if err != nil {
			return notFound(err)
		}
		rows, err := tx.Query(ctx, `UPDATE agent_runs SET status = 'cancelled', error = 'the room was retired', finished_at = now()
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
		var by *string
		if byID != "" {
			var h string
			if err := tx.QueryRow(ctx, `SELECT handle FROM members WHERE id = $1`, byID).Scan(&h); err == nil {
				by = &h
			}
		}
		_, err = emit(ctx, tx, roomID, "", "room.retired", map[string]any{"room": slug, "retired_at": at, "retired_by": by})
		return err
	})
	if err != nil {
		return Room{}, err
	}
	s.postNotice(ctx, roomID, notice)
	return s.roomByID(ctx, roomID)
}

// UnretireRoom makes a retired room an ordinary room again. A room that is
// not retired is ErrNotRetired.
func (s *Store) UnretireRoom(ctx context.Context, roomID string, notice Post) (Room, error) {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var slug string
		err := tx.QueryRow(ctx, `UPDATE rooms SET retired_at = NULL, retired_by = NULL, updated_at = now()
			WHERE id = $1 AND status = 'active' AND retired_at IS NOT NULL RETURNING slug`, roomID).Scan(&slug)
		if err == pgx.ErrNoRows {
			var exists bool
			_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM rooms WHERE id = $1 AND status = 'active')`, roomID).Scan(&exists)
			if exists {
				return ErrNotRetired
			}
			return ErrNotFound
		}
		if err != nil {
			return notFound(err)
		}
		_, err = emit(ctx, tx, roomID, "", "room.unretired", map[string]any{"room": slug})
		return err
	})
	if err != nil {
		return Room{}, err
	}
	s.postNotice(ctx, roomID, notice)
	return s.roomByID(ctx, roomID)
}

// postNotice posts a notice about the room's retirement, which a retired
// room still takes. A failure only loses the notice.
func (s *Store) postNotice(ctx context.Context, roomID string, p Post) {
	if p.Body == "" || p.AuthorID == "" {
		return
	}
	p.RoomID, p.ThreadID, p.AssetIDs, p.Notice, p.System = roomID, "", nil, true, true
	_, _ = s.PostMessage(ctx, p, DefaultLimits)
}

// roomByID is a room as its owner sees it.
func (s *Store) roomByID(ctx context.Context, roomID string) (Room, error) {
	return scanRoom(s.Pool.QueryRow(ctx, `SELECT `+roomCols+` FROM rooms r
		JOIN room_members rm ON rm.room_id = r.id AND rm.member_id = r.owner_id WHERE r.id = $1`, roomID))
}

// RetireCandidate is a work room the server may retire on its own.
type RetireCandidate struct {
	RoomID, Slug, OwnerID string
	TeamSlug              string
	Days, Tasks           int
}

// RoomsToRetire lists the work rooms (0023) due automatic retirement at
// now: their team retires work rooms after retire_after_days, every task
// they were opened for (at least one) is done or cancelled, no agent run
// is queued or running in them, and nothing has been posted in them, nor
// any of those tasks changed, for that many days.
func (s *Store) RoomsToRetire(ctx context.Context, now time.Time) ([]RetireCandidate, error) {
	rows, err := s.Pool.Query(ctx, `SELECT r.id, r.slug, r.owner_id, t.slug, t.retire_after_days,
		(SELECT count(*) FROM work_room_tasks w WHERE w.room_id = r.id)
		FROM rooms r JOIN teams t ON t.id = r.team_id
		WHERE t.retire_after_days > 0 AND r.opened_by IS NOT NULL AND r.status = 'active' AND r.retired_at IS NULL
		  AND EXISTS (SELECT 1 FROM work_room_tasks w WHERE w.room_id = r.id)
		  AND NOT EXISTS (SELECT 1 FROM work_room_tasks w JOIN tasks k ON k.id = w.task_id
			WHERE w.room_id = r.id AND k.status NOT IN ('done', 'cancelled'))
		  AND NOT EXISTS (SELECT 1 FROM agent_runs x WHERE x.room_id = r.id AND x.status IN ('queued', 'running'))
		  AND GREATEST(r.created_at,
			(SELECT max(m.created_at) FROM messages m WHERE m.room_id = r.id),
			(SELECT max(k.updated_at) FROM work_room_tasks w JOIN tasks k ON k.id = w.task_id WHERE w.room_id = r.id))
			<= $1::timestamptz - make_interval(days => t.retire_after_days)
		ORDER BY r.created_at`, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (RetireCandidate, error) {
		var c RetireCandidate
		err := r.Scan(&c.RoomID, &c.Slug, &c.OwnerID, &c.TeamSlug, &c.Days, &c.Tasks)
		return c, err
	})
}

// RetireNotice is the notice posted when someone retires a room.
func RetireNotice(by string) string {
	return "**Retired by @" + by + ".** This room is now archived and read-only: no new messages, files, pins or tasks, and no agent runs. It stays here, and can still be read, searched and downloaded from. Its owner can un-retire it."
}
