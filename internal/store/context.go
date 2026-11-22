package store

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Recent activity only (0025): a run's context reads the room's messages
// newer than its team's context_days, at most context_messages of them. Two
// things are sent whatever their age: the hand-off chain that led to the
// trigger, and the team's active tasks.

// RoomContextLimits returns the context limits of the team roomID is linked
// to (nil: the server's default) and the team's id ("" for a room on no
// team).
func (s *Store) RoomContextLimits(ctx context.Context, roomID string) (teamID string, days, messages *int, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT COALESCE(t.id::text, ''), t.context_days, t.context_messages
		FROM rooms r LEFT JOIN teams t ON t.id = r.team_id WHERE r.id = $1`, roomID).Scan(&teamID, &days, &messages)
	return teamID, days, messages, notFound(err)
}

// MaxHandoff is how many steps HandoffChain follows back.
const MaxHandoff = 8

// HandoffChain follows the runs that led to m, newest first: m was posted
// with a run's token, so the message that woke that run comes before it;
// if an agent posted that one too, the message that woke its run, and so
// on, up to a message not posted by a run (a person's), at most MaxHandoff
// steps. Only messages of roomID are followed. It reads runs, not the
// room, so it reaches past the context's age limit.
func (s *Store) HandoffChain(ctx context.Context, roomID string, m Message) ([]Message, error) {
	rows, err := s.Pool.Query(ctx, `WITH RECURSIVE chain(id, depth) AS (
			SELECT x.message_id, 1 FROM messages w JOIN agent_runs x ON x.token_key_id = w.via_key_id
			WHERE w.id = $1 AND w.via_key_id IS NOT NULL AND x.message_id IS NOT NULL
		UNION
			SELECT x.message_id, c.depth + 1 FROM chain c JOIN messages w ON w.id = c.id
			JOIN agent_runs x ON x.token_key_id = w.via_key_id
			WHERE w.via_key_id IS NOT NULL AND x.message_id IS NOT NULL AND c.depth < $3
		)
		SELECT DISTINCT c.id::text FROM chain c JOIN messages m ON m.id = c.id
		WHERE m.room_id = $2 AND m.deleted_at IS NULL`, m.ID, roomID, MaxHandoff)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(ids))
	for _, id := range ids {
		x, err := s.MessageByID(ctx, id)
		if err != nil {
			continue
		}
		out = append(out, x)
	}
	return out, nil
}

// StatusNotePrefix starts the notice a status note posts in its task's
// thread (internal/api).
const StatusNotePrefix = "**Status note:** "

// ContextTask is a task as a run's context shows it: the task, and the
// latest replies in its thread within the context's age limit.
type ContextTask struct {
	Task
	Replies []Message `json:"replies"`
}

// Limits on the tasks in a run's context.
const (
	MaxContextTasks    = 30
	ContextTaskReplies = 3
)

// ContextTasks lists a team's tasks for a run's context: those still being
// worked on (open, claimed, blocked, needs_review), then those finished or
// cancelled since notBefore, at most MaxContextTasks, each with its
// latest ContextTaskReplies thread replies since notBefore. Tasks finished
// before notBefore are left out. Replies are read only from rooms memberID
// (the agent the run is for) belongs to: a task announced in a work room it
// is not in shows its status and note, not its thread. An agent that is
// not on the team gets none, as list_tasks shows it none. Tasks of a room
// pending deletion (0032) are hidden, as everywhere.
func (s *Store) ContextTasks(ctx context.Context, teamID, memberID string, notBefore time.Time) ([]ContextTask, error) {
	if on, err := s.IsTeamMember(ctx, teamID, memberID); err != nil || !on {
		return nil, err
	}
	ts, err := s.tasksWhere(ctx, s.Pool, `t.team_id = $1 AND r.status = 'active' AND (t.status NOT IN ('done', 'cancelled')
		OR ($2::timestamptz IS NOT NULL AND t.updated_at >= $2::timestamptz))`, teamID, nullTime(notBefore))
	if err != nil {
		return nil, err
	}
	// Work under way first (claimed, blocked, in review), then open
	// tasks, then finished ones; newest first within each, as tasksWhere
	// orders. Over MaxContextTasks the tail is cut.
	rank := map[string]int{"claimed": 0, "blocked": 0, "needs_review": 0, "needs_build": 0, "in_review": 0, "changes_requested": 0, "approved": 0, "open": 1}
	all := slices.Clone(ts)
	slices.SortStableFunc(all, func(a, b Task) int {
		ra, ok := rank[a.Status]
		if !ok {
			ra = 2
		}
		rb, ok := rank[b.Status]
		if !ok {
			rb = 2
		}
		return ra - rb
	})
	if len(all) > MaxContextTasks {
		all = all[:MaxContextTasks]
	}
	out := make([]ContextTask, 0, len(all))
	in := map[string]bool{}
	for _, t := range all {
		k := ContextTask{Task: t, Replies: []Message{}}
		if _, seen := in[t.RoomID]; !seen {
			ok, err := s.IsRoomMember(ctx, t.RoomID, memberID)
			if err != nil {
				return nil, err
			}
			in[t.RoomID] = ok
		}
		if !in[t.RoomID] {
			out = append(out, k)
			continue
		}
		root := s.TaskThreadRoot(ctx, t.MessageID)
		rs, err := s.ListMessages(ctx, t.RoomID, ListOptions{ThreadID: root, Limit: 4 * ContextTaskReplies, NotBefore: notBefore})
		if err != nil {
			return nil, err
		}
		// The status-note notices (0023) repeat what StatusNote holds.
		for _, m := range rs {
			if !strings.HasPrefix(m.Body, StatusNotePrefix) {
				k.Replies = append(k.Replies, m)
			}
		}
		if n := len(k.Replies); n > ContextTaskReplies {
			k.Replies = k.Replies[n-ContextTaskReplies:]
		}
		out = append(out, k)
	}
	return out, nil
}

func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
