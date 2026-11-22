package store

// Away notifications (issue 0027, docs/notifications.md): presence, the
// notification items written while a person is away, Clear, the per-room
// mute and the per-person settings. Web Push (0028) and the evening email
// (0029) read the items and the scheduling columns kept here.

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Presence timing: the page reports at least every HeartbeatEvery, and a
// socket that hasn't reported for PresenceTTL counts as gone.
const (
	HeartbeatEvery = 30 * time.Second
	PresenceTTL    = 90 * time.Second
)

// now is the store's clock. Tests set Store.Clock to move time.
func (s *Store) now() time.Time {
	if s.Clock != nil {
		return s.Clock()
	}
	return time.Now()
}

// SetPresence records one browser socket's state: visible or hidden, seen now.
func (s *Store) SetPresence(ctx context.Context, connID, memberID string, visible bool) error {
	return s.SetPresenceIn(ctx, connID, memberID, "", visible)
}

// SetPresenceIn is SetPresence for a page that shows a room's chat (roomID,
// or "" for any other page): a person viewing a room gets no feed entries
// for it (0030). A roomID that isn't a UUID counts as "".
func (s *Store) SetPresenceIn(ctx context.Context, connID, memberID, roomID string, visible bool) error {
	if !isUUID(roomID) {
		roomID = ""
	}
	_, err := s.Pool.Exec(ctx, `INSERT INTO presence (conn_id, member_id, visible, last_seen, room_id) VALUES ($1, $2, $3, $4, NULLIF($5, '')::uuid)
		ON CONFLICT (conn_id) DO UPDATE SET visible = EXCLUDED.visible, last_seen = EXCLUDED.last_seen, room_id = EXCLUDED.room_id`,
		connID, memberID, visible, s.now(), roomID)
	return err
}

// PresenceGone forgets a socket that closed.
func (s *Store) PresenceGone(ctx context.Context, connID string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM presence WHERE conn_id = $1`, connID)
	return err
}

// IsActive reports whether a person has any live socket on a visible page.
func (s *Store) IsActive(ctx context.Context, memberID string) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM presence WHERE member_id = $1 AND visible AND last_seen > $2)`,
		memberID, s.now().Add(-PresenceTTL)).Scan(&ok)
	return ok, err
}

