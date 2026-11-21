package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// MaxPins bounds a room's pins; MaxNote bounds a standalone note.
const (
	MaxPins = 50
	MaxNote = 4000
)

// ErrTooManyPins is returned when a room already has MaxPins pins.
var ErrTooManyPins = errors.New("store: this room has the most pins it can have")

// Pin is a pinned message or a standalone note in a room. Every agent run
// in the room is given its pins.
type Pin struct {
	ID     string `json:"id"`
	RoomID string `json:"room_id"`
	Room   string `json:"room"`
	// Kind is "message" (a pinned message: MessageID, Author and the
	// message's text in Body) or "note" (a standalone note).
	Kind      string  `json:"kind"`
	MessageID *string `json:"message_id"`
	Body      string  `json:"body"`
	// Author wrote the pinned message (or the note).
	Author   Author `json:"author"`
	PinnedBy Author `json:"pinned_by"`
	// Files are the pinned message's attachment names.
	Files     []string  `json:"files,omitempty"`
	CreatedAt time.Time `json:"created_at"` // when it was pinned
	// UpdatedAt is when the note was last edited (or the message pinned);
	// for a message, its own time is MessageAt.
	UpdatedAt time.Time  `json:"updated_at"`
	MessageAt *time.Time `json:"message_at,omitempty"`
	// Edited: the note's text was changed after it was pinned.
	Edited bool `json:"edited"`
}

var pinSelect = `SELECT p.id, p.room_id, r.slug, p.message_id, CASE WHEN p.message_id IS NULL THEN p.body ELSE m.body END,
	COALESCE(ma.id, pb.id), COALESCE(ma.handle, pb.handle), COALESCE(ma.name, pb.name), CASE WHEN ma.id IS NULL THEN ` + avatarExpr("pb") + ` ELSE ` + avatarExpr("ma") + ` END, COALESCE(ma.kind, pb.kind),
	pb.id, pb.handle, pb.name, ` + avatarExpr("pb") + `, pb.kind,
	COALESCE((SELECT array_agg(s.filename ORDER BY x.position) FROM message_assets x JOIN assets s ON s.id = x.asset_id WHERE x.message_id = p.message_id), '{}'),
	p.created_at, p.updated_at, m.created_at, p.updated_by IS NOT NULL
	FROM pins p JOIN rooms r ON r.id = p.room_id JOIN members pb ON pb.id = p.created_by
	LEFT JOIN messages m ON m.id = p.message_id LEFT JOIN members ma ON ma.id = m.author_id`

// pinLive leaves out pins of deleted messages.
const pinLive = ` (p.message_id IS NULL OR m.deleted_at IS NULL)`

func scanPin(row pgx.Row) (Pin, error) {
	var p Pin
	err := row.Scan(&p.ID, &p.RoomID, &p.Room, &p.MessageID, &p.Body,
		&p.Author.ID, &p.Author.Handle, &p.Author.Name, &p.Author.Avatar, &p.Author.Kind,
		&p.PinnedBy.ID, &p.PinnedBy.Handle, &p.PinnedBy.Name, &p.PinnedBy.Avatar, &p.PinnedBy.Kind,
		&p.Files, &p.CreatedAt, &p.UpdatedAt, &p.MessageAt, &p.Edited)
	if err != nil {
		return p, notFound(err)
	}
	p.Kind = "note"
	if p.MessageID != nil {
		p.Kind = "message"
	}
	if len(p.Files) == 0 {
		p.Files = nil
	}
	return p, nil
}

// ListPins lists a room's pins, oldest first.
func (s *Store) ListPins(ctx context.Context, roomID string) ([]Pin, error) {
	rows, err := s.Pool.Query(ctx, pinSelect+` WHERE p.room_id = $1 AND`+pinLive+` ORDER BY p.created_at, p.id`, roomID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Pin, error) { return scanPin(r) })
}

// PinByID returns one live pin.
func (s *Store) PinByID(ctx context.Context, id string) (Pin, error) {
	return scanPin(s.Pool.QueryRow(ctx, pinSelect+` WHERE p.id::text = $1 AND`+pinLive, id))
}

func pinByIDTx(ctx context.Context, q querier, id string) (Pin, error) {
	return scanPin(q.QueryRow(ctx, pinSelect+` WHERE p.id = $1`, id))
}

// roomPinCount counts a room's live pins, locking the room so two pins
// can't both take the last place.
func roomPinCount(ctx context.Context, tx pgx.Tx, roomID string) (int, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM rooms WHERE id = $1 FOR UPDATE`, roomID); err != nil {
		return 0, err
	}
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM pins p LEFT JOIN messages m ON m.id = p.message_id WHERE p.room_id = $1 AND`+pinLive, roomID).Scan(&n)
	return n, err
}

