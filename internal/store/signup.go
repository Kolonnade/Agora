package store

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// SignupInvite is a link that lets new people create an account
// (docs/invites.md), optionally joining a room.
type SignupInvite struct {
	ID        string     `json:"id"`
	CreatedBy string     `json:"created_by"`
	Creator   string     `json:"creator"`      // the creator's handle
	CreatorN  string     `json:"creator_name"` // and name
	RoomID    string     `json:"room_id,omitempty"`
	Room      string     `json:"room,omitempty"`      // the room's slug
	RoomName  string     `json:"room_name,omitempty"` // and name
	Note      string     `json:"note,omitempty"`
	MaxUses   int        `json:"max_uses"`
	Uses      int        `json:"uses"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// Live reports whether the invite can still be used.
func (i SignupInvite) Live(now time.Time) bool {
	return i.RevokedAt == nil && i.ExpiresAt.After(now) && i.Uses < i.MaxUses
}

// NormalizeEmail is the form approvals are stored and compared in.
func NormalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

const signupInviteCols = `i.id, i.created_by, m.handle, m.name, COALESCE(i.room_id::text, ''), COALESCE(r.slug, ''), COALESCE(r.name, ''),
	i.note, i.max_uses, i.uses, i.expires_at, i.revoked_at, i.created_at`

const signupInviteFrom = ` FROM signup_invites i JOIN members m ON m.id = i.created_by
	LEFT JOIN rooms r ON r.id = i.room_id AND r.status = 'active'`

func scanSignupInvite(r pgx.Row) (SignupInvite, error) {
	var i SignupInvite
	err := r.Scan(&i.ID, &i.CreatedBy, &i.Creator, &i.CreatorN, &i.RoomID, &i.Room, &i.RoomName,
		&i.Note, &i.MaxUses, &i.Uses, &i.ExpiresAt, &i.RevokedAt, &i.CreatedAt)
	if i.Room == "" {
		i.RoomID = "" // a deleted or deleting room
	}
	return i, notFound(err)
}

// CreateSignupInvite stores an invite by the hash of its code. roomID may be
// empty.
func (s *Store) CreateSignupInvite(ctx context.Context, by, roomID string, hash []byte, note string, ttl time.Duration, maxUses int) (SignupInvite, error) {
	var id string
	var room any
	if roomID != "" {
		room = roomID
	}
	if err := s.Pool.QueryRow(ctx, `INSERT INTO signup_invites (token_hash, created_by, room_id, note, max_uses, expires_at)
		VALUES ($1, $2, $3, $4, $5, now() + $6::interval) RETURNING id`, hash, by, room, note, maxUses, ttl.String()).Scan(&id); err != nil {
		return SignupInvite{}, err
	}
	return s.SignupInvite(ctx, id)
}

// SignupInvite returns one invite by id, live or not.
func (s *Store) SignupInvite(ctx context.Context, id string) (SignupInvite, error) {
	return scanSignupInvite(s.Pool.QueryRow(ctx, `SELECT `+signupInviteCols+signupInviteFrom+` WHERE i.id = $1`, id))
}

// SignupInviteByHash returns the live invite with this code hash.
func (s *Store) SignupInviteByHash(ctx context.Context, hash []byte) (SignupInvite, error) {
	return scanSignupInvite(s.Pool.QueryRow(ctx, `SELECT `+signupInviteCols+signupInviteFrom+`
		WHERE i.token_hash = $1 AND i.revoked_at IS NULL AND i.expires_at > now() AND i.uses < i.max_uses AND m.status = 'active'`, hash))
}

// ListSignupInvites lists the invites by, newest first, or every invite when
// by is empty.
func (s *Store) ListSignupInvites(ctx context.Context, by string) ([]SignupInvite, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+signupInviteCols+signupInviteFrom+`
		WHERE $1 = '' OR i.created_by::text = $1 ORDER BY i.created_at DESC LIMIT 500`, by)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SignupInvite, error) { return scanSignupInvite(r) })
}

// LiveSignupInvites counts by's invites that can still be used.
func (s *Store) LiveSignupInvites(ctx context.Context, by string) (int, error) {
	var n int
	err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM signup_invites
		WHERE created_by = $1 AND revoked_at IS NULL AND expires_at > now() AND uses < max_uses`, by).Scan(&n)
	return n, err
}

