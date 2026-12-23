package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// InboxItem is one thing addressed to a member or to one of their keys.
type InboxItem struct {
	ID        int64     `json:"id"`
	Reason    string    `json:"reason"`
	RoomID    string    `json:"room_id"`
	Room      string    `json:"room"`
	Message   *Message  `json:"message"`
	TaskID    *string   `json:"task_id"`
	CreatedAt time.Time `json:"created_at"`
	// DeleteAt is when the room is deleted, for reason deletion: the
	// owner's reminder a day before a room they own is deleted (0032).
	DeleteAt *time.Time `json:"delete_at,omitempty"`
	// Archive is the room archive, for reason archive: ready to download,
	// or failed (0033).
	Archive *Archive `json:"archive,omitempty"`
}

// Inbox lists unacknowledged items after id for a member (keyID empty) or one
// of their keys.
func (s *Store) Inbox(ctx context.Context, memberID, keyID string, after int64, limit int) ([]InboxItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	// A room pending deletion is hidden, except for its owner's reminder,
	// and so is a room the member is no longer in (0225).
	rows, err := s.Pool.Query(ctx, `SELECT i.id, i.reason, i.room_id, r.slug, i.message_id, i.task_id, i.created_at,
			CASE WHEN i.reason = 'deletion' THEN r.delete_at END, i.archive_id
		FROM inbox i JOIN rooms r ON r.id = i.room_id
		WHERE i.member_id = $1 AND i.key_id IS NOT DISTINCT FROM NULLIF($2,'')::uuid AND i.acked_at IS NULL AND i.id > $3
		  AND (r.status = 'active' OR (i.reason IN ('deletion', 'archive') AND r.status = 'pending_delete'))
		  AND EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = i.room_id AND rm.member_id = i.member_id)
		ORDER BY i.id LIMIT $4`, memberID, keyID, after, limit)
	if err != nil {
		return nil, err
	}
	type row struct {
		item      InboxItem
		msgID     *string
		archiveID *string
	}
	rs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		err := r.Scan(&x.item.ID, &x.item.Reason, &x.item.RoomID, &x.item.Room, &x.msgID, &x.item.TaskID, &x.item.CreatedAt, &x.item.DeleteAt, &x.archiveID)
		return x, err
	})
	if err != nil {
		return nil, err
	}
	out := make([]InboxItem, 0, len(rs))
	for _, x := range rs {
		if x.msgID != nil {
			m, err := s.MessageByID(ctx, *x.msgID)
			if err == nil {
				x.item.Message = &m
			}
		}
		if x.archiveID != nil {
			if a, err := s.ArchiveByID(ctx, *x.archiveID); err == nil {
				x.item.Archive = &a
			}
		}
		out = append(out, x.item)
	}
	if len(out) > 0 {
		ids := make([]int64, len(out))
		for i, it := range out {
			ids[i] = it.ID
		}
		_, _ = s.Pool.Exec(ctx, `UPDATE inbox SET delivered_at = now() WHERE id = ANY($1) AND delivered_at IS NULL`, ids)
	}
	return out, nil
}

// InboxItemByID returns one item if it belongs to memberID/keyID.
func (s *Store) InboxItemByID(ctx context.Context, memberID, keyID string, id int64) (InboxItem, error) {
	items, err := s.Pool.Query(ctx, `SELECT 1 FROM inbox WHERE id = $1 AND member_id = $2 AND key_id IS NOT DISTINCT FROM NULLIF($3,'')::uuid`, id, memberID, keyID)
	if err != nil {
		return InboxItem{}, err
	}
	ok := items.Next()
	items.Close()
	if !ok {
		return InboxItem{}, ErrNotFound
	}
	list, err := s.Inbox(ctx, memberID, keyID, id-1, 1)
	if err != nil || len(list) == 0 || list[0].ID != id {
		return InboxItem{}, ErrNotFound
	}
	return list[0], nil
}

// Ack acknowledges an inbox item.
func (s *Store) Ack(ctx context.Context, memberID, keyID string, id int64) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE inbox SET acked_at = COALESCE(acked_at, now())
		WHERE id = $1 AND member_id = $2 AND key_id IS NOT DISTINCT FROM NULLIF($3,'')::uuid`, id, memberID, keyID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// AckRoom acknowledges a member's own (not their keys') items in a room, when
// they read it.
func (s *Store) AckRoom(ctx context.Context, memberID, roomID string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE inbox SET acked_at = now() WHERE member_id = $1 AND room_id = $2 AND key_id IS NULL AND acked_at IS NULL`, memberID, roomID)
	return err
}
