package store

// The evening email digest (issue 0029, docs/notifications.md#evening-email):
// who is due one, and claiming it. internal/digest renders and sends it.

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Kolonnade/Agora/internal/mail"
)

// DigestItem is one message in an evening email.
type DigestItem struct {
	MessageID string
	ThreadID  string
	RoomSlug  string
	RoomName  string
	Sender    string // display name, or the handle
	Via       string // the key label it was posted with, if any
	Body      string
	CreatedAt time.Time
}

// DigestBatch is one evening email to send.
type DigestBatch struct {
	MemberID     string
	Email        string
	Name         string
	Timezone     string // IANA name; "" means UTC
	Location     *time.Location
	LocalDate    string // the person's date the digest is for, 2006-01-02
	HidePreviews bool
	Items        []DigestItem // oldest first; every one is now emailed
}

// DigestLocation is the zone a person's digest uses: their IANA time zone,
// or UTC when none is recorded (or it no longer loads).
func DigestLocation(tz string) *time.Location {
	if tz != "" && tz != "Local" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.UTC
}

// DigestDue reports whether a person's evening email is due at now: their
// local time (worked out from the IANA zone now, so DST is handled) has
// reached hour, and no digest went out on this local date yet. It returns
// that local date.
func DigestDue(now time.Time, tz string, hour int, last *time.Time) (string, bool) {
	local := now.In(DigestLocation(tz))
	today := local.Format(time.DateOnly)
	if local.Hour() < hour {
		return today, false
	}
	if last != nil && last.Format(time.DateOnly) >= today {
		return today, false
	}
	return today, true
}

// digestItemsWhere picks the items an evening email carries: uncleared, not
// emailed, in a room that isn't pending deletion (0032) and that the person
// still belongs to.
const digestItemsWhere = `i.cleared_at IS NULL AND i.emailed_at IS NULL
	AND EXISTS (SELECT 1 FROM rooms r WHERE r.id = i.room_id AND r.status = 'active')
	AND EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = i.room_id AND rm.member_id = i.member_id)`

