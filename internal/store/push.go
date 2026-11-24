package store

// Web Push (issue 0028, docs/notifications.md#web-push): browser
// subscriptions and the durable push schedule. A new notification item
// schedules a push (schedulePush, in the message's transaction); the
// poller claims due rows (ClaimDuePushes) and internal/push sends them.

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Push timing defaults (PUSH_BATCH_DELAY, PUSH_COOLDOWN).
const (
	DefaultPushDelay    = 30 * time.Second
	DefaultPushCooldown = time.Hour
	// MaxPushSubscriptions bounds one person's devices.
	MaxPushSubscriptions = 20
)

func (s *Store) pushDelay() time.Duration {
	if s.PushDelay > 0 {
		return s.PushDelay
	}
	return DefaultPushDelay
}

func (s *Store) pushCooldown() time.Duration {
	if s.PushCooldown > 0 {
		return s.PushCooldown
	}
	return DefaultPushCooldown
}

// schedulePush runs for the people who just got a notification item. A push
// already due stays as it is (it will carry the new item). Otherwise it is
// due after the batch delay, or when the cooldown since the last push ends.
// Only people with push on and at least one subscription are scheduled.
func (s *Store) schedulePush(ctx context.Context, tx pgx.Tx, memberIDs []string) error {
	if len(memberIDs) == 0 {
		return nil
	}
	now := s.now()
	_, err := tx.Exec(ctx, `
		INSERT INTO member_notification_state (member_id, push_due_at)
		SELECT m, $2::timestamptz + $3::float8 * interval '1 second' FROM unnest($1::uuid[]) AS m
		WHERE EXISTS (SELECT 1 FROM push_subscriptions ps WHERE ps.member_id = m)
		ON CONFLICT (member_id) DO UPDATE SET push_due_at = CASE
			WHEN member_notification_state.last_push_at IS NULL
			  OR member_notification_state.last_push_at <= $2::timestamptz - $4::float8 * interval '1 second'
			THEN $2::timestamptz + $3::float8 * interval '1 second'
			ELSE member_notification_state.last_push_at + $4::float8 * interval '1 second' END
		WHERE member_notification_state.push_due_at IS NULL AND member_notification_state.push_enabled`,
		memberIDs, now, s.pushDelay().Seconds(), s.pushCooldown().Seconds())
	return err
}

// PushSchedule is a person's push scheduling state.
type PushSchedule struct {
	DueAt      *time.Time
	LastPushAt *time.Time
}

// PushScheduleFor reads it (tests and diagnostics).
func (s *Store) PushScheduleFor(ctx context.Context, memberID string) (PushSchedule, error) {
	var p PushSchedule
	err := s.Pool.QueryRow(ctx, `SELECT push_due_at, last_push_at FROM member_notification_state WHERE member_id = $1`, memberID).
		Scan(&p.DueAt, &p.LastPushAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, nil
	}
	return p, err
}

// PushSubscription is one browser that turned notifications on.
type PushSubscription struct {
	ID            int64      `json:"id"`
	MemberID      string     `json:"-"`
	Endpoint      string     `json:"endpoint"`
	P256dh        string     `json:"-"`
	Auth          string     `json:"-"`
	UserAgent     string     `json:"user_agent"`
	Device        string     `json:"device"`
	CreatedAt     time.Time  `json:"created_at"`
	LastSuccessAt *time.Time `json:"last_success_at,omitempty"`
}

// Apple reports whether the subscription is Safari's (Apple's push
// service), which shows a notification for every push and so must never be
// sent a silent "clear" push.
func (p PushSubscription) Apple() bool {
	return strings.Contains(hostOfURL(p.Endpoint), "push.apple.com")
}

func hostOfURL(u string) string {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	if i := strings.IndexAny(u, "/?#"); i >= 0 {
		u = u[:i]
	}
	return strings.ToLower(u)
}

// ErrTooMany: a person has as many push subscriptions as allowed.
var ErrTooMany = errors.New("store: too many push subscriptions")