// RevokeSignupInvite revokes an invite: by's own, or anyone's when admin.
func (s *Store) RevokeSignupInvite(ctx context.Context, id, by string, admin bool) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE signup_invites SET revoked_at = COALESCE(revoked_at, now())
		WHERE id::text = $1 AND (created_by = $2 OR $3)`, id, by, admin)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ApproveSignup records that email may create an account through an invite:
// a sign-up invite (inviteID) or a room invite link (roomInviteID).
func (s *Store) ApproveSignup(ctx context.Context, email, inviteID, roomInviteID string, ttl time.Duration) error {
	var inv, rinv any
	if inviteID != "" {
		inv = inviteID
	}
	if roomInviteID != "" {
		rinv = roomInviteID
	}
	_, err := s.Pool.Exec(ctx, `INSERT INTO signup_approvals (email, invite_id, room_invite_id, expires_at)
		VALUES ($1, $2, $3, now() + $4::interval)`, NormalizeEmail(email), inv, rinv, ttl.String())
	return err
}

// approvalLive is the condition on an approval `a` that lets it be used: not
// used, not expired, and its invite still usable.
const approvalLive = `a.used_at IS NULL AND a.expires_at > now() AND (
	EXISTS (SELECT 1 FROM signup_invites i WHERE i.id = a.invite_id AND i.revoked_at IS NULL AND i.expires_at > now() AND i.uses < i.max_uses)
	OR EXISTS (SELECT 1 FROM invites ri JOIN rooms r ON r.id = ri.room_id AND r.status = 'active'
		WHERE ri.id = a.room_invite_id AND ri.revoked_at IS NULL AND ri.expires_at > now() AND ri.uses < ri.max_uses)
	OR EXISTS (SELECT 1 FROM setup_links sl WHERE sl.id = a.setup_link_id AND sl.used_at IS NULL AND ` + noPeople + `))`

// SignupApproved reports whether email holds a usable approval.
func (s *Store) SignupApproved(ctx context.Context, email string) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM signup_approvals a WHERE a.email = $1 AND `+approvalLive+`)`,
		NormalizeEmail(email)).Scan(&ok)
	return ok, err
}

