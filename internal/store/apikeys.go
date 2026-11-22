package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Kolonnade/Agora/internal/authz"
)

// APIKey is a key's record. The secret itself is never stored.
type APIKey struct {
	ID            string     `json:"id"`
	MemberID      string     `json:"-"`
	Label         string     `json:"label"`
	Hint          string     `json:"hint"`
	Scopes        []string   `json:"scopes"`
	RoomIDs       []string   `json:"room_ids"`
	MentionPolicy string     `json:"mention_policy"`
	ExpiresAt     *time.Time `json:"expires_at"`
	LastUsedAt    *time.Time `json:"last_used_at"`
	RevokedAt     *time.Time `json:"revoked_at"`
	CreatedAt     time.Time  `json:"created_at"`
}

const keyCols = `id, member_id, label, hint, scopes, room_ids::text[], mention_policy, expires_at, last_used_at, revoked_at, created_at`

func scanKey(r pgx.Row) (APIKey, error) {
	var k APIKey
	err := r.Scan(&k.ID, &k.MemberID, &k.Label, &k.Hint, &k.Scopes, &k.RoomIDs, &k.MentionPolicy, &k.ExpiresAt, &k.LastUsedAt, &k.RevokedAt, &k.CreatedAt)
	return k, notFound(err)
}

// NewKey is what a member chose when creating a key.
type NewKey struct {
	MemberID      string
	Label         string
	Hash          []byte
	Hint          string
	Scopes        []string
	RoomIDs       []string // nil for every room
	MentionPolicy string
	ExpiresAt     *time.Time
}

// CreateKey stores a key. A label already used by a live key of the same
// member is ErrConflict.
func (s *Store) CreateKey(ctx context.Context, n NewKey) (APIKey, error) {
	if n.MentionPolicy == "" {
		n.MentionPolicy = "owner"
	}
	var rooms any
	if n.RoomIDs != nil {
		rooms = n.RoomIDs
	}
	// A revoked key's label may be reused: free it first.
	_, _ = s.Pool.Exec(ctx, `UPDATE api_keys SET label = label || '~' || left(id::text, 8)
		WHERE member_id = $1 AND label = $2 AND revoked_at IS NOT NULL`, n.MemberID, n.Label)
	k, err := scanKey(s.Pool.QueryRow(ctx, `INSERT INTO api_keys (member_id, label, secret_hash, hint, scopes, room_ids, mention_policy, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6::uuid[], $7, $8) RETURNING `+keyCols,
		n.MemberID, n.Label, n.Hash, n.Hint, n.Scopes, rooms, n.MentionPolicy, n.ExpiresAt))
	if isUnique(err) {
		return APIKey{}, ErrConflict
	}
	return k, err
}

// ListKeys lists a member's keys, live ones first.
func (s *Store) ListKeys(ctx context.Context, memberID string) ([]APIKey, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+keyCols+` FROM api_keys WHERE member_id = $1
		ORDER BY revoked_at IS NOT NULL, created_at DESC`, memberID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (APIKey, error) { return scanKey(r) })
}

// RevokeKey revokes one of the member's keys.
func (s *Store) RevokeKey(ctx context.Context, memberID, keyID string) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE api_keys SET revoked_at = COALESCE(revoked_at, now())
		WHERE id = $1 AND member_id = $2`, keyID, memberID)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// KeyByLabel finds a live key by its member's handle and label, for mentions.
func (s *Store) KeyByLabel(ctx context.Context, handle, label string) (APIKey, error) {
	return scanKey(s.Pool.QueryRow(ctx, `SELECT `+prefixCols("k", keyCols)+` FROM api_keys k JOIN members m ON m.id = k.member_id
		WHERE m.handle = agora_current_handle($1) AND k.label = $2 AND k.revoked_at IS NULL AND m.status = 'active'
		  AND (k.expires_at IS NULL OR k.expires_at > now())`, handle, label))
}

// Authenticate resolves a presented key hash to its principal. A revoked or
// expired key, or one whose member is disabled, is ErrNotFound. last_used_at
// is bumped at most once a minute.
func (s *Store) Authenticate(ctx context.Context, hash []byte) (*authz.Principal, error) {
	var (
		p      authz.Principal
		scopes []string
		rooms  []string
		last   *time.Time
	)
	err := s.Pool.QueryRow(ctx, `SELECT k.id, k.label, k.scopes, k.room_ids::text[], k.last_used_at,
			m.id, m.handle, m.name, m.is_admin, COALESCE(m.owner_id::text, '')
		FROM api_keys k JOIN members m ON m.id = k.member_id
		LEFT JOIN members o ON o.id = m.owner_id
		WHERE k.secret_hash = $1 AND k.revoked_at IS NULL AND m.status = 'active'
		  AND (m.owner_id IS NULL OR o.status = 'active')
		  AND (k.expires_at IS NULL OR k.expires_at > now())`, hash).
		Scan(&p.KeyID, &p.KeyLabel, &scopes, &rooms, &last, &p.MemberID, &p.Handle, &p.Name, &p.IsAdmin, &p.OwnerID)
	if err != nil {
		return nil, notFound(err)
	}
	for _, sc := range scopes {
		p.Scopes = append(p.Scopes, authz.Scope(sc))
	}
	p.RoomIDs = rooms
	if last == nil || time.Since(*last) > time.Minute {
		_, _ = s.Pool.Exec(ctx, `UPDATE api_keys SET last_used_at = now() WHERE id = $1`, p.KeyID)
	}
	return &p, nil
}

func prefixCols(alias, cols string) string {
	out := ""
	start := 0
	for i := 0; i <= len(cols); i++ {
		if i == len(cols) || cols[i] == ',' {
			c := cols[start:i]
			for len(c) > 0 && c[0] == ' ' {
				c = c[1:]
			}
			if out != "" {
				out += ", "
			}
			out += alias + "." + c
			start = i + 1
		}
	}
	return out
}
