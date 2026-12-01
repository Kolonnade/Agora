package store

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Room floors (issue 0099): each person's own arrangement of the rooms
// they belong to. A floor changes only its owner's sidebar. Every room is
// always on exactly one floor, and every person has one permanent Ground
// floor (renameable, not removable) that starts holding all their rooms.
//
// The Basement is not a floor: it is the owner's rooms pending deletion
// (deletion.go), which keep their floor while they wait. Removing a floor
// re-points the member's pending rooms to their Ground floor, so restoring
// one lands it there when its floor is gone.

// MaxFloorName is the longest a floor's name may be.
const MaxFloorName = 64

// ErrFloorName is a name that is empty, or longer than MaxFloorName.
var ErrFloorName = errors.New("a floor name must be 1 to 64 characters, trimmed")

// ErrFloorNotRemovable is the permanent Ground floor.
var ErrFloorNotRemovable = errors.New("the Ground floor is permanent")

// ErrFloorNotEmpty is a floor that still holds rooms.
var ErrFloorNotEmpty = errors.New("this floor still holds rooms: move or delete them first")

// CheckFloorName trims and validates a floor's name.
func CheckFloorName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > MaxFloorName {
		return "", ErrFloorName
	}
	return name, nil
}

// Floor is one of a member's floors: how many of their active rooms are
// on it, and the unread and mention counts waiting in those rooms.
type Floor struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Ground   bool   `json:"ground"`
	Position int    `json:"position"`
	Rooms    int    `json:"rooms"`
	Unread   int64  `json:"unread"`
	Mentions int64  `json:"mentions"`
}

// oneRoomTx finds an active room by slug or id that memberID belongs to.
func oneRoomTx(ctx context.Context, q querier, ref, memberID string) (Room, error) {
	return scanRoom(q.QueryRow(ctx, `SELECT `+roomCols+` FROM rooms r
		JOIN room_members rm ON rm.room_id = r.id AND rm.member_id = $2
		WHERE r.status = 'active' AND (r.slug = $1 OR r.id::text = $1)`, ref, memberID))
}

// groundFloorTx returns the member's Ground floor, creating it (once,
// under the unique index) when the member has none yet: a member who
// joined after 0068 gets one the first time they get a room.
func groundFloorTx(ctx context.Context, q querier, memberID string) (string, error) {
	var id string
	err := q.QueryRow(ctx, `SELECT id FROM room_floors WHERE member_id = $1 AND ground`, memberID).Scan(&id)
	if err == nil {
		return id, nil
	}
	if err != pgx.ErrNoRows {
		return "", err
	}
	err = q.QueryRow(ctx, `INSERT INTO room_floors (member_id, name, ground, position) VALUES ($1, 'Ground floor', true, 0)
		ON CONFLICT DO NOTHING RETURNING id`, memberID).Scan(&id)
	if err == pgx.ErrNoRows { // made concurrently: read it back
		err = q.QueryRow(ctx, `SELECT id FROM room_floors WHERE member_id = $1 AND ground`, memberID).Scan(&id)
	}
	return id, err
}

// newMembershipFloor puts a fresh membership on the member's Ground floor
// (0099): rooms you join, or are added to, land there. A room you create
// is moved onto the floor you were on afterwards (web's createRoom does
// that), which defaults to this.
func newMembershipFloor(ctx context.Context, q querier, roomID, memberID string) error {
	id, err := groundFloorTx(ctx, q, memberID)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `UPDATE room_members SET floor_id = $3 WHERE room_id = $1 AND member_id = $2`, roomID, memberID, id)
	return err
}

