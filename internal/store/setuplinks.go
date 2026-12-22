package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// The kinds of link `agora setup-link` makes.
const (
	SetupFirst   = "setup"   // creates the first account
	SetupRecover = "recover" // adds a way to sign in to a member's account
)

// ErrHasMembers refuses a link for the first account on an Agora that has one.
var ErrHasMembers = errors.New("this Agora already has an account")

// SetupLink is a live link. Member is set for SetupRecover only.
type SetupLink struct {
	ID, Kind string
	Member   Member
}

const noPeople = `NOT EXISTS (SELECT 1 FROM members WHERE kind = 'person')`

// CreateSetupLink stores a link by the hash of its code: for the first
// account, or, with a memberID, to recover that member's. It replaces earlier
// links for the same thing, and with them any approval they gave.
func (s *Store) CreateSetupLink(ctx context.Context, memberID string, hash []byte, ttl time.Duration) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		kind, member := SetupFirst, any(nil)
		if memberID != "" {
			kind, member = SetupRecover, memberID
		} else {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT `+noPeople).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return ErrHasMembers
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM setup_links WHERE kind = $1 AND member_id IS NOT DISTINCT FROM $2::uuid`, kind, member); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO setup_links (kind, token_hash, member_id, expires_at)
			VALUES ($1, $2, $3, now() + $4::interval)`, kind, hash, member, ttl.String())
		return err
	})
}

// SetupLinkByHash returns the live link with this code hash. A link for the
// first account is dead once anyone has one.
func (s *Store) SetupLinkByHash(ctx context.Context, hash []byte) (SetupLink, error) {
	var l SetupLink
	var member string
	if err := s.Pool.QueryRow(ctx, `SELECT id, kind, COALESCE(member_id::text, '') FROM setup_links
		WHERE token_hash = $1 AND used_at IS NULL AND expires_at > now() AND (kind = 'recover' OR `+noPeople+`)`, hash).
		Scan(&l.ID, &l.Kind, &member); err != nil {
		return l, notFound(err)
	}
	if l.Kind == SetupRecover {
		m, err := s.MemberByID(ctx, member)
		if err != nil {
			return l, err
		}
		if m.Status != "active" {
			return l, ErrNotFound
		}
		l.Member = m
	}
	return l, nil
}

// ApproveSetup records that email may create the first account through a link.
func (s *Store) ApproveSetup(ctx context.Context, email, linkID string, ttl time.Duration) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO signup_approvals (email, setup_link_id, expires_at)
		VALUES ($1, $2, now() + $3::interval)`, NormalizeEmail(email), linkID, ttl.String())
	return err
}

// UseRecoveryLinks ends a member's recovery links, once they have signed in.
func (s *Store) UseRecoveryLinks(ctx context.Context, memberID string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE setup_links SET used_at = now() WHERE member_id = $1 AND used_at IS NULL`, memberID)
	return err
}
