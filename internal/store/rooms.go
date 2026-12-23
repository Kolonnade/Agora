package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/jackc/pgx/v5"
)

// Room is a room as one member sees it.
type Room struct {
	ID        string    `json:"id"`
	Slug      string    `json:"slug"`
	Name      string    `json:"name"`
	Topic     string    `json:"topic"`
	OwnerID   string    `json:"owner_id"`
	Bucket    string    `json:"-"`
	Status    string    `json:"-"`
	LastSeq   int64     `json:"last_seq"`
	BytesUsed int64     `json:"bytes_used"`
	CreatedAt time.Time `json:"created_at"`
	// For the asking member.
	Role        string `json:"role"`
	LastReadSeq int64  `json:"last_read_seq"`
	Unread      int64  `json:"unread"`
	Mentions    int64  `json:"mentions"`
	// Agent chains: nil hops or budget means the server default.
	AgentHops          *int `json:"agent_hops"`
	AgentBudget        *int `json:"agent_budget"`
	RouteAgentMessages bool `json:"route_agent_messages"`
	// AgentHopsCheck: at the hop limit, System 1 judges each agent hand-off
	// and may let a legitimate one through, up to twice the limit (0036).
	// On by default (0104).
	AgentHopsCheck bool `json:"agent_hops_check"`
	// The team the room is linked to, if any: its Tasks tab shows that
	// team's tasks. TeamID and Team (the slug) are nil when unlinked.
	TeamID *string `json:"team_id"`
	Team   *string `json:"team"`
	// OpenedBy is set on a work room (0023): the handle of the member (the
	// team's lead, or its owner) who opened it for a batch of the team's tasks.
	OpenedBy *string `json:"opened_by,omitempty"`
	// A retired room (0024) is archived: read-only, kept and readable.
	// RetiredBy is who retired it (nil when it was retired automatically).
	RetiredAt *time.Time `json:"retired_at,omitempty"`
	RetiredBy *string    `json:"retired_by,omitempty"`
	// Repo is the git repository the room is linked to (0034), or nil.
	Repo *RoomRepo `json:"repo"`
	// ProjectPath is the room's project folder on its owner's computers
	// (0128): agents working in the room start and work there. "" for none.
	ProjectPath string `json:"project_path"`
}

// Retired reports whether the room is retired (read-only).
func (r Room) Retired() bool { return r.RetiredAt != nil }

// effectiveRoleSQL is a member's role in a room (rm, of rooms r): the
// agent that created a room its owner owns acts as owner there too (0121),
// so it can still manage the room it made. Its stored role is member.
const effectiveRoleSQL = `CASE WHEN rm.role <> 'owner' AND r.created_by = rm.member_id AND r.created_by <> r.owner_id THEN 'owner' ELSE rm.role END`

const roomCols = `r.id, r.slug, r.name, r.topic, r.owner_id, r.bucket, r.status, r.last_seq, r.bytes_used, r.created_at, ` + effectiveRoleSQL + `, rm.last_read_seq,
	r.agent_hops, r.agent_budget, r.route_agent_messages, r.agent_hops_check, r.team_id, (SELECT slug FROM teams WHERE id = r.team_id),
	(SELECT handle FROM members WHERE id = r.opened_by),
	r.retired_at, (SELECT handle FROM members WHERE id = r.retired_by),
	r.repo_remote, r.repo_branch, r.repo_name, r.project_path`

func scanRoom(row pgx.Row) (Room, error) {
	var r Room
	var repo repoCols
	err := row.Scan(&r.ID, &r.Slug, &r.Name, &r.Topic, &r.OwnerID, &r.Bucket, &r.Status, &r.LastSeq, &r.BytesUsed, &r.CreatedAt, &r.Role, &r.LastReadSeq,
		&r.AgentHops, &r.AgentBudget, &r.RouteAgentMessages, &r.AgentHopsCheck, &r.TeamID, &r.Team, &r.OpenedBy,
		&r.RetiredAt, &r.RetiredBy, &repo.remote, &repo.branch, &repo.name, &r.ProjectPath)
	if err == nil {
		r.Unread = max(r.LastSeq-r.LastReadSeq, 0)
		r.Repo = repo.repo()
	}
	return r, notFound(err)
}

