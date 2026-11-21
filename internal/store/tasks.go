package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// TaskStatuses are the states a task moves through.
var TaskStatuses = []string{"open", "claimed", "blocked", "needs_review", "done", "cancelled"}

// Task is a unit of work. It belongs to a team, whose members see and work
// it, and is announced as a message in a room (RoomID, Room), whose thread
// holds its discussion.
type Task struct {
	ID        string     `json:"id"`
	TeamID    string     `json:"team_id"`
	Team      string     `json:"team"`
	RoomID    string     `json:"room_id"`
	Room      string     `json:"room"`
	MessageID string     `json:"message_id"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	Status    string     `json:"status"`
	Assignee  *string    `json:"assignee"` // "handle" or "handle/label"
	ClaimedBy *string    `json:"claimed_by"`
	CreatedBy string     `json:"created_by"`
	DueAt     *time.Time `json:"due_at"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

const taskSelect = `SELECT t.id, t.team_id, tm.slug, t.room_id, r.slug, t.message_id, t.title, t.body, t.status,
	CASE WHEN ak.id IS NOT NULL THEN am.handle || '/' || ak.label WHEN am.id IS NOT NULL THEN am.handle END,
	CASE WHEN ck.id IS NOT NULL THEN cm.handle || '/' || ck.label WHEN cm.id IS NOT NULL THEN cm.handle END,
	cb.handle, t.due_at, t.created_at, t.updated_at
	FROM tasks t JOIN teams tm ON tm.id = t.team_id JOIN rooms r ON r.id = t.room_id JOIN members cb ON cb.id = t.created_by
	LEFT JOIN members am ON am.id = t.assignee_member_id LEFT JOIN api_keys ak ON ak.id = t.assignee_key_id
	LEFT JOIN members cm ON cm.id = t.claimed_member_id LEFT JOIN api_keys ck ON ck.id = t.claimed_key_id`

func (s *Store) tasksWhere(ctx context.Context, q querier, where string, args ...any) ([]Task, error) {
	rows, err := q.Query(ctx, taskSelect+` WHERE `+where+` ORDER BY t.created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Task, error) {
		var t Task
		err := r.Scan(&t.ID, &t.TeamID, &t.Team, &t.RoomID, &t.Room, &t.MessageID, &t.Title, &t.Body, &t.Status, &t.Assignee, &t.ClaimedBy, &t.CreatedBy, &t.DueAt, &t.CreatedAt, &t.UpdatedAt)
		return t, err
	})
}

// Task returns one task in an active room.
func (s *Store) Task(ctx context.Context, id string) (Task, error) {
	ts, err := s.tasksWhere(ctx, s.Pool, `t.id::text = $1 AND r.status = 'active'`, id)
	if err != nil {
		return Task{}, notFound(err)
	}
	if len(ts) == 0 {
		return Task{}, ErrNotFound
	}
	return ts[0], nil
}

// TaskFilter narrows ListTasks.
type TaskFilter struct {
	TeamIDs  []string
	Status   string
	Assignee string // handle or handle/label
}

// ListTasks lists the tasks of the given teams.
func (s *Store) ListTasks(ctx context.Context, f TaskFilter) ([]Task, error) {
	where := []string{`t.team_id = ANY($1::uuid[])`, `r.status = 'active'`}
	args := []any{f.TeamIDs}
	if f.Status != "" {
		args = append(args, f.Status)
		where = append(where, fmt.Sprintf(`t.status = $%d`, len(args)))
	}
	if f.Assignee != "" {
		args = append(args, strings.TrimPrefix(f.Assignee, "@"))
		where = append(where, fmt.Sprintf(`(CASE WHEN ak.id IS NOT NULL THEN am.handle || '/' || ak.label ELSE am.handle END) = $%d`, len(args)))
	}
	return s.tasksWhere(ctx, s.Pool, strings.Join(where, " AND "), args...)
}

// NewTask is a task to create, with the message that announces it. Post's
// room is where it is announced; TeamID is the team it belongs to.
type NewTask struct {
	Post
	TeamID   string
	Title    string
	Body     string
	Assignee string // "", "handle" or "handle/label"
	DueAt    *time.Time
}

// ErrUnknownAssignee is returned when the assignee is not both on the
// task's team and in the room it is announced in.
var ErrUnknownAssignee = fmt.Errorf("store: assignee is not on this team and in this room")

// CreateTask posts the task's message and creates the task in one transaction.
func (s *Store) CreateTask(ctx context.Context, n NewTask, lim Limits) (Task, Message, error) {
	var aMember, aKey string
	deliver := true
	if n.Assignee != "" {
		h, l, _ := strings.Cut(strings.TrimPrefix(n.Assignee, "@"), "/")
		var err error
		var policy string
		var scopes []string
		if l == "" {
			err = s.Pool.QueryRow(ctx, `SELECT m.id FROM members m JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $2
				JOIN team_members tm ON tm.member_id = m.id AND tm.team_id = $3
				WHERE m.handle = $1 AND m.status = 'active'`, h, n.RoomID, n.TeamID).Scan(&aMember)
		} else {
			err = s.Pool.QueryRow(ctx, `SELECT m.id, k.id, k.mention_policy, k.scopes FROM api_keys k JOIN members m ON m.id = k.member_id
				JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $3
				JOIN team_members tm ON tm.member_id = m.id AND tm.team_id = $4
				WHERE m.handle = $1 AND k.label = $2 AND k.revoked_at IS NULL AND m.status = 'active'
				  AND (k.expires_at IS NULL OR k.expires_at > now())`, h, l, n.RoomID, n.TeamID).Scan(&aMember, &aKey, &policy, &scopes)
		}
		// An assignment wakes a key just as a mention does, so the key's
		// mention policy decides whether it is delivered; the task is
		// assigned either way.
		if aKey != "" && ((policy == "owner" && aMember != n.AuthorID) || !contains(scopes, "rooms:read")) {
			deliver = false
		}
		if err == pgx.ErrNoRows {
			return Task{}, Message{}, ErrUnknownAssignee
		}
		if err != nil {
			return Task{}, Message{}, err
		}
	}
	body := "**Task:** " + n.Title
	if n.Body != "" {
		body += "\n\n" + n.Body
	}
	n.Post.Body = body
	// Announcing a task is bookkeeping, not a turn in an agent chain.
	n.Post.NoHop = true
	msg, err := s.PostMessage(ctx, n.Post, lim)
	if err != nil {
		return Task{}, Message{}, err
	}
	var t Task
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var id string
		err := tx.QueryRow(ctx, `INSERT INTO tasks (team_id, room_id, message_id, title, body, assignee_member_id, assignee_key_id, created_by, due_at)
			VALUES ($9, $1, $2, $3, $4, NULLIF($5,'')::uuid, NULLIF($6,'')::uuid, $7, $8) RETURNING id`,
			n.RoomID, msg.ID, n.Title, n.Body, aMember, aKey, n.AuthorID, n.DueAt, n.TeamID).Scan(&id)
		if err != nil {
			return err
		}
		ts, err := s.tasksWhere(ctx, tx, `t.id = $1`, id)
		if err != nil {
			return err
		}
		t = ts[0]
		if deliver && aMember != "" && !(aKey == "" && aMember == n.AuthorID) && !(aKey != "" && aKey == n.KeyID) {
			if err := insertInbox(ctx, tx, recipient{memberID: aMember, keyID: aKey, reason: "assignment"}, n.RoomID, msg.ID, id); err != nil {
				return err
			}
		}
		_, err = emit(ctx, tx, n.RoomID, "", "task.created", t)
		return err
	})
	msg.Task = &t
	return t, msg, err
}

// ClaimTask atomically claims an open task. A task already claimed is ErrConflict.
func (s *Store) ClaimTask(ctx context.Context, id, memberID, keyID string) (Task, error) {
	var t Task
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var roomID string
		err := tx.QueryRow(ctx, `UPDATE tasks SET status = 'claimed', claimed_member_id = $2, claimed_key_id = NULLIF($3,'')::uuid, updated_at = now()
			WHERE id = $1 AND status = 'open' RETURNING room_id`, id, memberID, keyID).Scan(&roomID)
		if err == pgx.ErrNoRows {
			var exists bool
			_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tasks WHERE id = $1)`, id).Scan(&exists)
			if exists {
				return ErrConflict
			}
			return ErrNotFound
		}
		if err != nil {
			return notFound(err)
		}
		ts, err := s.tasksWhere(ctx, tx, `t.id = $1`, id)
		if err != nil {
			return err
		}
		t = ts[0]
		_, err = emit(ctx, tx, roomID, "", "task.updated", t)
		return err
	})
	return t, err
}