// HasMembers reports whether anyone has signed in yet.
func (s *Store) HasMembers(ctx context.Context) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM members WHERE kind = 'person')`).Scan(&ok)
	return ok, err
}

// Approval is a claimed sign-up approval.
type Approval struct {
	ID           string
	InviteID     string // a sign-up invite, or
	RoomInviteID string // a room invite link, or
	SetupLinkID  string // the link for the first account
}

// ClaimApproval uses email's newest usable approval: it is marked used and
// its invite's use count goes up, in one transaction, so a single-use invite
// admits one account, however many arrive at once. ErrNotFound when there is none.
func (s *Store) ClaimApproval(ctx context.Context, email string) (Approval, error) {
	var a Approval
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var inv, rinv, setup *string
		if err := tx.QueryRow(ctx, `SELECT a.id, a.invite_id::text, a.room_invite_id::text, a.setup_link_id::text FROM signup_approvals a
			WHERE a.email = $1 AND `+approvalLive+` ORDER BY a.created_at DESC LIMIT 1 FOR UPDATE`, NormalizeEmail(email)).Scan(&a.ID, &inv, &rinv, &setup); err != nil {
			return notFound(err)
		}
		// Each update repeats the limit: another transaction may have used the
		// link since the approval was read.
		var use, id string
		switch {
		case inv != nil:
			a.InviteID, id = *inv, *inv
			use = `UPDATE signup_invites SET uses = uses + 1 WHERE id = $1 AND uses < max_uses`
		case rinv != nil:
			a.RoomInviteID, id = *rinv, *rinv
			use = `UPDATE invites SET uses = uses + 1 WHERE id = $1 AND uses < max_uses`
		default:
			a.SetupLinkID, id = *setup, *setup
			use = `UPDATE setup_links SET used_at = now() WHERE id = $1 AND used_at IS NULL`
		}
		tag, err := tx.Exec(ctx, use, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		_, err = tx.Exec(ctx, `UPDATE signup_approvals SET used_at = now() WHERE id = $1`, a.ID)
		return err
	})
	return a, err
}

// FinishApproval records the member an approval created and adds them to its
// invite's room, if it has one still active. It returns that room's slug.
func (s *Store) FinishApproval(ctx context.Context, a Approval, memberID string) (string, error) {
	if _, err := s.Pool.Exec(ctx, `UPDATE signup_approvals SET member_id = $2 WHERE id = $1`, a.ID, memberID); err != nil {
		return "", err
	}
	if a.SetupLinkID != "" {
		return "", nil
	}
	var roomID, slug string
	var err error
	if a.InviteID != "" {
		err = s.Pool.QueryRow(ctx, `SELECT r.id, r.slug FROM signup_invites i JOIN rooms r ON r.id = i.room_id AND r.status = 'active' AND r.retired_at IS NULL WHERE i.id = $1`, a.InviteID).Scan(&roomID, &slug)
	} else {
		err = s.Pool.QueryRow(ctx, `SELECT r.id, r.slug FROM invites i JOIN rooms r ON r.id = i.room_id AND r.status = 'active' AND r.retired_at IS NULL WHERE i.id = $1`, a.RoomInviteID).Scan(&roomID, &slug)
	}
	if err == pgx.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return slug, s.AddRoomMember(ctx, roomID, memberID)
}

// AcceptSignupInvite adds memberID, who already has an account, to the
// invite's room, and uses the invite once, as AcceptInvite does (0247). It
// returns the room's id and slug, and whether they are new there.
func (s *Store) AcceptSignupInvite(ctx context.Context, hash []byte, memberID string) (roomID, slug string, joined bool, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, `SELECT i.id, r.id, r.slug FROM signup_invites i JOIN rooms r ON r.id = i.room_id AND r.status = 'active' AND r.retired_at IS NULL
			WHERE i.token_hash = $1 AND i.revoked_at IS NULL AND i.expires_at > now() AND i.uses < i.max_uses FOR UPDATE OF i`, hash).Scan(&id, &roomID, &slug); err == pgx.ErrNoRows {
			// Already in the room: let them through.
			return notFound(tx.QueryRow(ctx, `SELECT r.id, r.slug FROM signup_invites i JOIN rooms r ON r.id = i.room_id AND r.status = 'active'
				JOIN room_members rm ON rm.room_id = r.id AND rm.member_id = $2 WHERE i.token_hash = $1`, hash, memberID).Scan(&roomID, &slug))
		} else if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE signup_invites SET uses = uses + 1 WHERE id = $1
			AND NOT EXISTS (SELECT 1 FROM room_members WHERE room_id = $2 AND member_id = $3)`, id, roomID, memberID)
		joined = err == nil && tag.RowsAffected() > 0
		return err
	})
	if err == nil && joined {
		err = s.AddRoomMember(ctx, roomID, memberID)
	}
	return roomID, slug, joined, err
}

// RoomInviteID returns the id of the usable room invite with this hash.
func (s *Store) RoomInviteID(ctx context.Context, hash []byte) (string, error) {
	var id string
	err := s.Pool.QueryRow(ctx, `SELECT i.id FROM invites i JOIN rooms r ON r.id = i.room_id
		WHERE i.token_hash = $1 AND i.revoked_at IS NULL AND i.expires_at > now() AND i.uses < i.max_uses AND r.status = 'active'`, hash).Scan(&id)
	return id, notFound(err)
}