// CreateRoom creates a room owned by memberID. The id is chosen by the caller,
// because the room's bucket is named from it and created first.
func (s *Store) CreateRoom(ctx context.Context, roomID, memberID, name, topic, bucket string) (Room, error) {
	return s.CreateRoomAs(ctx, roomID, memberID, memberID, name, topic, bucket)
}

// CreateRoomAs creates a room owned by ownerID and made by memberID: a
// hosted agent's room belongs to its owner (0121), and the agent joins it
// as a member that keeps owner rights there (created_by). The room is
// returned as memberID sees it.
func (s *Store) CreateRoomAs(ctx context.Context, roomID, ownerID, memberID, name, topic, bucket string) (Room, error) {
	var r Room
	err := s.tx(ctx, func(tx pgx.Tx) error {
		id, err := insertRoom(ctx, tx, roomID, ownerID, name, topic, bucket)
		if err != nil {
			return err
		}
		if memberID != ownerID {
			if _, err := tx.Exec(ctx, `UPDATE rooms SET created_by = $2 WHERE id = $1`, id, memberID); err != nil {
				return err
			}
			fid, err := groundFloorTx(ctx, tx, memberID)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO room_members (room_id, member_id, role, floor_id) VALUES ($1, $2, 'member', $3)`, id, memberID, fid); err != nil {
				return err
			}
		}
		r, err = scanRoom(tx.QueryRow(ctx, `SELECT `+roomCols+` FROM rooms r JOIN room_members rm ON rm.room_id = r.id AND rm.member_id = $2 WHERE r.id = $1`, id, memberID))
		if err != nil {
			return err
		}
		_, err = emit(ctx, tx, r.ID, "", "room.created", map[string]any{"room": r.Slug, "name": r.Name, "topic": r.Topic})
		return err
	})
	return r, err
}

// insertRoom inserts a room with a free slug made from its name, and its
// owner as a member.
func insertRoom(ctx context.Context, tx pgx.Tx, roomID, ownerID, name, topic, bucket string) (string, error) {
	base := slugify(name, 40)
	if base == "" {
		base = "room"
	}
	var id string
	for i := 0; ; i++ {
		slug := base
		if i > 0 {
			slug = base + "-" + randHex(2)
		}
		err := tx.QueryRow(ctx, `INSERT INTO rooms (id, slug, name, topic, owner_id, bucket) VALUES ($6, $1, $2, $3, $4, $5)
			ON CONFLICT (slug) DO NOTHING RETURNING id`, slug, name, topic, ownerID, bucket, roomID).Scan(&id)
		if err == nil {
			break
		}
		if err != pgx.ErrNoRows || i > 20 {
			return "", err
		}
	}
	fid, err := groundFloorTx(ctx, tx, ownerID) // the owner's first room: their Ground floor (0099)
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO room_members (room_id, member_id, role, floor_id) VALUES ($1, $2, 'owner', $3)`, id, ownerID, fid)
	return id, err
}

// RoomsFor lists the active rooms memberID belongs to, with unread and
// mention counts.
func (s *Store) RoomsFor(ctx context.Context, memberID string) ([]Room, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+roomCols+`,
			(SELECT count(*) FROM inbox i WHERE i.room_id = r.id AND i.member_id = $1 AND i.key_id IS NULL AND i.acked_at IS NULL)
		FROM rooms r JOIN room_members rm ON rm.room_id = r.id AND rm.member_id = $1
		WHERE r.status = 'active' ORDER BY r.retired_at IS NOT NULL, lower(r.name)`, memberID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Room, error) {
		var r Room
		var repo repoCols
		err := row.Scan(&r.ID, &r.Slug, &r.Name, &r.Topic, &r.OwnerID, &r.Bucket, &r.Status, &r.LastSeq, &r.BytesUsed, &r.CreatedAt, &r.Role, &r.LastReadSeq,
			&r.AgentHops, &r.AgentBudget, &r.RouteAgentMessages, &r.AgentHopsCheck, &r.TeamID, &r.Team, &r.OpenedBy,
			&r.RetiredAt, &r.RetiredBy, &repo.remote, &repo.branch, &repo.name, &r.ProjectPath, &r.Mentions)
		r.Unread = max(r.LastSeq-r.LastReadSeq, 0)
		r.Repo = repo.repo()
		return r, err
	})
}

