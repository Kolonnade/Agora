package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/Kolonnade/Agora/internal/mention"
	"github.com/jackc/pgx/v5"
)

// Attention (0139, 0146): a message that asks a person to decide or act,
// such as a task going blocked, reaches those people at once and whatever
// they are doing. The message is flagged needs_human with the ask (and no
// held agents), each person gets an "attention" inbox item and a
// notification item even when Agora is open on a device or the room is
// muted, and a push that skips the batching delay and the cooldown.

// attentionTx flags message id and tells people. Called inside postTx.
func (s *Store) attentionTx(ctx context.Context, tx pgx.Tx, id, roomID, taskID, ask string, people []string) error {
	if _, err := tx.Exec(ctx, `UPDATE messages SET needs_human = true, held_reason = $2, held_agents = NULL WHERE id = $1`, id, ask); err != nil {
		return err
	}
	return s.attentionTell(ctx, tx, id, roomID, taskID, people)
}

// attentionTell gives people an attention inbox item, a notification item
// and a push due now for message id.
func (s *Store) attentionTell(ctx context.Context, tx pgx.Tx, id, roomID, taskID string, people []string) error {
	rows, err := tx.Query(ctx, `SELECT m.id::text FROM members m
		LEFT JOIN member_notification_state n ON n.member_id = m.id
		WHERE m.id = ANY($1::uuid[]) AND m.kind = 'person' AND m.status = 'active'
		  AND COALESCE(n.notify_level, 'mentions_and_dms') <> 'none'`, people)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, p := range ids {
		if err := insertInbox(ctx, tx, recipient{memberID: p, reason: "attention"}, roomID, id, taskID); err != nil {
			return err
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO notification_items (member_id, message_id, room_id, created_at)
		SELECT m, $2, $3, $4 FROM unnest($1::uuid[]) AS m
		ON CONFLICT (member_id, message_id) DO UPDATE SET created_at = excluded.created_at, pushed_at = NULL, emailed_at = NULL, cleared_at = NULL`,
		ids, id, roomID, s.now()); err != nil {
		return err
	}
	return s.scheduleAttentionPush(ctx, tx, ids)
}

// scheduleAttentionPush makes a push due now for these people: no batching
// delay, no cooldown (0146). Ordinary pushes keep both.
func (s *Store) scheduleAttentionPush(ctx context.Context, tx pgx.Tx, memberIDs []string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO member_notification_state (member_id, push_due_at)
		SELECT m, $2::timestamptz FROM unnest($1::uuid[]) AS m
		WHERE EXISTS (SELECT 1 FROM push_subscriptions ps WHERE ps.member_id = m)
		ON CONFLICT (member_id) DO UPDATE SET push_due_at = $2::timestamptz
		WHERE member_notification_state.push_enabled`, memberIDs, s.now())
	return err
}

// kickPush wakes the push sender now instead of at its next poll.
func (s *Store) kickPush() {
	if s.PushKick == nil {
		return
	}
	select {
	case s.PushKick <- struct{}{}:
	default:
	}
}

// TaskPeople are the people to tell about a task: the owners of the
// agents it is assigned to, claimed by or created by (or those people
// themselves), and its team's owner.
func (s *Store) TaskPeople(ctx context.Context, taskID string) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT DISTINCT p.id::text FROM (
			SELECT COALESCE(m.owner_id, m.id) AS id FROM tasks t
			JOIN members m ON m.id IN (t.assignee_member_id, t.claimed_member_id, t.created_by)
			WHERE t.id = $1
			UNION SELECT tm.owner_id FROM tasks t JOIN teams tm ON tm.id = t.team_id WHERE t.id = $1
		) x JOIN members p ON p.id = x.id AND p.kind = 'person' AND p.status = 'active'`, taskID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// blockedAttention flags a blocked task's announcement in its room (so the
// room shows "Needs a person: Task blocked: …" under the task) and tells
// its people at once (0139). by is who blocked it; they are not told.
// The status note the API posts in the thread says the rest, so nothing
// new is posted.
func (s *Store) blockedAttention(ctx context.Context, t Task, by, why string) error {
	people, err := s.TaskPeople(ctx, t.ID)
	if err != nil {
		return err
	}
	var tell []string
	for _, p := range people {
		if p != by {
			tell = append(tell, p)
		}
	}
	if n := strings.TrimSpace(t.StatusNote); n != "" {
		why = n
	}
	why = strings.TrimSpace(why)
	if why == "" {
		why = "no reason given"
	}
	ask := fmt.Sprintf("Task blocked: %s — %s", t.Title, why)
	if r := []rune(ask); len(r) > 300 {
		ask = string(r[:299]) + "…"
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		// A message holding agents back keeps that flag; it is told anyway.
		var held bool
		if err := tx.QueryRow(ctx, `SELECT held_agents IS NOT NULL FROM messages WHERE id = $1`, t.MessageID).Scan(&held); err != nil {
			return notFound(err)
		}
		if held {
			return s.attentionTell(ctx, tx, t.MessageID, t.RoomID, t.ID, tell)
		}
		if err := s.attentionTx(ctx, tx, t.MessageID, t.RoomID, t.ID, ask, tell); err != nil {
			return err
		}
		return s.emitMessageUpdated(ctx, tx, t.RoomID, t.MessageID)
	})
	if err == nil {
		s.kickPush()
	}
	return err
}

// clearAttention unflags a task's announcement once it is no longer
// blocked.
func (s *Store) clearAttention(ctx context.Context, t Task) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE messages SET needs_human = false, held_reason = '' WHERE id = $1 AND needs_human AND held_agents IS NULL`, t.MessageID)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return s.emitMessageUpdated(ctx, tx, t.RoomID, t.MessageID)
	})
}

func (s *Store) emitMessageUpdated(ctx context.Context, tx pgx.Tx, roomID, msgID string) error {
	m, err := scanMessage(tx.QueryRow(ctx, `SELECT `+msgCols+msgFrom+` WHERE m.id = $1`, msgID))
	if err != nil {
		return err
	}
	ms := []Message{m}
	if err := s.fill(ctx, tx, ms); err != nil {
		return err
	}
	_, err = emit(ctx, tx, roomID, "", "message.updated", ms[0])
	return err
}

// AttentionPeople are who a message asking for a person goes to: the
// author's owner when the author is an agent, and the people it mentions.
// The author is never among them.
func (s *Store) AttentionPeople(ctx context.Context, authorID, body string) ([]string, error) {
	var handles []string
	for _, m := range mention.Parse(body) {
		if m.Label == "" {
			handles = append(handles, strings.ToLower(m.Handle))
		}
	}
	rows, err := s.Pool.Query(ctx, `SELECT DISTINCT p.id::text FROM members p
		WHERE p.kind = 'person' AND p.status = 'active' AND p.id <> $1
		  AND (p.id = (SELECT owner_id FROM members WHERE id = $1) OR lower(p.handle) = ANY($2::text[]))`, authorID, handles)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// AttentionAsk is the flag's text for a message: ask, or the body's first
// line, shortened.
func AttentionAsk(ask, body string) string {
	s := strings.TrimSpace(ask)
	if s == "" {
		s, _, _ = strings.Cut(strings.TrimSpace(body), "\n")
		s = strings.Trim(s, "*# ")
	}
	if r := []rune(s); len(r) > 200 {
		s = string(r[:199]) + "…"
	}
	return s
}