// ListFloors lists memberID's floors by position, with how many of their
// active rooms are on each and the unread and mention counts waiting in
// those rooms. A member with no floors gets their Ground floor made.
func (s *Store) ListFloors(ctx context.Context, memberID string) ([]Floor, error) {
	var fs []Floor
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := groundFloorTx(ctx, tx, memberID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT f.id, f.name, f.ground, f.position,
				(SELECT count(*) FROM room_members rm JOIN rooms r ON r.id = rm.room_id AND r.status = 'active'
					WHERE rm.member_id = f.member_id AND rm.floor_id = f.id),
				COALESCE((SELECT sum(greatest(r.last_seq - COALESCE(rm.last_read_seq, 0), 0)) FROM room_members rm
					JOIN rooms r ON r.id = rm.room_id AND r.status = 'active'
					WHERE rm.member_id = f.member_id AND rm.floor_id = f.id), 0),
				COALESCE((SELECT count(*) FROM inbox i JOIN room_members rm ON rm.room_id = i.room_id
					AND rm.member_id = f.member_id AND rm.floor_id = f.id
					WHERE i.member_id = f.member_id AND i.key_id IS NULL AND i.acked_at IS NULL), 0)
			FROM room_floors f WHERE f.member_id = $1
			ORDER BY f.position, f.created_at`, memberID)
		if err != nil {
			return err
		}
		fs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Floor, error) {
			var f Floor
			return f, row.Scan(&f.ID, &f.Name, &f.Ground, &f.Position, &f.Rooms, &f.Unread, &f.Mentions)
		})
		if fs == nil {
			fs = []Floor{}
		}
		return err
	})
	return fs, err
}

// CreateFloor adds one of memberID's floors, last in position.
func (s *Store) CreateFloor(ctx context.Context, memberID, name string) (Floor, error) {
	var f Floor
	name, err := CheckFloorName(name)
	if err != nil {
		return f, err
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := groundFloorTx(ctx, tx, memberID); err != nil {
			return err
		}
		var pos int
		if err := tx.QueryRow(ctx, `SELECT COALESCE(max(position), -1) + 1 FROM room_floors WHERE member_id = $1`, memberID).Scan(&pos); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO room_floors (member_id, name, position) VALUES ($1, $2, $3)
			RETURNING id, name, ground, position`, memberID, name, pos).
			Scan(&f.ID, &f.Name, &f.Ground, &f.Position)
	})
	return f, notFound(err)
}

// UpdateFloor renames one of memberID's floors and moves it in the order:
// name and to are optional; to 0 is first. Only its owner's floor:
// ErrNotFound for anyone else's.
func (s *Store) UpdateFloor(ctx context.Context, memberID, id string, name *string, to *int) (Floor, error) {
	var f Floor
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var owner string
		if err := tx.QueryRow(ctx, `SELECT member_id FROM room_floors WHERE id = $1 AND member_id = $2`, id, memberID).Scan(&owner); err != nil {
			return notFound(err)
		}
		if name != nil {
			n, err := CheckFloorName(*name)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE room_floors SET name = $3 WHERE id = $1 AND member_id = $2`, id, memberID, n); err != nil {
				return err
			}
		}
		if to != nil {
			// Read the order, rewrite it with the floor at to.
			rows, err := tx.Query(ctx, `SELECT id FROM room_floors WHERE member_id = $1 ORDER BY position, created_at`, memberID)
			if err != nil {
				return err
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			ids = moveBefore(ids, id, *to)
			for i, fid := range ids {
				if _, err := tx.Exec(ctx, `UPDATE room_floors SET position = $3 WHERE id = $1 AND member_id = $2`, fid, memberID, i); err != nil {
					return err
				}
			}
		}
		return tx.QueryRow(ctx, `SELECT id, name, ground, position FROM room_floors WHERE id = $1 AND member_id = $2`, id, memberID).
			Scan(&f.ID, &f.Name, &f.Ground, &f.Position)
	})
	return f, err
}

// moveBefore returns ids with id at index to, keeping the rest in order.
func moveBefore(ids []string, id string, to int) []string {
	out := make([]string, 0, len(ids))
	for _, x := range ids {
		if x != id {
			out = append(out, x)
		}
	}
	if to < 0 {
		to = 0
	}
	if to > len(out) {
		to = len(out)
	}
	return append(append(out[:to:to], id), out[to:]...)
}

// RemoveFloor removes one of memberID's empty floors. The Ground floor is
// permanent (ErrFloorNotRemovable); a floor holding active rooms waits
// until they are moved or deleted (ErrFloorNotEmpty). The member's rooms
// pending deletion go to their Ground floor, so restoring one lands there
// when the floor it came from is gone.
func (s *Store) RemoveFloor(ctx context.Context, memberID, id string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var ground bool
		if err := tx.QueryRow(ctx, `SELECT ground FROM room_floors WHERE id = $1 AND member_id = $2`, id, memberID).Scan(&ground); err != nil {
			return notFound(err)
		}
		if ground {
			return ErrFloorNotRemovable
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM room_members rm JOIN rooms r ON r.id = rm.room_id
			WHERE rm.member_id = $2 AND rm.floor_id = $1 AND r.status = 'active'`, id, memberID).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrFloorNotEmpty
		}
		groundID, err := groundFloorTx(ctx, tx, memberID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE room_members rm SET floor_id = $3
			FROM rooms r WHERE r.id = rm.room_id AND rm.member_id = $2 AND rm.floor_id = $1 AND r.status = 'pending_delete'`, id, memberID, groundID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM room_floors WHERE id = $1 AND member_id = $2`, id, memberID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// MoveRoomToFloor moves one of memberID's rooms (slug or id) onto one of
// their floors: a room is always on exactly one floor, so this takes it
// off the floor it was on. Rooms pending deletion are not on a floor the
// member can reach (they are in the Basement): ErrNotFound.
func (s *Store) MoveRoomToFloor(ctx context.Context, memberID, roomRef, floorID string) (Room, error) {
	var room Room
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var owner string
		if err := tx.QueryRow(ctx, `SELECT member_id FROM room_floors WHERE id = $1 AND member_id = $2`, floorID, memberID).Scan(&owner); err != nil {
			return notFound(err)
		}
		r, err := oneRoomTx(ctx, tx, roomRef, memberID)
		if err != nil {
			return err
		}
		room = r
		_, err = tx.Exec(ctx, `UPDATE room_members SET floor_id = $3 WHERE room_id = $1 AND member_id = $2`, r.ID, memberID, floorID)
		return err
	})
	return room, err
}