// RoomFor returns an active room by slug or id if memberID belongs to it.
func (s *Store) RoomFor(ctx context.Context, ref, memberID string) (Room, error) {
	return scanRoom(s.Pool.QueryRow(ctx, `SELECT `+roomCols+` FROM rooms r
		JOIN room_members rm ON rm.room_id = r.id AND rm.member_id = $2
		WHERE r.status = 'active' AND (r.slug = $1 OR r.id::text = $1)`, ref, memberID))
}

// RoomIDsFor returns the ids of every active room memberID belongs to.
func (s *Store) RoomIDsFor(ctx context.Context, memberID string) (map[string]bool, error) {
	rows, err := s.Pool.Query(ctx, `SELECT r.id FROM rooms r JOIN room_members rm ON rm.room_id = r.id
		WHERE rm.member_id = $1 AND r.status = 'active'`, memberID)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// UpdateRoom changes a room's name and topic.
func (s *Store) UpdateRoom(ctx context.Context, roomID string, name, topic *string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var n, t, slug string
		err := tx.QueryRow(ctx, `UPDATE rooms SET name = COALESCE($2, name), topic = COALESCE($3, topic), updated_at = now()
			WHERE id = $1 AND status = 'active' RETURNING name, topic, slug`, roomID, name, topic).Scan(&n, &t, &slug)
		if err != nil {
			return notFound(err)
		}
		_, err = emit(ctx, tx, roomID, "", "room.updated", map[string]any{"room": slug, "name": n, "topic": t})
		return err
	})
}

// wakePolicySQL is an agent's effective wake policy in a room: its
// mention_policy owner_only (0107) wins over the room's wake_policy, which
// otherwise overrides the mention_policy. rm is the room_members row, g
// the agents row.
func wakePolicySQL(rm, g string) string {
	return `CASE WHEN ` + g + `.mention_policy = 'owner_only' THEN 'owner_only' ELSE COALESCE(` + rm + `.wake_policy, ` + g + `.mention_policy) END`
}

// wakeAllowedSQL is true when the author (a member id expression) may wake
// agent m, whose owner is m.owner_id: anyone under room, the owner or the
// owner's agents and keys under owner (authorOwner is the author's owner,
// or the author when a person), and only the owner under owner_only.
func wakeAllowedSQL(rm, g, m, author, authorOwner string) string {
	pol := wakePolicySQL(rm, g)
	return `(` + pol + ` = 'room' OR (` + pol + ` = 'owner' AND ` + m + `.owner_id = ` + authorOwner + `) OR (` + pol + ` = 'owner_only' AND ` + m + `.owner_id = ` + author + `))`
}