// AddPushSubscription stores a browser's subscription for a person. The same
// endpoint again (the browser re-subscribing, or another person signing in
// on it) replaces the old row: a browser has one subscription per site.
func (s *Store) AddPushSubscription(ctx context.Context, memberID string, p PushSubscription) (PushSubscription, error) {
	ua := p.UserAgent
	if len(ua) > 512 {
		ua = ua[:512]
		for !utf8.ValidString(ua) {
			ua = ua[:len(ua)-1]
		}
	}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM push_subscriptions WHERE member_id = $1 AND endpoint <> $2`, memberID, p.Endpoint).Scan(&n); err != nil {
			return err
		}
		if n >= MaxPushSubscriptions {
			return ErrTooMany
		}
		return tx.QueryRow(ctx, `INSERT INTO push_subscriptions (member_id, endpoint, p256dh, auth, user_agent, created_at)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (endpoint) DO UPDATE SET member_id = EXCLUDED.member_id, p256dh = EXCLUDED.p256dh, auth = EXCLUDED.auth,
				user_agent = EXCLUDED.user_agent, created_at = EXCLUDED.created_at, last_success_at = NULL
			RETURNING id, created_at`, memberID, p.Endpoint, p.P256dh, p.Auth, ua, s.now()).Scan(&p.ID, &p.CreatedAt)
	})
	p.MemberID, p.UserAgent, p.Device = memberID, ua, DeviceName(ua)
	return p, err
}

// PushSubscriptions lists a person's subscriptions, newest first.
func (s *Store) PushSubscriptions(ctx context.Context, memberID string) ([]PushSubscription, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, member_id::text, endpoint, p256dh, auth, user_agent, created_at, last_success_at
		FROM push_subscriptions WHERE member_id = $1 ORDER BY created_at DESC, id DESC`, memberID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanPushSub)
}

func scanPushSub(r pgx.CollectableRow) (PushSubscription, error) {
	var p PushSubscription
	err := r.Scan(&p.ID, &p.MemberID, &p.Endpoint, &p.P256dh, &p.Auth, &p.UserAgent, &p.CreatedAt, &p.LastSuccessAt)
	p.Device = DeviceName(p.UserAgent)
	return p, err
}

// RemovePushSubscription deletes one of a person's subscriptions by id.
func (s *Store) RemovePushSubscription(ctx context.Context, memberID string, id int64) error {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM push_subscriptions WHERE id = $1 AND member_id = $2`, id, memberID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RemovePushEndpoint deletes a person's subscription by its endpoint (the
// browser turning notifications off).
func (s *Store) RemovePushEndpoint(ctx context.Context, memberID, endpoint string) error {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM push_subscriptions WHERE endpoint = $1 AND member_id = $2`, endpoint, memberID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DropPushEndpoint deletes a subscription the push service says is gone
// (404 or 410).
func (s *Store) DropPushEndpoint(ctx context.Context, endpoint string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM push_subscriptions WHERE endpoint = $1`, endpoint)
	return err
}

// PushDelivered records a push the service accepted.
func (s *Store) PushDelivered(ctx context.Context, endpoint string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE push_subscriptions SET last_success_at = $2 WHERE endpoint = $1`, endpoint, s.now())
	return err
}

// PushMessage is one message a push is about.
type PushMessage struct {
	ID       string
	ThreadID string
	RoomSlug string
	RoomName string
	Sender   string // display name, or the handle
	Body     string
}

// PushBatch is one push to send: a person, what it's about and where to.
type PushBatch struct {
	MemberID      string
	HidePreviews  bool
	Messages      []PushMessage // oldest first
	Subscriptions []PushSubscription
}