// RoomsOnFloor lists the member's active rooms on one of their floors, by
// name: the floor's card on the Floors page. ErrNotFound for anyone
// else's floor.
func (s *Store) RoomsOnFloor(ctx context.Context, memberID, floorID string) ([]Room, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+roomCols+` FROM rooms r
		JOIN room_members rm ON rm.room_id = r.id AND rm.member_id = $2
		WHERE r.status = 'active' AND rm.floor_id = $1
		ORDER BY lower(r.name)`, floorID, memberID)
	if err != nil {
		return nil, err
	}
	rooms, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Room, error) {
		var r Room
		var repo repoCols
		err := row.Scan(&r.ID, &r.Slug, &r.Name, &r.Topic, &r.OwnerID, &r.Bucket, &r.Status, &r.LastSeq, &r.BytesUsed, &r.CreatedAt, &r.Role, &r.LastReadSeq,
			&r.AgentHops, &r.AgentBudget, &r.RouteAgentMessages, &r.AgentHopsCheck, &r.TeamID, &r.Team, &r.OpenedBy,
			&r.RetiredAt, &r.RetiredBy, &repo.remote, &repo.branch, &repo.name, &r.ProjectPath)
		r.Unread = max(r.LastSeq-r.LastReadSeq, 0)
		r.Repo = repo.repo()
		return r, err
	})
	if rooms == nil && err == nil {
		var owner string
		if err2 := s.Pool.QueryRow(ctx, `SELECT member_id FROM room_floors WHERE id = $1 AND member_id = $2`, floorID, memberID).Scan(&owner); err2 != nil {
			return nil, notFound(err2)
		}
		rooms = []Room{}
	}
	return rooms, err
}

// FloorIDByRoom maps each room the member belongs to (active rooms only)
// to the floor it sits on: for marking the room you are in as "visiting"
// when its floor is not the chosen one (0099).
func (s *Store) FloorIDByRoom(ctx context.Context, memberID string) (map[string]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT rm.room_id, rm.floor_id FROM room_members rm
		JOIN rooms r ON r.id = rm.room_id AND r.status = 'active'
		WHERE rm.member_id = $1`, memberID)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	_, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (bool, error) {
		var room, floor string
		if err := r.Scan(&room, &floor); err != nil {
			return false, err
		}
		out[room] = floor
		return false, nil
	})
	return out, err
}

// BasementCount is how many of memberID's rooms wait in the Basement
// (pending deletion): for the switcher's row (0099).
func (s *Store) BasementCount(ctx context.Context, memberID string) (int, error) {
	var n int
	err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM rooms WHERE owner_id = $1 AND status = 'pending_delete'`, memberID).Scan(&n)
	return n, err
}

// FloorRooms returns which of memberID's active rooms are on one of their
// floors: the sidebar's filter. ErrNotFound for anyone else's floor.
func (s *Store) FloorRooms(ctx context.Context, memberID, floorID string) (map[string]bool, error) {
	rows, err := s.Pool.Query(ctx, `SELECT r.id FROM rooms r
		JOIN room_members rm ON rm.room_id = r.id AND rm.member_id = $2
		WHERE r.status = 'active' AND rm.floor_id = $1`, floorID, memberID)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if ids == nil && err == nil {
		var owner string
		if err2 := s.Pool.QueryRow(ctx, `SELECT member_id FROM room_floors WHERE id = $1 AND member_id = $2`, floorID, memberID).Scan(&owner); err2 != nil {
			return nil, notFound(err2)
		}
		ids = []string{}
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, err
}