// SetWakePolicy sets who in a room may wake an agent: "room", "owner", or
// "" to fall back to the agent's mention_policy.
func (s *Store) SetWakePolicy(ctx context.Context, roomID, memberID, wake string) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE room_members SET wake_policy = NULLIF($3, '') WHERE room_id = $1 AND member_id = $2`, roomID, memberID, wake)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// AgentSettings are a room's limits on agents waking agents. A nil field
// stays; a negative limit resets it to the server default.
type AgentSettings struct {
	Hops   *int
	Budget *int
	Route  *bool
	// HopsCheck turns System 1's judgment at the hop limit on or off.
	HopsCheck *bool
}

// UpdateRoomAgents applies a.
func (s *Store) UpdateRoomAgents(ctx context.Context, roomID string, a AgentSettings) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		set := func(col string, v *int) error {
			if v == nil {
				return nil
			}
			var x any = *v
			if *v < 0 {
				x = nil
			}
			_, err := tx.Exec(ctx, `UPDATE rooms SET `+col+` = $2, updated_at = now() WHERE id = $1`, roomID, x)
			return err
		}
		if err := set("agent_hops", a.Hops); err != nil {
			return err
		}
		if err := set("agent_budget", a.Budget); err != nil {
			return err
		}
		if a.Route != nil {
			if _, err := tx.Exec(ctx, `UPDATE rooms SET route_agent_messages = $2, updated_at = now() WHERE id = $1`, roomID, *a.Route); err != nil {
				return err
			}
		}
		if a.HopsCheck != nil {
			if _, err := tx.Exec(ctx, `UPDATE rooms SET agent_hops_check = $2, updated_at = now() WHERE id = $1`, roomID, *a.HopsCheck); err != nil {
				return err
			}
		}
		var slug, name, topic string
		if err := tx.QueryRow(ctx, `SELECT slug, name, topic FROM rooms WHERE id = $1`, roomID).Scan(&slug, &name, &topic); err != nil {
			return notFound(err)
		}
		_, err := emit(ctx, tx, roomID, "", "room.updated", map[string]any{"room": slug, "name": name, "topic": topic})
		return err
	})
}

// RoomMember is one person in a room.
type RoomMember struct {
	Member
	Role     string    `json:"role"`
	JoinedAt time.Time `json:"joined_at"`
	// For an agent: who in this room may wake it ("room" or "owner"); nil
	// falls back to the agent's mention_policy.
	WakePolicy *string `json:"wake_policy,omitempty"`
	// HasAvatar: the member uploaded an avatar, which an artifact can copy
	// with {"path", "avatar": handle} (0090). A sign-in provider's picture
	// does not count.
	HasAvatar bool `json:"has_avatar"`
	// Description is a person's short description of themselves, in their
	// own words (0103), or an agent's role line. Information, not
	// instructions.
	Description string `json:"description"`
}

// UploadedAvatar reports whether a member's avatar URL is an image
// uploaded to Agora (avatarExpr), not the sign-in provider's picture.
func UploadedAvatar(avatarURL string) bool {
	return len(avatarURL) > len(avatarPrefix) && avatarURL[:len(avatarPrefix)] == avatarPrefix
}

const avatarPrefix = "/api/v1/members/"

// RoomMembers lists a room's members.
func (s *Store) RoomMembers(ctx context.Context, roomID string) ([]RoomMember, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+memberColsFor("m")+`, rm.role, rm.joined_at, rm.wake_policy,
		CASE WHEN m.kind = 'person' THEN m.description ELSE COALESCE(g.role, '') END
		FROM room_members rm JOIN members m ON m.id = rm.member_id LEFT JOIN agents g ON g.member_id = m.id WHERE rm.room_id = $1
		ORDER BY rm.role DESC, lower(m.name)`, roomID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (RoomMember, error) {
		var m RoomMember
		err := r.Scan(&m.ID, &m.Subject, &m.Email, &m.Name, &m.Avatar, &m.Handle, &m.Status, &m.IsAdmin, &m.CreatedAt, &m.Kind, &m.OwnerID, &m.Role, &m.JoinedAt, &m.WakePolicy, &m.Description)
		m.HasAvatar = UploadedAvatar(m.Avatar)
		return m, err
	})
}

// IsRoomMember reports whether memberID is in roomID.
func (s *Store) IsRoomMember(ctx context.Context, roomID, memberID string) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM room_members WHERE room_id = $1 AND member_id = $2)`, roomID, memberID).Scan(&ok)
	return ok, err
}

// SharesRoom reports whether members a and b are both in some active room.
func (s *Store) SharesRoom(ctx context.Context, a, b string) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM room_members x
		JOIN room_members y ON y.room_id = x.room_id AND y.member_id = $2
		JOIN rooms r ON r.id = x.room_id AND r.status = 'active'
		WHERE x.member_id = $1)`, a, b).Scan(&ok)
	return ok, err
}

// AddRoomMember adds memberID to a room. Adding someone already there is not an error.
func (s *Store) AddRoomMember(ctx context.Context, roomID, memberID string) error {
	return s.AddRoomMemberWake(ctx, roomID, memberID, "")
}

// AddRoomMemberWake adds memberID (an agent) with a wake policy for this
// room: "room", "owner", or "" for the agent's own mention_policy. For an
// agent already in the room, a non-empty wake changes its policy.
func (s *Store) AddRoomMemberWake(ctx context.Context, roomID, memberID, wake string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if err := writable(ctx, tx, roomID); err != nil {
			return err
		}
		// A room you join lands on your Ground floor (0099).
		fid, err := groundFloorTx(ctx, tx, memberID)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO room_members (room_id, member_id, last_read_seq, wake_policy, floor_id)
			SELECT $1, $2, last_seq, NULLIF($3, ''), $4 FROM rooms WHERE id = $1 AND status = 'active'
			ON CONFLICT DO NOTHING`, roomID, memberID, wake, fid)
		if err != nil {
			return notFound(err)
		}
		if tag.RowsAffected() == 0 {
			if wake != "" {
				_, err = tx.Exec(ctx, `UPDATE room_members SET wake_policy = $3 WHERE room_id = $1 AND member_id = $2`, roomID, memberID, wake)
			}
			return err
		}
		m, err := scanMember(tx.QueryRow(ctx, `SELECT `+memberCols+` FROM members WHERE id = $1`, memberID))
		if err != nil {
			return err
		}
		// Everyone in the room reads this, keys and agents too (0226).
		m.Email = ""
		_, err = emit(ctx, tx, roomID, "", "member.added", map[string]any{"member": m})
		return err
	})
}

