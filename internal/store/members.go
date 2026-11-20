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

var memberCols = memberColsFor("")

func scanMember(r pgx.Row) (Member, error) {
	var m Member
	err := r.Scan(&m.ID, &m.Subject, &m.Email, &m.Name, &m.Avatar, &m.Handle, &m.Status, &m.IsAdmin, &m.CreatedAt, &m.Kind, &m.OwnerID)
	return m, notFound(err)
}

// UpsertMember records a person at sign-in, creating them with a fresh handle
// the first time. The first member ever recorded is the instance admin.
func (s *Store) UpsertMember(ctx context.Context, subject, email, name, avatar string) (Member, error) {
	m, err := scanMember(s.Pool.QueryRow(ctx, `UPDATE members SET email = $2, name = $3, avatar = $4, updated_at = now()
		WHERE subject = $1 RETURNING `+memberCols, subject, email, name, avatar))
	if err == nil {
		return m, nil
	}
	if err != ErrNotFound {
		return Member{}, err
	}
	base := handleFrom(email, name)
	for i := 0; i < 50; i++ {
		h := base
		if i > 0 {
			h = fmt.Sprintf("%s%d", base, i+1)
		}
		m, err = scanMember(s.Pool.QueryRow(ctx, `INSERT INTO members (subject, email, name, avatar, handle, is_admin)
			VALUES ($1, $2, $3, $4, $5, NOT EXISTS (SELECT 1 FROM members))
			ON CONFLICT (subject) DO UPDATE SET email = EXCLUDED.email
			RETURNING `+memberCols, subject, email, name, avatar, h))
		if err == nil {
			return m, nil
		}
		if !isUnique(err) {
			return Member{}, err
		}
	}
	return Member{}, fmt.Errorf("store: no free handle for %q", base)
}

func handleFrom(email, name string) string {
	src := email
	if i := strings.IndexByte(src, '@'); i > 0 {
		src = src[:i]
	}
	if src == "" {
		src = name
	}
	h := slugify(src, 24)
	if h == "" {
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
func (s *Store) MemberByHandleOrEmail(ctx context.Context, q string) (Member, error) {
	q = strings.TrimPrefix(strings.TrimSpace(strings.ToLower(q)), "@")
	return scanMember(s.Pool.QueryRow(ctx, `SELECT `+memberCols+` FROM members
		WHERE status = 'active' AND (handle = $1 OR lower(email) = $1)`, q))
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

// UpdateProfile applies a profile change pushed by Portiko.
func (s *Store) UpdateProfile(ctx context.Context, subject, name, avatar string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE members SET name = $2, avatar = $3, updated_at = now() WHERE subject = $1`, subject, name, avatar)
	return err
}

// SetHandle changes a member's handle.
func (s *Store) SetHandle(ctx context.Context, id, handle string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE members SET handle = $2, updated_at = now() WHERE id = $1`, id, handle)
	if isUnique(err) {
		return ErrConflict
	}
	return err
}
