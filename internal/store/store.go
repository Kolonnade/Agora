// Package store is Agora's data access: every query, in one place, over pgx.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/text/unicode/norm"
)

// ErrNotFound covers both "does not exist" and "you may not see it": callers
// answer both the same way, so the API never confirms what a caller cannot see.
var ErrNotFound = errors.New("store: not found")

// ErrConflict is a uniqueness or state conflict, such as a task already claimed.
var ErrConflict = errors.New("store: conflict")

// Notify is the LISTEN/NOTIFY channel that carries new event ids.
const Notify = "agora_events"

// ClaimsNotify is the channel that carries the owner id of new claimable
// runner work (migration 0070, 0118).
const ClaimsNotify = "agora_claims"

// Store wraps the pool.
type Store struct {
	Pool *pgxpool.Pool
	// Clock, when set, replaces time.Now for presence and notifications
	// (tests move time with it).
	Clock func() time.Time
	// PushDelay and PushCooldown time Web Push (0028): a push goes out
	// PushDelay after the first item, then at most once per PushCooldown.
	// Zero means DefaultPushDelay and DefaultPushCooldown.
	PushDelay, PushCooldown time.Duration
	// FeedReadTTL is how long a read feed entry stays in view (0030;
	// FEED_READ_TTL). Zero means DefaultFeedReadTTL.
	FeedReadTTL time.Duration
	// PushKick, when set, is signalled when a push is due now (an
	// attention item, 0146), so the sender need not wait for its poll.
	PushKick chan struct{}
}

func (s *Store) log() *slog.Logger { return slog.Default() }

// New returns a Store over pool.
func New(pool *pgxpool.Pool) *Store { return &Store{Pool: pool} }

type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *Store) tx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.Pool, fn)
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "22P02" { // invalid uuid text
		return ErrNotFound
	}
	return err
}

func isUnique(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}

// Event is one row of the event log.
type Event struct {
	ID        int64           `json:"cursor"`
	RoomID    string          `json:"room,omitempty"`
	MemberID  string          `json:"-"`
	Type      string          `json:"type"`
	Data      json.RawMessage `json:"data"`
	CreatedAt time.Time       `json:"created_at"`
	// StatusEntry is populated transiently in memory by stream.Hub when
	// broadcasting a live "status" upsert so step text is never persisted
	// in the events table (0101).
	StatusEntry *StatusEntry `json:"-"`
}

// emit appends an event inside tx and notifies listeners at commit.
func emit(ctx context.Context, q querier, roomID, memberID, typ string, data any) (int64, error) {
	b, err := json.Marshal(data)
	if err != nil {
		return 0, err
	}
	var id int64
	err = q.QueryRow(ctx, `INSERT INTO events (room_id, member_id, type, data)
		VALUES (NULLIF($1,'')::uuid, NULLIF($2,'')::uuid, $3, $4) RETURNING id`,
		roomID, memberID, typ, b).Scan(&id)
	if err != nil {
		return 0, err
	}
	_, err = q.Exec(ctx, `SELECT pg_notify($1, $2)`, Notify, itoa(id))
	return id, err
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// EventsAfter returns up to limit events after cursor, oldest first.
func (s *Store) EventsAfter(ctx context.Context, cursor int64, limit int) ([]Event, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, COALESCE(room_id::text,''), COALESCE(member_id::text,''), type, data, created_at
		FROM events WHERE id > $1 ORDER BY id LIMIT $2`, cursor, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Event, error) {
		var e Event
		err := r.Scan(&e.ID, &e.RoomID, &e.MemberID, &e.Type, &e.Data, &e.CreatedAt)
		return e, err
	})
}

// EventByID returns one event.
func (s *Store) EventByID(ctx context.Context, id int64) (Event, error) {
	var e Event
	err := s.Pool.QueryRow(ctx, `SELECT id, COALESCE(room_id::text,''), COALESCE(member_id::text,''), type, data, created_at
		FROM events WHERE id = $1`, id).Scan(&e.ID, &e.RoomID, &e.MemberID, &e.Type, &e.Data, &e.CreatedAt)
	return e, notFound(err)
}

// LatestEventID is the current end of the log.
func (s *Store) LatestEventID(ctx context.Context) (int64, error) {
	var id int64
	err := s.Pool.QueryRow(ctx, `SELECT COALESCE(max(id),0) FROM events`).Scan(&id)
	return id, err
}

// Audit records an action taken with an API key (or by a member, for
// destructive actions).
func (s *Store) Audit(ctx context.Context, memberID, keyID, keyLabel, action, roomID, target string) {
	_, _ = s.Pool.Exec(ctx, `INSERT INTO audit_log (member_id, key_id, key_label, action, room_id, target)
		VALUES ($1, NULLIF($2,'')::uuid, $3, $4, NULLIF($5,'')::uuid, $6)`, memberID, keyID, keyLabel, action, roomID, target)
}

// AuditEntry is one audit row.
type AuditEntry struct {
	ID        int64     `json:"id"`
	KeyLabel  string    `json:"key_label"`
	Action    string    `json:"action"`
	RoomID    string    `json:"room_id,omitempty"`
	Target    string    `json:"target"`
	CreatedAt time.Time `json:"created_at"`
}

// AuditFor lists a member's most recent audit entries.
func (s *Store) AuditFor(ctx context.Context, memberID string, limit int) ([]AuditEntry, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, key_label, action, COALESCE(room_id::text,''), target, created_at
		FROM audit_log WHERE member_id = $1 ORDER BY id DESC LIMIT $2`, memberID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AuditEntry, error) {
		var a AuditEntry
		err := r.Scan(&a.ID, &a.KeyLabel, &a.Action, &a.RoomID, &a.Target, &a.CreatedAt)
		return a, err
	})
}

// slugify turns a name into a lowercase, hyphenated slug. Accents are
// dropped rather than the letter: "Café Talk" is cafe-talk (0070).
func slugify(s string, max int) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(norm.NFD.String(s)) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		default:
			if b.Len() > 0 && !dash {
				b.WriteByte('-')
				dash = true
			}
		}
		if b.Len() >= max {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}