// RemoveRoomMember removes a member, and a person's own agents with them:
// they read the room for that person (0223). The owner cannot be removed.
func (s *Store) RemoveRoomMember(ctx context.Context, roomID, memberID string) error {
	return s.tx(ctx, func(tx pgx.Tx) error { return removeRoomMember(ctx, tx, roomID, memberID) })
}

// ExpelRoomMember is RemoveRoomMember by the room's owner. When it is a
// person, the room's open invite links stop working, so that a link they
// still have doesn't let them back in, and open sign-up invites no longer
// add anyone to the room (0224).
func (s *Store) ExpelRoomMember(ctx context.Context, roomID, memberID string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if err := removeRoomMember(ctx, tx, roomID, memberID); err != nil {
			return err
		}
		var person bool
		if err := tx.QueryRow(ctx, `SELECT kind = 'person' FROM members WHERE id = $1`, memberID).Scan(&person); err != nil || !person {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE invites SET revoked_at = now() WHERE room_id = $1 AND revoked_at IS NULL`, roomID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE signup_invites SET room_id = NULL WHERE room_id = $1`, roomID)
		return err
	})
}

func removeRoomMember(ctx context.Context, tx pgx.Tx, roomID, memberID string) error {
	tag, err := tx.Exec(ctx, `DELETE FROM room_members WHERE room_id = $1 AND member_id = $2 AND role <> 'owner'`, roomID, memberID)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	rows, err := tx.Query(ctx, `DELETE FROM room_members WHERE room_id = $1 AND role <> 'owner'
		AND member_id IN (SELECT id FROM members WHERE owner_id = $2) RETURNING member_id::text`, roomID, memberID)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range append(ids, memberID) {
		if _, err := emit(ctx, tx, roomID, "", "member.removed", map[string]any{"member_id": id}); err != nil {
			return err
		}
	}
	return nil
}

// MarkRead records how far memberID has read in a room. The room's feed
// entries read up to there are marked read, and its notification items
// cleared (0030).
func (s *Store) MarkRead(ctx context.Context, roomID, memberID string, seq int64) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var lastRead int64
		err := tx.QueryRow(ctx, `UPDATE room_members SET last_read_seq = GREATEST(last_read_seq, LEAST($3, (SELECT last_seq FROM rooms WHERE id = $1)))
			WHERE room_id = $1 AND member_id = $2 RETURNING last_read_seq`, roomID, memberID, seq).Scan(&lastRead)
		if err == pgx.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		return s.readFeed(ctx, tx, memberID, roomID, lastRead)
	})
}

// Invite is a link that adds whoever opens it to a room.
type Invite struct {
	ID        string    `json:"id"`
	RoomID    string    `json:"room_id"`
	ExpiresAt time.Time `json:"expires_at"`
	MaxUses   int       `json:"max_uses"`
	Uses      int       `json:"uses"`
}

// CreateInvite stores an invite by the hash of its token.
func (s *Store) CreateInvite(ctx context.Context, roomID, by string, hash []byte, ttl time.Duration, maxUses int) (Invite, error) {
	var i Invite
	err := s.Pool.QueryRow(ctx, `INSERT INTO invites (room_id, token_hash, created_by, expires_at, max_uses)
		VALUES ($1, $2, $3, now() + $4::interval, $5) RETURNING id, room_id, expires_at, max_uses, uses`,
		roomID, hash, by, ttl.String(), maxUses).Scan(&i.ID, &i.RoomID, &i.ExpiresAt, &i.MaxUses, &i.Uses)
	return i, err
}

