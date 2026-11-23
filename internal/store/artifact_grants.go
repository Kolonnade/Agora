package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Artifact roles a grant gives (0076).
const (
	ArtifactViewer = "viewer" // see it, its files and versions
	ArtifactEditor = "editor" // also publish new versions
)

// ArtifactGrant gives one grantee a role on an artifact: a member (person
// or agent), a room (its members now and later) or a team (likewise).
// Exactly one of Member, Room and Team is set.
type ArtifactGrant struct {
	ID         string          `json:"id"`
	ArtifactID string          `json:"artifact_id"`
	Role       string          `json:"role"`
	Kind       string          `json:"kind"` // member, room or team
	Member     *ArtifactMember `json:"member,omitempty"`
	Room       *GrantPlace     `json:"room,omitempty"`
	Team       *GrantPlace     `json:"team,omitempty"`
	GrantedBy  ArtifactMember  `json:"granted_by"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// GrantPlace names the room or team of a grant.
type GrantPlace struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// Grantee is what an artifact grant is given to: exactly one of its fields.
type Grantee struct{ MemberID, RoomID, TeamID string }

// Describe is the grant for the audit log: "@handle", "#room" or "team
// slug", then the role.
func (g ArtifactGrant) Describe() string {
	who := ""
	switch {
	case g.Member != nil:
		who = "@" + g.Member.Handle
	case g.Room != nil:
		who = "#" + g.Room.Slug
	case g.Team != nil:
		who = "team " + g.Team.Slug
	}
	return who + " " + g.Role
}

const grantCols = `g.id, g.artifact_id, g.role, g.created_at, g.updated_at,
	b.id, b.handle, b.name, b.kind,
	m.id, m.handle, m.name, m.kind, r.id, r.slug, r.name, t.id, t.slug, t.name`

const grantFrom = ` FROM artifact_grants g JOIN members b ON b.id = g.granted_by
	LEFT JOIN members m ON m.id = g.member_id LEFT JOIN rooms r ON r.id = g.room_id LEFT JOIN teams t ON t.id = g.team_id`

func scanGrant(row pgx.Row) (ArtifactGrant, error) {
	var g ArtifactGrant
	var mID, mHandle, mName, mKind, rID, rSlug, rName, tID, tSlug, tName *string
	err := row.Scan(&g.ID, &g.ArtifactID, &g.Role, &g.CreatedAt, &g.UpdatedAt,
		&g.GrantedBy.ID, &g.GrantedBy.Handle, &g.GrantedBy.Name, &g.GrantedBy.Kind,
		&mID, &mHandle, &mName, &mKind, &rID, &rSlug, &rName, &tID, &tSlug, &tName)
	if err != nil {
		return g, notFound(err)
	}
	switch {
	case mID != nil:
		g.Kind, g.Member = "member", &ArtifactMember{ID: *mID, Handle: *mHandle, Name: *mName, Kind: *mKind}
	case rID != nil:
		g.Kind, g.Room = "room", &GrantPlace{ID: *rID, Slug: *rSlug, Name: *rName}
	case tID != nil:
		g.Kind, g.Team = "team", &GrantPlace{ID: *tID, Slug: *tSlug, Name: *tName}
	}
	return g, nil
}

// ArtifactGrants lists an artifact's grants: members, then rooms, then
// teams, each by name.
func (s *Store) ArtifactGrants(ctx context.Context, artifactID string) ([]ArtifactGrant, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+grantCols+grantFrom+` WHERE g.artifact_id = $1
		ORDER BY (g.member_id IS NULL), (g.room_id IS NULL), lower(COALESCE(m.name, r.name, t.name)), g.id`, artifactID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ArtifactGrant, error) { return scanGrant(r) })
}

// GetArtifactGrant loads one grant of an artifact.
func (s *Store) GetArtifactGrant(ctx context.Context, artifactID, grantID string) (ArtifactGrant, error) {
	return scanGrant(s.Pool.QueryRow(ctx, `SELECT `+grantCols+grantFrom+` WHERE g.artifact_id = $1 AND g.id::text = $2`, artifactID, grantID))
}

// GrantArtifact gives to a role on an artifact, by. A grantee that already
// has a grant gets the new role, unless keep: then its grant stays as it
// is (a room an artifact is published in again keeps an editor grant). It
// returns the grant and whether it was new or changed.
func (s *Store) GrantArtifact(ctx context.Context, artifactID string, to Grantee, role, by string, keep bool) (ArtifactGrant, bool, error) {
	conflict := `DO UPDATE SET role = EXCLUDED.role, granted_by = EXCLUDED.granted_by, updated_at = now()
		WHERE artifact_grants.role <> EXCLUDED.role`
	if keep {
		conflict = `DO NOTHING`
	}
	var id string
	changed := true
	err := s.Pool.QueryRow(ctx, `INSERT INTO artifact_grants (id, artifact_id, role, member_id, room_id, team_id, granted_by)
		VALUES ($1, $2, $3, NULLIF($4, '')::uuid, NULLIF($5, '')::uuid, NULLIF($6, '')::uuid, $7)
		ON CONFLICT (artifact_id, grantee) `+conflict+` RETURNING id`,
		NewUUID(), artifactID, role, to.MemberID, to.RoomID, to.TeamID, by).Scan(&id)
	if err == pgx.ErrNoRows {
		// Already there with this role (or kept).
		changed = false
		err = s.Pool.QueryRow(ctx, `SELECT id FROM artifact_grants WHERE artifact_id = $1
			AND grantee = COALESCE(NULLIF($2, '')::uuid, NULLIF($3, '')::uuid, NULLIF($4, '')::uuid)`,
			artifactID, to.MemberID, to.RoomID, to.TeamID).Scan(&id)
	}
	if err != nil {
		return ArtifactGrant{}, false, err
	}
	g, err := s.GetArtifactGrant(ctx, artifactID, id)
	return g, changed, err
}

// RevokeArtifactGrant removes one grant and returns it.
func (s *Store) RevokeArtifactGrant(ctx context.Context, artifactID, grantID string) (ArtifactGrant, error) {
	g, err := s.GetArtifactGrant(ctx, artifactID, grantID)
	if err != nil {
		return g, err
	}
	tag, err := s.Pool.Exec(ctx, `DELETE FROM artifact_grants WHERE artifact_id = $1 AND id = $2`, artifactID, g.ID)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNotFound
	}
	return g, err
}

// ArtifactRoleFor is the best role memberID has on an artifact through its
// grants: to the member itself, to a room it is in (an active one), or to
// a team it is on. "" is none. Ownership is not a grant; callers check it
// first.
func (s *Store) ArtifactRoleFor(ctx context.Context, artifactID, memberID string) (string, error) {
	var role *string
	err := s.Pool.QueryRow(ctx, `SELECT CASE WHEN count(*) = 0 THEN NULL WHEN bool_or(g.role = 'editor') THEN 'editor' ELSE 'viewer' END FROM artifact_grants g WHERE g.artifact_id = $1 AND (
			g.member_id = $2
			OR g.room_id IN (SELECT rm.room_id FROM room_members rm JOIN rooms r ON r.id = rm.room_id AND r.status = 'active' WHERE rm.member_id = $2)
			OR g.team_id IN (SELECT tm.team_id FROM team_members tm WHERE tm.member_id = $2))`, artifactID, memberID).Scan(&role)
	if err != nil || role == nil {
		return "", err
	}
	return *role, nil
}

// SetArtifactEditorsCanShare turns sharing by editors on or off.
func (s *Store) SetArtifactEditorsCanShare(ctx context.Context, artifactID string, on bool) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE artifacts SET editors_can_share = $2 WHERE id = $1 AND status = 'active'`, artifactID, on)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNotFound
	}
	return err
}

