package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Work rooms (0023): a room a team's PM (or its owner) opens for a batch of
// the team's tasks, so the work and its discussion stay out of the team's
// main room. It is linked to the team, owned by the team's owner, and
// records who opened it and which tasks it was opened for (so it can be
// retired once they are all finished, 0024).

// NewWorkRoom is a work room to create.
type NewWorkRoom struct {
	ID, Bucket  string // chosen by the caller: the bucket is created first
	Name, Topic string
	TeamID      string
	OwnerID     string // the team's owner
	OpenedBy    string // who opened it
	// Members besides the owner (the opener among them when it is not the
	// owner). Each must already be on the team; the caller checks.
	Members []string
	// TaskIDs are the team's tasks it is opened for.
	TaskIDs []string
}

// CreateWorkRoom creates a work room linked to its team, with its members
// and the tasks it is for, in one transaction. The room is returned as the
// opener sees it.
func (s *Store) CreateWorkRoom(ctx context.Context, n NewWorkRoom) (Room, error) {
	var r Room
	err := s.tx(ctx, func(tx pgx.Tx) error {
		id, err := insertRoom(ctx, tx, n.ID, n.OwnerID, n.Name, n.Topic, n.Bucket)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE rooms SET team_id = $2, opened_by = $3 WHERE id = $1`, id, n.TeamID, n.OpenedBy); err != nil {
			return err
		}
		for _, m := range n.Members {
			if _, err := tx.Exec(ctx, `INSERT INTO room_members (room_id, member_id, last_read_seq)
				SELECT $1, $2, 0 WHERE EXISTS (SELECT 1 FROM team_members WHERE team_id = $3 AND member_id = $2)
				ON CONFLICT DO NOTHING`, id, m, n.TeamID); err != nil {
				return err
			}
		}
		if err := addWorkRoomTasks(ctx, tx, id, n.TeamID, n.TaskIDs); err != nil {
			return err
		}
		r, err = scanRoom(tx.QueryRow(ctx, `SELECT `+roomCols+` FROM rooms r JOIN room_members rm ON rm.room_id = r.id AND rm.member_id = $2 WHERE r.id = $1`, id, n.OpenedBy))
		if err != nil {
			return err
		}
		if _, err := emit(ctx, tx, r.ID, "", "room.created", map[string]any{"room": r.Slug, "name": r.Name, "topic": r.Topic}); err != nil {
			return err
		}
		return emitRoomTeam(ctx, tx, r.ID)
	})
	return r, err
}

func addWorkRoomTasks(ctx context.Context, tx pgx.Tx, roomID, teamID string, taskIDs []string) error {
	if len(taskIDs) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO work_room_tasks (room_id, task_id)
		SELECT $1, id FROM tasks WHERE id = ANY($2::uuid[]) AND team_id = $3 ON CONFLICT DO NOTHING`, roomID, taskIDs, teamID)
	return err
}

// AddWorkRoomTask records that a work room is also for taskID (a task of
// the room's team moved into it later). Rooms that are not work rooms are
// left alone.
func (s *Store) AddWorkRoomTask(ctx context.Context, roomID, taskID string) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO work_room_tasks (room_id, task_id)
		SELECT r.id, k.id FROM rooms r JOIN tasks k ON k.team_id = r.team_id
		WHERE r.id = $1 AND k.id = $2 AND r.opened_by IS NOT NULL ON CONFLICT DO NOTHING`, roomID, taskID)
	return err
}

// WorkRoomTasks lists the ids of the tasks a work room was opened for (and
// those moved in later), in the order they were added, oldest task first.
func (s *Store) WorkRoomTasks(ctx context.Context, roomID string) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT w.task_id::text FROM work_room_tasks w JOIN tasks k ON k.id = w.task_id
		WHERE w.room_id = $1 ORDER BY w.added_at, k.created_at, k.id`, roomID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