// PrunePresence deletes sockets not seen for a while (a process that died
// leaves its rows behind). They already count as gone; this keeps the table
// small.
func (s *Store) PrunePresence(ctx context.Context) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM presence WHERE last_seen < $1`, s.now().Add(-10*PresenceTTL))
	return err
}

// notifyAway writes notification items for a new message. mentioned are
// the people whose inbox got it as a mention, assignment or reply (their
// "mentions and DMs"); everyone else in the room is a candidate only at the
// "all" level. Nobody active gets an item, nor the author, nor an agent, nor
// anyone at level "none". A muted room creates items only for @mentions.
func (s *Store) notifyAway(ctx context.Context, tx pgx.Tx, msgID, roomID, authorID string, mentioned map[string]string) error {
	ids := make([]string, 0, len(mentioned))
	reasons := make([]string, 0, len(mentioned))
	for id, why := range mentioned {
		ids = append(ids, id)
		reasons = append(reasons, why)
	}
	rows, err := tx.Query(ctx, `
		WITH addressed AS (SELECT * FROM unnest($4::uuid[], $5::text[]) AS a(member_id, reason))
		INSERT INTO notification_items (member_id, message_id, room_id, created_at)
		SELECT rm.member_id, $1, $2, $6
		FROM room_members rm
		JOIN members m ON m.id = rm.member_id AND m.kind = 'person' AND m.status = 'active'
		LEFT JOIN member_notification_state n ON n.member_id = rm.member_id
		LEFT JOIN addressed a ON a.member_id = rm.member_id
		WHERE rm.room_id = $2 AND rm.member_id <> $3
		  AND COALESCE(n.notify_level, 'mentions_and_dms') <> 'none'
		  AND (a.member_id IS NOT NULL OR COALESCE(n.notify_level, 'mentions_and_dms') = 'all')
		  AND (NOT rm.muted OR a.reason = 'mention')
		  AND NOT EXISTS (SELECT 1 FROM presence pr WHERE pr.member_id = rm.member_id AND pr.visible AND pr.last_seen > $7)
		ON CONFLICT (member_id, message_id) DO NOTHING
		RETURNING member_id::text`,
		msgID, roomID, authorID, ids, reasons, s.now(), s.now().Add(-PresenceTTL))
	if err != nil {
		return err
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	return s.schedulePush(ctx, tx, got)
}

// notifyAwayFromInbox runs notifyAway for a message whose inbox rows are
// already written: a person's mention or reply row marks them addressed.
func (s *Store) notifyAwayFromInbox(ctx context.Context, tx pgx.Tx, msgID, roomID, authorID string) error {
	rows, err := tx.Query(ctx, `SELECT member_id::text, reason FROM inbox
		WHERE message_id = $1 AND key_id IS NULL AND reason IN ('mention', 'reply', 'assignment')`, msgID)
	if err != nil {
		return err
	}
	addressed := map[string]string{}
	for rows.Next() {
		var id, why string
		if err := rows.Scan(&id, &why); err != nil {
			rows.Close()
			return err
		}
		if addressed[id] != "mention" {
			addressed[id] = why
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	return s.notifyAway(ctx, tx, msgID, roomID, authorID, addressed)
}

// ClearNotifications is Clear: the person is back. Every pending item is
// cleared, a scheduled push is cancelled and the push cooldown reset (so
// tonight's email skips them too). Their other pages and devices hear
// notifications.cleared and drop what they show.
//
// It returns how many items it cleared, and how many of those had been
// pushed: only then is there a notification on a device for Web Push to
// close (0028).
func (s *Store) ClearNotifications(ctx context.Context, memberID string) (n, pushed int64, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		now := s.now()
		// The settings row first, then the items: the order the push poller
		// and the evening email lock them in, so they can't deadlock.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM member_notification_state WHERE member_id = $1 FOR UPDATE`, memberID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `WITH c AS (UPDATE notification_items SET cleared_at = $2 WHERE member_id = $1 AND cleared_at IS NULL RETURNING pushed_at)
			SELECT count(*), count(pushed_at) FROM c`, memberID, now).Scan(&n, &pushed); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO member_notification_state (member_id, last_cleared_at) VALUES ($1, $2)
			ON CONFLICT (member_id) DO UPDATE SET push_due_at = NULL, last_push_at = NULL, last_cleared_at = EXCLUDED.last_cleared_at`,
			memberID, now); err != nil {
			return err
		}
		_, err := emit(ctx, tx, "", memberID, "notifications.cleared", map[string]any{"cleared": n})
		return err
	})
	return n, pushed, err
}

// NotificationItem is one pending (uncleared) item.
type NotificationItem struct {
	ID        int64      `json:"id"`
	MessageID string     `json:"message_id"`
	RoomID    string     `json:"room_id"`
	CreatedAt time.Time  `json:"created_at"`
	PushedAt  *time.Time `json:"pushed_at,omitempty"`
	EmailedAt *time.Time `json:"emailed_at,omitempty"`
}

// PendingNotifications lists a person's uncleared items, oldest first.
// Items of a room pending deletion (0032) are left out while it is hidden,
// and come back if its deletion is cancelled.
func (s *Store) PendingNotifications(ctx context.Context, memberID string) ([]NotificationItem, error) {
	rows, err := s.Pool.Query(ctx, `SELECT i.id, i.message_id, i.room_id, i.created_at, i.pushed_at, i.emailed_at FROM notification_items i
		JOIN rooms r ON r.id = i.room_id AND r.status = 'active'
		WHERE i.member_id = $1 AND i.cleared_at IS NULL ORDER BY i.id`, memberID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (NotificationItem, error) {
		var it NotificationItem
		err := r.Scan(&it.ID, &it.MessageID, &it.RoomID, &it.CreatedAt, &it.PushedAt, &it.EmailedAt)
		return it, err
	})
}

// NotifySettings are a person's notification settings.
type NotifySettings struct {
	NotifyLevel  string `json:"notify_level"`
	PushEnabled  bool   `json:"push_enabled"`
	HidePreviews bool   `json:"hide_previews"`
	EmailEnabled bool   `json:"email_enabled"`
	EmailHour    int    `json:"email_hour"`
	Timezone     string `json:"timezone"`
}

// DefaultNotifySettings apply until a person changes them.
var DefaultNotifySettings = NotifySettings{NotifyLevel: "mentions_and_dms", PushEnabled: true, EmailEnabled: true, EmailHour: 18}

// NotifyLevels are the allowed notify_level values.
var NotifyLevels = []string{"all", "mentions_and_dms", "none"}

// ErrBadSetting: a notification setting value is out of range.
var ErrBadSetting = errors.New("store: bad notification setting")

// Validate checks every field.
func (n NotifySettings) Validate() error {
	okLevel := false
	for _, l := range NotifyLevels {
		okLevel = okLevel || l == n.NotifyLevel
	}
	if !okLevel || n.EmailHour < 0 || n.EmailHour > 23 {
		return ErrBadSetting
	}
	if n.Timezone != "" {
		if _, err := time.LoadLocation(n.Timezone); err != nil || n.Timezone == "Local" {
			return ErrBadSetting
		}
	}
	return nil
}

// NotifySettingsFor returns a person's settings, or the defaults.
func (s *Store) NotifySettingsFor(ctx context.Context, memberID string) (NotifySettings, error) {
	n := DefaultNotifySettings
	err := s.Pool.QueryRow(ctx, `SELECT notify_level, push_enabled, hide_previews, email_enabled, email_hour, timezone
		FROM member_notification_state WHERE member_id = $1`, memberID).
		Scan(&n.NotifyLevel, &n.PushEnabled, &n.HidePreviews, &n.EmailEnabled, &n.EmailHour, &n.Timezone)
	if err == pgx.ErrNoRows {
		return DefaultNotifySettings, nil
	}
	return n, err
}

// SetNotifySettings stores a person's settings (validated first).
func (s *Store) SetNotifySettings(ctx context.Context, memberID string, n NotifySettings) (NotifySettings, error) {
	if err := n.Validate(); err != nil {
		return n, err
	}
	_, err := s.Pool.Exec(ctx, `INSERT INTO member_notification_state (member_id, notify_level, push_enabled, hide_previews, email_enabled, email_hour, timezone)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (member_id) DO UPDATE SET notify_level = EXCLUDED.notify_level, push_enabled = EXCLUDED.push_enabled,
			hide_previews = EXCLUDED.hide_previews, email_enabled = EXCLUDED.email_enabled, email_hour = EXCLUDED.email_hour,
			timezone = EXCLUDED.timezone, updated_at = now()`,
		memberID, n.NotifyLevel, n.PushEnabled, n.HidePreviews, n.EmailEnabled, n.EmailHour, n.Timezone)
	return n, err
}

// SetTimezone records the browser's IANA time zone when it changed. An
// invalid name is ignored (it comes from the page, unchecked).
func (s *Store) SetTimezone(ctx context.Context, memberID, tz string) error {
	if tz == "" || tz == "Local" {
		return nil
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return nil
	}
	_, err := s.Pool.Exec(ctx, `INSERT INTO member_notification_state (member_id, timezone) VALUES ($1, $2)
		ON CONFLICT (member_id) DO UPDATE SET timezone = EXCLUDED.timezone, updated_at = now()
		WHERE member_notification_state.timezone IS DISTINCT FROM EXCLUDED.timezone`, memberID, tz)
	return err
}

// SetRoomMuted mutes or unmutes a room for one of its members.
func (s *Store) SetRoomMuted(ctx context.Context, roomID, memberID string, muted bool) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE room_members SET muted = $3 WHERE room_id = $1 AND member_id = $2`, roomID, memberID, muted)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RoomMuted reports whether a member muted a room.
func (s *Store) RoomMuted(ctx context.Context, roomID, memberID string) (bool, error) {
	var m bool
	err := s.Pool.QueryRow(ctx, `SELECT muted FROM room_members WHERE room_id = $1 AND member_id = $2`, roomID, memberID).Scan(&m)
	return m, notFound(err)
}