// UpdateTask changes a task's status (and optionally title or body). Moving a
// task back to open clears its claim.
func (s *Store) UpdateTask(ctx context.Context, id string, status, title, body *string) (Task, error) {
	var t Task
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var roomID string
		// Sending a task back for changes (needs_review → open) is a review
		// round; hand-offs in its thread are capped by those.
		err := tx.QueryRow(ctx, `UPDATE tasks SET status = COALESCE($2, status), title = COALESCE($3, title), body = COALESCE($4, body),
				review_rounds = review_rounds + CASE WHEN $2 = 'open' AND status = 'needs_review' THEN 1 ELSE 0 END,
				claimed_member_id = CASE WHEN $2 = 'open' THEN NULL ELSE claimed_member_id END,
				claimed_key_id = CASE WHEN $2 = 'open' THEN NULL ELSE claimed_key_id END,
				updated_at = now()
			WHERE id = $1 RETURNING room_id`, id, status, title, body).Scan(&roomID)
		if err != nil {
			return notFound(err)
		}
		ts, err := s.tasksWhere(ctx, tx, `t.id = $1`, id)
		if err != nil {
			return err
		}
		t = ts[0]
		_, err = emit(ctx, tx, roomID, "", "task.updated", t)
		return err
	})
	return t, err
}

// RoomTaskCount is how many tasks were announced in a room. They go with
// the room when it is deleted, whichever team they belong to.
func (s *Store) RoomTaskCount(ctx context.Context, roomID string) (int64, error) {
	var n int64
	err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE room_id = $1`, roomID).Scan(&n)
	return n, err
}

// DeleteTask deletes a task. Its announcement message and thread stay, as
// ordinary messages. A task.deleted event (the task as it was) tells open
// pages and task mirrors (kolo task sync) to drop it.
func (s *Store) DeleteTask(ctx context.Context, id string) (Task, error) {
	var t Task
	err := s.tx(ctx, func(tx pgx.Tx) error {
		ts, err := s.tasksWhere(ctx, tx, `t.id::text = $1`, id)
		if err != nil {
			return notFound(err)
		}
		if len(ts) == 0 {
			return ErrNotFound
		}
		t = ts[0]
		if _, err := tx.Exec(ctx, `DELETE FROM tasks WHERE id = $1`, t.ID); err != nil {
			return err
		}
		_, err = emit(ctx, tx, t.RoomID, "", "task.deleted", t)
		return err
	})
	return t, err
}
