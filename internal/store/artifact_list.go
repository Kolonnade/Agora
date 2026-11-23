package store

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Finding artifacts (0078): the Artifacts page lists what a member may see,
// with filters, and search (search.go) finds them by title and description.
// Both use the same rule as api.ArtifactAccessFor: the artifacts the
// member's person owns, and those granted to the member, a room it is in or
// a team it is on (ArtifactRoleFor).

// Artifact list filters (ArtifactListQuery.Show).
const (
	ArtifactsAll    = ""       // mine and shared with me
	ArtifactsMine   = "mine"   // owned by my person
	ArtifactsShared = "shared" // shared with me, owned by someone else
)

// ArtifactListQuery is what the Artifacts page asks for.
type ArtifactListQuery struct {
	// MemberID is the member looking: grants to it, its rooms and its teams
	// count. PersonID is the person whose artifacts it owns (itself, or an
	// agent's owner).
	MemberID, PersonID string
	Show               string
	// Room and Team (a slug or id) keep artifacts shared with that room, or
	// with that team or one of its rooms. Only rooms the member is in and
	// teams it is on match.
	Room, Team string
	// Text is search words, as in search: titles and descriptions.
	Text  string
	Limit int
}

// artifactRoleExpr is the member's role on artifact x: owner, or the best
// role its grants give ("editor", "viewer"), or NULL.
func artifactRoleExpr(member, person string) string {
	return `CASE WHEN x.owner_id = ` + person + ` THEN 'owner' ELSE (SELECT CASE WHEN bool_or(g.role = 'editor') THEN 'editor' WHEN count(*) > 0 THEN 'viewer' END
		FROM artifact_grants g WHERE g.artifact_id = x.id AND (g.member_id = ` + member + `
			OR g.room_id IN (SELECT rm.room_id FROM room_members rm JOIN rooms r ON r.id = rm.room_id AND r.status = 'active' WHERE rm.member_id = ` + member + `)
			OR g.team_id IN (SELECT tm.team_id FROM team_members tm WHERE tm.member_id = ` + member + `))) END`
}

// artifactInRoom: artifact x is shared with room (slug or id), a room
// member is in.
func artifactInRoom(member, room string) string {
	return `EXISTS (SELECT 1 FROM artifact_grants g JOIN rooms r ON r.id = g.room_id AND r.status = 'active'
		JOIN room_members rm ON rm.room_id = r.id AND rm.member_id = ` + member + `
		WHERE g.artifact_id = x.id AND (r.slug = ` + room + ` OR r.id::text = ` + room + `))`
}

// artifactInTeam: artifact x is shared with team (slug or id), or with a
// room linked to it, and member is on the team.
func artifactInTeam(member, team string) string {
	return `EXISTS (SELECT 1 FROM artifact_grants g LEFT JOIN rooms gr ON gr.id = g.room_id
		JOIN teams t ON t.id = COALESCE(g.team_id, gr.team_id)
		JOIN team_members tm ON tm.team_id = t.id AND tm.member_id = ` + member + `
		WHERE g.artifact_id = x.id AND (t.slug = ` + team + ` OR t.id::text = ` + team + `))`
}

// ListArtifacts lists the artifacts q asks for that the member may see, the
// most recently updated first, each with the member's role.
func (s *Store) ListArtifacts(ctx context.Context, q ArtifactListQuery) ([]SharedArtifact, error) {
	if q.Limit <= 0 || q.Limit > 200 {
		q.Limit = 100
	}
	b := &searchSQL{}
	member, person := b.arg(q.MemberID)+"::uuid", b.arg(q.PersonID)+"::uuid"
	where := []string{`x.status = 'active'`}
	switch q.Show {
	case ArtifactsMine:
		where = append(where, `x.owner_id = `+person)
	case ArtifactsShared:
		where = append(where, `x.owner_id <> `+person)
	}
	if q.Room != "" {
		where = append(where, artifactInRoom(member, b.arg(q.Room)))
	}
	if q.Team != "" {
		where = append(where, artifactInTeam(member, b.arg(q.Team)))
	}
	if strings.TrimSpace(q.Text) != "" {
		if TSQuery(q.Text) == "" {
			return nil, nil // only punctuation: nothing can match
		}
		where = append(where, `x.search @@ `+tsQueryExpr(q.Text, b.arg))
	}
	role := artifactRoleExpr(member, person)
	where = append(where, `(`+role+`) IS NOT NULL`)
	sql := `SELECT ` + artifactCols + `, ` + role + ` AS role` + artifactFrom + `
		WHERE ` + strings.Join(where, " AND ") + ` ORDER BY x.updated_at DESC, x.id LIMIT ` + b.arg(q.Limit)
	rows, err := s.Pool.Query(ctx, sql, b.args...)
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
