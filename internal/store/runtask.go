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
// the task's thread.
type taskHandoff struct {
	taskID, root, messageID string
}

// handoffTask finds the one task of p's room that top-level message msgID
// names and copies the message into the task's thread. Nil when it names
// none, or more than one.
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
	rows, err := tx.Query(ctx, `SELECT DISTINCT t.id::text, t.message_id::text FROM tasks t
		WHERE t.room_id = $1 AND t.message_id <> $2 AND (t.id::text LIKE ANY($3::text[]) OR t.message_id::text = ANY($4::text[]))
		LIMIT 2`, p.RoomID, msgID, prefixes, full)
	if err != nil {
		return nil, err
	}
	type hit struct{ id, msg string }
	hits, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (hit, error) {
		var h hit
		err := r.Scan(&h.id, &h.msg)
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
	copyMsg, err := s.postTx(ctx, tx, Post{RoomID: p.RoomID, ThreadID: root, AuthorID: p.AuthorID, KeyID: p.KeyID, KeyLabel: p.KeyLabel,
		Body: HandoffPrefix + "\n\n" + quoted, Notice: true}, lim)
	if err != nil {
		return nil, err
	}
	return &taskHandoff{taskID: hits[0].id, root: root, messageID: copyMsg.ID}, nil
}

// RunTask is the task a run belongs to, and the root of the task's thread,
// or nil. trigger is the run's trigger (nil for none).
func (s *Store) RunTask(ctx context.Context, run Run, trigger *Message) (*Task, string, error) {
	var id *string
	if err := s.Pool.QueryRow(ctx, `SELECT task_id::text FROM agent_runs WHERE id = $1`, run.ID).Scan(&id); err != nil {
		return nil, "", notFound(err)
	}
	if id == nil && trigger != nil {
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