// ClaimDuePushes takes up to limit people whose push is due, with FOR UPDATE
// SKIP LOCKED so several server processes never take the same one. For each
// it clears push_due_at, and unless the person is Active (they're back, and
// Clear has done or will do the rest) marks their uncleared, unpushed items
// pushed and sets last_push_at. It returns the pushes to send; the caller
// sends them after the commit. A message that arrives meanwhile isn't in
// this batch and schedules the next one.
func (s *Store) ClaimDuePushes(ctx context.Context, limit int) ([]PushBatch, error) {
	var out []PushBatch
	err := s.tx(ctx, func(tx pgx.Tx) error {
		now := s.now()
		rows, err := tx.Query(ctx, `SELECT member_id::text, push_enabled, hide_previews FROM member_notification_state
			WHERE push_due_at <= $1 ORDER BY push_due_at LIMIT $2 FOR UPDATE SKIP LOCKED`, now, limit)
		if err != nil {
			return err
		}
		type due struct {
			id         string
			on, hidden bool
		}
		var dues []due
		for rows.Next() {
			var d due
			if err := rows.Scan(&d.id, &d.on, &d.hidden); err != nil {
				rows.Close()
				return err
			}
			dues = append(dues, d)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, d := range dues {
			if _, err := tx.Exec(ctx, `UPDATE member_notification_state SET push_due_at = NULL WHERE member_id = $1`, d.id); err != nil {
				return err
			}
			if !d.on {
				continue
			}
			var active bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM presence WHERE member_id = $1 AND visible AND last_seen > $2)`,
				d.id, now.Add(-PresenceTTL)).Scan(&active); err != nil {
				return err
			}
			if active {
				continue
			}
			subRows, err := tx.Query(ctx, `SELECT id, member_id::text, endpoint, p256dh, auth, user_agent, created_at, last_success_at
				FROM push_subscriptions WHERE member_id = $1 ORDER BY id`, d.id)
			if err != nil {
				return err
			}
			subs, err := pgx.CollectRows(subRows, scanPushSub)
			if err != nil {
				return err
			}
			if len(subs) == 0 {
				continue
			}
			// Items of a room pending deletion (0032) stay unpushed while
			// it is hidden.
			msgRows, err := tx.Query(ctx, `WITH due AS (
					UPDATE notification_items i SET pushed_at = $2
					FROM rooms r
					WHERE i.member_id = $1 AND i.cleared_at IS NULL AND i.pushed_at IS NULL
					  AND r.id = i.room_id AND r.status = 'active'
					RETURNING i.id, i.message_id)
				SELECT m.id::text, COALESCE(m.thread_id::text, ''), r.slug, r.name,
					COALESCE(NULLIF(a.name, ''), a.handle), m.body
				FROM due JOIN messages m ON m.id = due.message_id
				JOIN rooms r ON r.id = m.room_id
				JOIN members a ON a.id = m.author_id
				ORDER BY due.id`, d.id, now)
			if err != nil {
				return err
			}
			msgs, err := pgx.CollectRows(msgRows, func(r pgx.CollectableRow) (PushMessage, error) {
				var m PushMessage
				err := r.Scan(&m.ID, &m.ThreadID, &m.RoomSlug, &m.RoomName, &m.Sender, &m.Body)
				return m, err
			})
			if err != nil {
				return err
			}
			if len(msgs) == 0 {
				continue // nothing new since the last push: no push
			}
			if _, err := tx.Exec(ctx, `UPDATE member_notification_state SET last_push_at = $2 WHERE member_id = $1`, d.id, now); err != nil {
				return err
			}
			out = append(out, PushBatch{MemberID: d.id, HidePreviews: d.hidden, Messages: msgs, Subscriptions: subs})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// DeviceName names a browser from its User-Agent for the settings page:
// "Chrome on Mac", "Safari on iPhone". Unknown parts read "Browser" and
// "Unknown device".
func DeviceName(ua string) string {
	browser := "Browser"
	switch {
	case strings.Contains(ua, "Edg/") || strings.Contains(ua, "EdgA/") || strings.Contains(ua, "EdgiOS/"):
		browser = "Edge"
	case strings.Contains(ua, "Firefox/") || strings.Contains(ua, "FxiOS/"):
		browser = "Firefox"
	case strings.Contains(ua, "OPR/"):
		browser = "Opera"
	case strings.Contains(ua, "SamsungBrowser/"):
		browser = "Samsung Internet"
	case strings.Contains(ua, "Chrome/") || strings.Contains(ua, "CriOS/") || strings.Contains(ua, "Chromium/"):
		browser = "Chrome"
	case strings.Contains(ua, "Safari/") || strings.Contains(ua, "AppleWebKit/"):
		browser = "Safari"
	}
	device := ""
	switch {
	case strings.Contains(ua, "iPhone"):
		device = "iPhone"
	case strings.Contains(ua, "iPad"):
		device = "iPad"
	case strings.Contains(ua, "Android"):
		device = "Android"
	case strings.Contains(ua, "Macintosh") || strings.Contains(ua, "Mac OS X"):
		device = "Mac"
	case strings.Contains(ua, "Windows"):
		device = "Windows"
	case strings.Contains(ua, "CrOS"):
		device = "ChromeOS"
	case strings.Contains(ua, "Linux"):
		device = "Linux"
	}
	if device == "" {
		if browser == "Browser" {
			return "Unknown device"
		}
		return browser
	}
	return browser + " on " + device
}