// RoomInvites lists a room's invite links that still work, newest first.
func (s *Store) RoomInvites(ctx context.Context, roomID string) ([]Invite, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, room_id, expires_at, max_uses, uses FROM invites
		WHERE room_id = $1 AND revoked_at IS NULL AND expires_at > now() AND uses < max_uses ORDER BY created_at DESC, id`, roomID)
	if err != nil {
		return nil, notFound(err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Invite, error) {
		var i Invite
		err := r.Scan(&i.ID, &i.RoomID, &i.ExpiresAt, &i.MaxUses, &i.Uses)
		return i, err
	})
}

// RevokeInvite stops one of a room's invite links from working.
func (s *Store) RevokeInvite(ctx context.Context, roomID, id string) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE invites SET revoked_at = COALESCE(revoked_at, now()) WHERE room_id = $1 AND id::text = $2`, roomID, id)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// InviteRoom returns the room an unused, unexpired invite leads to.
func (s *Store) InviteRoom(ctx context.Context, hash []byte) (id, name string, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT r.id, r.name FROM invites i JOIN rooms r ON r.id = i.room_id
		WHERE i.token_hash = $1 AND i.revoked_at IS NULL AND i.expires_at > now() AND i.uses < i.max_uses AND r.status = 'active' AND r.retired_at IS NULL`, hash).Scan(&id, &name)
	return id, name, notFound(err)
}

// AcceptInvite uses an invite and adds memberID to its room.
func (s *Store) AcceptInvite(ctx context.Context, hash []byte, memberID string) (string, error) {
	var roomID string
	err := s.Pool.QueryRow(ctx, `UPDATE invites SET uses = uses + 1
		WHERE token_hash = $1 AND revoked_at IS NULL AND expires_at > now() AND uses < max_uses
		  AND EXISTS (SELECT 1 FROM rooms WHERE id = invites.room_id AND retired_at IS NULL)
		  AND NOT EXISTS (SELECT 1 FROM room_members WHERE room_id = invites.room_id AND member_id = $2)
		RETURNING room_id`, hash, memberID).Scan(&roomID)
	if err == pgx.ErrNoRows {
		// Already a member: let them through without using the invite.
		err2 := s.Pool.QueryRow(ctx, `SELECT i.room_id FROM invites i JOIN room_members rm ON rm.room_id = i.room_id AND rm.member_id = $2
			WHERE i.token_hash = $1`, hash, memberID).Scan(&roomID)
		return roomID, notFound(err2)
	}
	if err != nil {
		return "", notFound(err)
	}
	return roomID, s.AddRoomMember(ctx, roomID, memberID)
}

// BeginRoomDeletion marks an active or pending room deleting, so the
// deletion worker removes its storage and rows. An active room is hidden
// everywhere at once (room.deleted); a pending one already is.
func (s *Store) BeginRoomDeletion(ctx context.Context, roomID string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var slug, was string
		err := tx.QueryRow(ctx, `UPDATE rooms r SET status = 'deleting', updated_at = now()
			FROM (SELECT id, status FROM rooms WHERE id = $1 FOR UPDATE) old
			WHERE r.id = old.id AND old.status IN ('active', 'pending_delete') RETURNING r.slug, old.status`, roomID).Scan(&slug, &was)
		if err != nil {
			return notFound(err)
		}
		if was != "active" {
			return nil
		}
		_, err = emit(ctx, tx, roomID, "", "room.deleted", map[string]any{"room": slug})
		return err
	})
}

// DeletingRoom is a room waiting for its storage to be removed.
type DeletingRoom struct {
	ID      string
	Bucket  string
	Slug    string
	OwnerID string
}

// RoomsDeleting lists rooms whose deletion has not finished.
func (s *Store) RoomsDeleting(ctx context.Context) ([]DeletingRoom, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, bucket, slug, owner_id FROM rooms WHERE status = 'deleting' ORDER BY updated_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (DeletingRoom, error) {
		var d DeletingRoom
		err := r.Scan(&d.ID, &d.Bucket, &d.Slug, &d.OwnerID)
		return d, err
	})
}

// FinishRoomDeletion removes the room row, and everything cascades from it.
// The room's events go too, except room.deleted itself, so a client resuming
// from an old cursor still learns the room is gone.
func (s *Store) FinishRoomDeletion(ctx context.Context, roomID string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM events WHERE room_id = $1 AND type <> 'room.deleted'`, roomID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM rooms WHERE id = $1 AND status = 'deleting'`, roomID)
		return err
	})
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
