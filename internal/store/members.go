package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Member is a person.
type Member struct {
	ID        string    `json:"id"`
	Subject   string    `json:"-"`
	Email     string    `json:"email,omitempty"`
	Name      string    `json:"name"`
	Avatar    string    `json:"avatar,omitempty"`
	Handle    string    `json:"handle"`
	Status    string    `json:"status"`
	IsAdmin   bool      `json:"is_admin,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	Kind      string    `json:"kind"`               // person or agent
	OwnerID   string    `json:"owner_id,omitempty"` // set for agents
	// Onboarded: the person finished the Welcome step (chose their name
	// and handle). Always true for agents. Only memberCols reads it.
	Onboarded bool `json:"-"`
}

// avatarExpr is a member's avatar URL: an uploaded image wins over the
// profile picture Portiko reports.
func avatarExpr(alias string) string {
	a := ""
	if alias != "" {
		a = alias + "."
	}
	return `CASE WHEN ` + a + `avatar_image IS NOT NULL THEN '/api/v1/members/' || ` + a + `id || '/avatar?v=' || ` + a + `avatar_version ELSE ` + a + `avatar END`
}

func memberColsFor(alias string) string {
	a := ""
	if alias != "" {
		a = alias + "."
	}
	return a + `id, COALESCE(` + a + `subject, ''), ` + a + `email, ` + a + `name, ` + avatarExpr(alias) + `, ` + a + `handle, ` + a + `status, ` +
		a + `is_admin, ` + a + `created_at, ` + a + `kind, COALESCE(` + a + `owner_id::text, '')`
}

var memberCols = memberColsFor("") + `, (onboarded_at IS NOT NULL OR kind <> 'person')`

func scanMember(r pgx.Row) (Member, error) {
	var m Member
	err := r.Scan(&m.ID, &m.Subject, &m.Email, &m.Name, &m.Avatar, &m.Handle, &m.Status, &m.IsAdmin, &m.CreatedAt, &m.Kind, &m.OwnerID, &m.Onboarded)
	return m, notFound(err)
}

// UpsertMember records a person at sign-in, creating them with a suggested
// handle the first time. The first member ever recorded is the instance
// admin. Email and avatar follow the sign-in provider every time; the name
// does only until the person finishes the Welcome step (0046), after which
// it is theirs to change.
func (s *Store) UpsertMember(ctx context.Context, subject, email, name, avatar string) (Member, error) {
	m, err := scanMember(s.Pool.QueryRow(ctx, `UPDATE members SET email = $2, avatar = $4, updated_at = now(),
		name = CASE WHEN onboarded_at IS NULL THEN $3 ELSE name END
		WHERE subject = $1 RETURNING `+memberCols, subject, email, name, avatar))
	if err == nil {
		return m, nil
	}
	if err != ErrNotFound {
		return Member{}, err
	}
	base := handleFrom(email, name)
	start := 0
	if HandleReserved(base) {
		start = 1
	}
	for i := start; i < 50; i++ {
		h := base
		if i > 0 {
			suffix := fmt.Sprintf("%d", i+1)
			h = strings.TrimRight(base[:min(len(base), 24-len(suffix))], "-_") + suffix
		}
		// A handle someone gave up in the last 30 days is still theirs.
		m, err = scanMember(s.Pool.QueryRow(ctx, `INSERT INTO members (subject, email, name, avatar, handle, is_admin)
			SELECT $1, $2, $3, $4, $5, NOT EXISTS (SELECT 1 FROM members)
			WHERE NOT EXISTS (SELECT 1 FROM member_handle_history WHERE old_handle = $5 AND changed_at > now() - interval '30 days')
			ON CONFLICT (subject) DO UPDATE SET email = EXCLUDED.email
			RETURNING `+memberCols, subject, email, name, avatar, h))
		if err == nil {
			return m, nil
		}
		if !isUnique(err) && err != ErrNotFound {
			return Member{}, err
		}
	}
	return Member{}, fmt.Errorf("store: no free handle for %q", base)
}

// handleFrom suggests a handle from the part of the email before the @ (or
// the name), following the rules for people's handles: it starts with a
// letter and has at least two characters.
func handleFrom(email, name string) string {
	src := email
	if i := strings.IndexByte(src, '@'); i > 0 {
		src = src[:i]
	}
	if src == "" {
		src = name
	}
	h := strings.TrimLeft(slugify(src, 24), "0123456789-")
	if len(h) < 2 {
		h = "member"
	}
	return h
}

// MemberByID returns a member.
func (s *Store) MemberByID(ctx context.Context, id string) (Member, error) {
	return scanMember(s.Pool.QueryRow(ctx, `SELECT `+memberCols+` FROM members WHERE id = $1`, id))
}

// MemberBySubject returns a member by Portiko subject.
func (s *Store) MemberBySubject(ctx context.Context, sub string) (Member, error) {
	return scanMember(s.Pool.QueryRow(ctx, `SELECT `+memberCols+` FROM members WHERE subject = $1`, sub))
}

// MemberByHandleOrEmail finds an active member by handle or email address.
// A handle its person gave up in the last 30 days still finds them (0046).
func (s *Store) MemberByHandleOrEmail(ctx context.Context, q string) (Member, error) {
	q = strings.TrimPrefix(strings.TrimSpace(strings.ToLower(q)), "@")
	return scanMember(s.Pool.QueryRow(ctx, `SELECT `+memberCols+` FROM members
		WHERE status = 'active' AND (handle = agora_current_handle($1) OR lower(email) = $1)`, q))
}

// ListMembers lists every member, for the admin page.
func (s *Store) ListMembers(ctx context.Context) ([]Member, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+memberCols+` FROM members ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Member, error) { return scanMember(r) })
}

// SetMemberStatus enables or disables a member. Disabling cuts off every API
// key at its next request, because key lookups join on status.
func (s *Store) SetMemberStatus(ctx context.Context, id, status string) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE members SET status = $2, updated_at = now() WHERE id = $1`, id, status)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateProfile applies a profile change pushed by Portiko. As at sign-in,
// the name follows the provider only until the person is onboarded.
func (s *Store) UpdateProfile(ctx context.Context, subject, name, avatar string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE members SET avatar = $3, updated_at = now(),
		name = CASE WHEN onboarded_at IS NULL THEN $2 ELSE name END WHERE subject = $1`, subject, name, avatar)
	return err
}