// PinMessage pins a live message of the room. A message already pinned is
// ErrConflict; a room with MaxPins pins is ErrTooManyPins.
func (s *Store) PinMessage(ctx context.Context, roomID, messageID, by string) (Pin, error) {
	var p Pin
	err := s.tx(ctx, func(tx pgx.Tx) error {
		n, err := roomPinCount(ctx, tx, roomID)
		if err != nil {
			return err
		}
		if n >= MaxPins {
			return ErrTooManyPins
		}
		var id string
		err = tx.QueryRow(ctx, `INSERT INTO pins (room_id, message_id, created_by)
			SELECT $1, m.id, $3 FROM messages m WHERE m.id::text = $2 AND m.room_id = $1 AND m.deleted_at IS NULL
			ON CONFLICT (room_id, message_id) WHERE message_id IS NOT NULL DO NOTHING RETURNING id`, roomID, messageID, by).Scan(&id)
		if err == pgx.ErrNoRows {
			var pinned bool
			_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pins WHERE room_id = $1 AND message_id::text = $2)`, roomID, messageID).Scan(&pinned)
			if pinned {
				return ErrConflict
			}
			return ErrNotFound
		}
		if err != nil {
			return notFound(err)
		}
		if p, err = pinByIDTx(ctx, tx, id); err != nil {
			return err
		}
		_, err = emit(ctx, tx, roomID, "", "pin.created", p)
		return err
	})
	return p, err
}

// AddNote pins a standalone note.
func (s *Store) AddNote(ctx context.Context, roomID, body, by string) (Pin, error) {
	var p Pin
	err := s.tx(ctx, func(tx pgx.Tx) error {
		n, err := roomPinCount(ctx, tx, roomID)
		if err != nil {
			return err
		}
		if n >= MaxPins {
			return ErrTooManyPins
		}
		var id string
		if err := tx.QueryRow(ctx, `INSERT INTO pins (room_id, body, created_by) VALUES ($1, $2, $3) RETURNING id`, roomID, body, by).Scan(&id); err != nil {
			return err
		}
		if p, err = pinByIDTx(ctx, tx, id); err != nil {
			return err
		}
		_, err = emit(ctx, tx, roomID, "", "pin.created", p)
		return err
	})
	return p, err
}

// EditNote changes a standalone note's text. A pinned message can't be
// edited here (edit the message itself): ErrConflict.
func (s *Store) EditNote(ctx context.Context, id, body, by string) (Pin, error) {
	var p Pin
	err := s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE pins SET body = $2, updated_by = $3, updated_at = now() WHERE id::text = $1 AND message_id IS NULL`, id, body, by)
		if err != nil {
			return notFound(err)
		}
		if tag.RowsAffected() == 0 {
			var exists bool
			_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pins WHERE id::text = $1)`, id).Scan(&exists)
			if exists {
				return ErrConflict
			}
			return ErrNotFound
		}
		if p, err = pinByIDTx(ctx, tx, id); err != nil {
			return err
		}
		_, err = emit(ctx, tx, p.RoomID, "", "pin.updated", p)
		return err
	})
	return p, err
}

// Unpin removes a pin (the message itself stays).
func (s *Store) Unpin(ctx context.Context, id string) (Pin, error) {
	var p Pin
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var err error
		if p, err = pinByIDTx(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM pins WHERE id = $1`, p.ID); err != nil {
			return err
		}
		_, err = emit(ctx, tx, p.RoomID, "", "pin.deleted", p)
		return err
	})
	return p, err
}

// PinExcerpt is a pin's text cut to its first line, at most n characters,
// for notices and lists.
func PinExcerpt(body string, n int) string {
	line := strings.TrimSpace(body)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i]) + " …"
	}
	line = strings.Trim(line, "*#> ")
	if r := []rune(line); len(r) > n {
		line = strings.TrimSpace(string(r[:n])) + "…"
	}
	return line
}

// Pin notice actions.
const (
	PinAdded   = "added"
	PinEdited  = "edited"
	PinRemoved = "removed"
)

// PinNotice posts what happened to a pin into its room, as base's author
// (and key), the way a task's announcement shows a new task: a notice
// wakes nobody and adds no agent hop.
func (s *Store) PinNotice(ctx context.Context, base Post, action string, p Pin, lim Limits) (Message, error) {
	ex := PinExcerpt(p.Body, 140)
	var body string
	switch {
	case action == PinRemoved:
		body = "**Unpinned:** " + ex
	case action == PinEdited:
		body = "**Edited a pinned note:** " + ex
	case p.Kind == "message":
		who := p.Author.Name
		if who == "" {
			who = "@" + p.Author.Handle
		}
		body = "**Pinned a message** from " + who + ": " + ex
	default:
		body = "**Pinned a note:** " + ex
	}
	base.RoomID, base.Body, base.Notice, base.ThreadID, base.AssetIDs = p.RoomID, body, true, "", nil
	return s.PostMessage(ctx, base, lim)
}