// SetArtifactPublic makes an artifact public ("anyone with the link",
// 0092) or not. Only an active artifact changes: one pending deletion is
// never served, public or not.
func (s *Store) SetArtifactPublic(ctx context.Context, artifactID string, on bool) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE artifacts SET public = $2 WHERE id = $1 AND status = 'active'`, artifactID, on)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNotFound
	}
	return err
}

// SharedArtifact is an artifact shared with a member, and the best role
// its grants give.
type SharedArtifact struct {
	Artifact
	Role string
}

// ArtifactsSharedWith lists the artifacts shared with memberID through its
// grants (as ArtifactRoleFor finds them), the most recently updated first.
// Artifacts ownerID owns are left out: they are listed as owned.
func (s *Store) ArtifactsSharedWith(ctx context.Context, memberID, ownerID string, limit int) ([]SharedArtifact, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+artifactCols+`, s.role`+artifactFrom+`
		JOIN (SELECT g.artifact_id, CASE WHEN bool_or(g.role = 'editor') THEN 'editor' ELSE 'viewer' END AS role FROM artifact_grants g WHERE
			g.member_id = $1
			OR g.room_id IN (SELECT rm.room_id FROM room_members rm JOIN rooms r ON r.id = rm.room_id AND r.status = 'active' WHERE rm.member_id = $1)
			OR g.team_id IN (SELECT tm.team_id FROM team_members tm WHERE tm.member_id = $1)
			GROUP BY g.artifact_id) s ON s.artifact_id = x.id
		WHERE x.owner_id <> $2 AND x.status = 'active' ORDER BY x.updated_at DESC, x.id LIMIT $3`, memberID, ownerID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SharedArtifact, error) {
		var a SharedArtifact
		err := r.Scan(&a.ID, &a.Title, &a.Description, &a.Bucket, &a.Version, &a.CreatedAt, &a.UpdatedAt, &a.EditorsCanShare, &a.Public,
			&a.Owner.ID, &a.Owner.Handle, &a.Owner.Name, &a.Owner.Kind,
			&a.CreatedBy.ID, &a.CreatedBy.Handle, &a.CreatedBy.Name, &a.CreatedBy.Kind,
			&a.UpdatedBy.ID, &a.UpdatedBy.Handle, &a.UpdatedBy.Name, &a.UpdatedBy.Kind, &a.Role)
		return a, err
	})
}
