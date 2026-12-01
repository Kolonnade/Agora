package store

import (
	"context"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Task runs (0043): a run that belongs to a task starts with only that task
// (the task, its thread, the trigger and the room's pins), not the room's
// history, and the runner keeps a CLI session per agent and task.
//
// A run belongs to a task when its trigger is the task's announcement or a
// message in the task's thread, or when the server moved it into the
// task's thread: a top-level message that hands a task to an agent ("@elliot
// please take task 1a2b3c4d") is copied into the task's thread, and the
// agent's run starts there (agent_runs.task_id).

var (
	// taskWord: a hand-off names a task by a short id only next to the
	// word "task", so a commit hash or other hex does not move a run.
	taskWord = regexp.MustCompile(`(?i)\btasks?\b`)
	// taskRef is a task's full id (or its announcement's, as in a thread
	// link), or a short id: at least 6 hex digits, as prompts and task
	// files show the first 8.
	taskRef = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b|\b[0-9a-f]{6,32}\b`)
)

// HandoffPrefix starts the copy of a top-level hand-off that the server
// posts in the task's thread.
const HandoffPrefix = "**Hand-off for this task** (posted at the top level of the room; the work goes on in this thread):"

// taskHandoff is where a top-level hand-off's runs go: the copy posted in
// the task's thread, in roomID.
type taskHandoff struct {
	taskID, roomID, root, messageID string
}

// reaches reports whether agentID's run can move to the hand-off's thread:
// the agent is in its room. One that is not keeps its run where it was
// mentioned.
func (h *taskHandoff) reaches(ctx context.Context, q querier, agentID string) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM room_members WHERE room_id = $1 AND member_id = $2)`, h.roomID, agentID).Scan(&ok)
	return ok, err
}

// handoffTask finds the one task that top-level message msgID names and
// copies the message into the task's thread. The task is one announced in
// p's room, or one of the room's team announced in another of the team's
// rooms (a work room, 0023) that the author can post in: they are in it, it
// is not retired, and their key (if any) may use it (0045). Nil when it
// names none, or more than one.
func (s *Store) handoffTask(ctx context.Context, tx pgx.Tx, msgID string, p Post, lim Limits) (*taskHandoff, error) {
	body := strings.ToLower(p.Body)
	short := taskWord.MatchString(body)
	var prefixes, full []string
	for _, ref := range taskRef.FindAllString(body, 20) {
		if len(ref) == 36 {
			full = append(full, ref)
			prefixes = append(prefixes, ref)
		} else if short {
			prefixes = append(prefixes, ref+"%")
		}
	}
	if len(prefixes) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT t.id::text, t.message_id::text, t.room_id::text FROM tasks t JOIN rooms r ON r.id = t.room_id
		WHERE t.message_id <> $2 AND (t.id::text LIKE ANY($3::text[]) OR t.message_id::text = ANY($4::text[]))
		  AND (t.room_id = $1 OR (t.team_id = (SELECT team_id FROM rooms WHERE id = $1) AND r.team_id = t.team_id
			AND r.status = 'active' AND r.retired_at IS NULL
			AND EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = r.id AND rm.member_id = $5)
			AND NOT EXISTS (SELECT 1 FROM api_keys k WHERE k.id = NULLIF($6, '')::uuid AND k.room_ids IS NOT NULL AND NOT (r.id = ANY(k.room_ids)))))
		LIMIT 2`, p.RoomID, msgID, prefixes, full, p.AuthorID, p.KeyID)
	if err != nil {
		return nil, err
	}
	type hit struct{ id, msg, room string }
	hits, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (hit, error) {
		var h hit
		err := r.Scan(&h.id, &h.msg, &h.room)
		return h, err
	})
	if err != nil || len(hits) != 1 {
		return nil, err
	}
	var root string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(thread_id, id)::text FROM messages WHERE id = $1 AND deleted_at IS NULL`, hits[0].msg).Scan(&root); err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	quoted := "> " + strings.ReplaceAll(strings.TrimSpace(p.Body), "\n", "\n> ")
	if hits[0].room != p.RoomID {
		// Handed off from another of the team's rooms: say which.
		var slug string
		if err := tx.QueryRow(ctx, `SELECT slug FROM rooms WHERE id = $1`, p.RoomID).Scan(&slug); err != nil {
			return nil, err
		}
		quoted += "\n\n_Posted in #" + slug + "._"
	}
	copyMsg, err := s.postTx(ctx, tx, Post{RoomID: hits[0].room, ThreadID: root, AuthorID: p.AuthorID, KeyID: p.KeyID, KeyLabel: p.KeyLabel,
		Body: HandoffPrefix + "\n\n" + quoted, Notice: true}, lim)
	if err != nil {
		return nil, err
	}
	return &taskHandoff{taskID: hits[0].id, roomID: hits[0].room, root: root, messageID: copyMsg.ID}, nil
}

// RunTask is the task a run belongs to, and the root of the task's thread,
// or nil. trigger is the run's trigger (nil for none).
func (s *Store) RunTask(ctx context.Context, run Run, trigger *Message) (*Task, string, error) {
	var id *string
	if err := s.Pool.QueryRow(ctx, `SELECT task_id::text FROM agent_runs WHERE id = $1`, run.ID).Scan(&id); err != nil {
		return nil, "", notFound(err)
	}
	if id == nil && trigger != nil && trigger.ID != "" { // a scheduled run's request is no message (0126)
		// The trigger is a task's announcement, or is in the thread of a
		// task's announcement (or of the message a task was announced
		// under: TaskThreadRoot).
		var err error
		if trigger.ThreadID == nil {
			err = s.Pool.QueryRow(ctx, `SELECT id::text FROM tasks WHERE message_id = $1 AND room_id = $2`, trigger.ID, run.RoomID).Scan(&id)
		} else {
			err = s.Pool.QueryRow(ctx, `SELECT t.id::text FROM tasks t JOIN messages m ON m.id = t.message_id
				WHERE t.room_id = $2 AND (t.message_id = $1 OR m.thread_id = $1)
				ORDER BY (t.message_id = $1) DESC, t.created_at LIMIT 1`, *trigger.ThreadID, run.RoomID).Scan(&id)
		}
		if err != nil && err != pgx.ErrNoRows {
			return nil, "", err
		}
	}
	if id == nil {
		return nil, "", nil
	}
	t, err := s.Task(ctx, *id)
	if err == ErrNotFound || (err == nil && t.RoomID != run.RoomID) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	return &t, s.TaskThreadRoot(ctx, t.MessageID), nil
}