// DigestCandidates lists the people whose evening email is due at the
// store's now: email on, a person (never an agent) with an address, not
// Active, with items to send. ClaimDigest checks everything again under a
// lock. People with items but no settings row get one with the defaults
// first, so there is a row to lock and to record the date on.
func (s *Store) DigestCandidates(ctx context.Context) ([]string, error) {
	now := s.now()
	if _, err := s.Pool.Exec(ctx, `INSERT INTO member_notification_state (member_id)
		SELECT DISTINCT i.member_id FROM notification_items i
		WHERE i.cleared_at IS NULL AND i.emailed_at IS NULL
		  AND NOT EXISTS (SELECT 1 FROM member_notification_state n WHERE n.member_id = i.member_id)
		ON CONFLICT (member_id) DO NOTHING`); err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT n.member_id::text, n.timezone, n.email_hour, n.last_digest_local_date
		FROM member_notification_state n
		JOIN members m ON m.id = n.member_id AND m.kind = 'person' AND m.status = 'active' AND m.email <> ''
		WHERE n.email_enabled
		  AND EXISTS (SELECT 1 FROM notification_items i WHERE i.member_id = n.member_id AND `+digestItemsWhere+`)
		  AND NOT EXISTS (SELECT 1 FROM presence p WHERE p.member_id = n.member_id AND p.visible AND p.last_seen > $1)
		ORDER BY n.member_id`, now.Add(-PresenceTTL))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, tz string
		var hour int
		var last *time.Time
		if err := rows.Scan(&id, &tz, &hour, &last); err != nil {
			return nil, err
		}
		if _, due := DigestDue(now, tz, hour, last); due {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

// ErrDigestSkipped: ClaimDigest found nothing to send (not due, Active,
// nothing left, or another process holds the person).
var ErrDigestSkipped = errors.New("store: no digest to send")

// ClaimDigest sends one person's evening email if it is still due. Under
// the person's settings row, locked with FOR UPDATE SKIP LOCKED so several
// server processes never take the same person, it checks every rule again,
// marks the items emailed and records today's local date, then calls send.
// The transaction commits only if send succeeds: a failed send leaves
// everything as it was, to be tried again on the next run (still at most one
// digest per local day). It returns ErrDigestSkipped when there is nothing
// to send.
func (s *Store) ClaimDigest(ctx context.Context, memberID string, send func(DigestBatch) error) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		now := s.now()
		var (
			b       = DigestBatch{MemberID: memberID}
			hour    int
			last    *time.Time
			enabled bool
			kind    string
			status  string
			handle  string
		)
		err := tx.QueryRow(ctx, `SELECT n.timezone, n.email_hour, n.last_digest_local_date, n.email_enabled, n.hide_previews,
				m.email, m.name, m.handle, m.kind, m.status
			FROM member_notification_state n JOIN members m ON m.id = n.member_id
			WHERE n.member_id = $1 FOR UPDATE OF n SKIP LOCKED`, memberID).
			Scan(&b.Timezone, &hour, &last, &enabled, &b.HidePreviews, &b.Email, &b.Name, &handle, &kind, &status)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrDigestSkipped // gone, or another process has it
		}
		if err != nil {
			return err
		}
		if b.Name == "" {
			b.Name = handle
		}
		// Never an agent, never an address that can't be mailed safely.
		if !enabled || kind != "person" || status != "active" || !mail.ValidAddress(b.Email) {
			return ErrDigestSkipped
		}
		var due bool
		if b.LocalDate, due = DigestDue(now, b.Timezone, hour, last); !due {
			return ErrDigestSkipped
		}
		b.Location = DigestLocation(b.Timezone)
		var active bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM presence WHERE member_id = $1 AND visible AND last_seen > $2)`,
			memberID, now.Add(-PresenceTTL)).Scan(&active); err != nil {
			return err
		}
		if active {
			return ErrDigestSkipped // they're back; Clear does the rest
		}
		rows, err := tx.Query(ctx, `WITH sent AS (
				UPDATE notification_items i SET emailed_at = $2
				WHERE i.member_id = $1 AND `+digestItemsWhere+`
				RETURNING i.id, i.message_id, i.created_at)
			SELECT m.id::text, COALESCE(m.thread_id::text, ''), r.slug, r.name,
				COALESCE(NULLIF(a.name, ''), a.handle), m.via_label, m.body, sent.created_at
			FROM sent JOIN messages m ON m.id = sent.message_id
			JOIN rooms r ON r.id = m.room_id
			JOIN members a ON a.id = m.author_id
			ORDER BY sent.created_at, sent.id`, memberID, now)
		if err != nil {
			return err
		}
		b.Items, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (DigestItem, error) {
			var it DigestItem
			err := r.Scan(&it.MessageID, &it.ThreadID, &it.RoomSlug, &it.RoomName, &it.Sender, &it.Via, &it.Body, &it.CreatedAt)
			return it, err
		})
		if err != nil {
			return err
		}
		if len(b.Items) == 0 {
			return ErrDigestSkipped
		}
		if _, err := tx.Exec(ctx, `UPDATE member_notification_state SET last_digest_local_date = $2::date WHERE member_id = $1`,
			memberID, b.LocalDate); err != nil {
			return err
		}
		return send(b)
	})
}

// LastDigestDate is the local date of a person's last evening email, or ""
// (tests and diagnostics).
func (s *Store) LastDigestDate(ctx context.Context, memberID string) (string, error) {
	var d *time.Time
	err := s.Pool.QueryRow(ctx, `SELECT last_digest_local_date FROM member_notification_state WHERE member_id = $1`, memberID).Scan(&d)
	if errors.Is(err, pgx.ErrNoRows) || d == nil {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return d.Format(time.DateOnly), nil
}

// SetEmailDigest turns a person's evening email on or off (the one-click
// unsubscribe link). Agents have no settings: ErrNotFound.
func (s *Store) SetEmailDigest(ctx context.Context, memberID string, on bool) error {
	tag, err := s.Pool.Exec(ctx, `INSERT INTO member_notification_state (member_id, email_enabled)
		SELECT id, $2 FROM members WHERE id = $1 AND kind = 'person'
		ON CONFLICT (member_id) DO UPDATE SET email_enabled = EXCLUDED.email_enabled, updated_at = now()`, memberID, on)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
