package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Artifact is a small hosted web page with its files (0075), opened at
// /a/{id}. Its owner is always a person: one an agent makes belongs to the
// agent's owner. Each create or update stores a new version.
type Artifact struct {
	ID          string         `json:"id"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Owner       ArtifactMember `json:"owner"`
	Version     int            `json:"version"`
	CreatedBy   ArtifactMember `json:"created_by"`
	UpdatedBy   ArtifactMember `json:"updated_by"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	// EditorsCanShare lets editors share it too (0076); only the owner
	// changes it.
	EditorsCanShare bool `json:"editors_can_share"`
	// Public: anyone with the link opens its page, signed in or not (0092).
	// It does not list it or make it searchable for anyone.
	Public bool `json:"public"`
	// Bucket is the artifact's own Poikile bucket (kind "ar").
	Bucket string `json:"-"`
}

// OwnerID is the person who owns the artifact.
func (a Artifact) OwnerID() string { return a.Owner.ID }

// ArtifactMember names the person or agent behind an artifact or version.
type ArtifactMember struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
	Kind   string `json:"kind"` // person or agent
}

// ArtifactFile is one file of an artifact version. Path is its name in the
// artifact; ObjectKey, its object in the bucket, never leaves the server.
type ArtifactFile struct {
	Path        string `json:"path"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	ObjectKey   string `json:"-"`
}

// ArtifactVersion is one version: who made it, when, and how big it is.
type ArtifactVersion struct {
	Version   int            `json:"version"`
	CreatedBy ArtifactMember `json:"created_by"`
	CreatedAt time.Time      `json:"created_at"`
	Files     int            `json:"files"`
	Size      int64          `json:"size"`
}

// ArtifactWrite is a new version of an artifact: the first (CreateArtifact)
// or a later one (UpdateArtifact).
type ArtifactWrite struct {
	ID string
	// OwnerID and Bucket are set on create only.
	OwnerID, Bucket string
	// Title and Description: nil keeps the current value on update.
	Title, Description *string
	// By is the member (person or agent) making the version; KeyID the API
	// key it came through, if any.
	By, KeyID string
	// Base is the version an update starts from; it must still be current.
	Base int
	// Files is the new version's complete file list, objects already named.
	Files []ArtifactFile
	// RoomID, if set, is a room the version was published in (0076): the
	// room gets a viewer grant, and a grant it already has is kept.
	RoomID string
}

// grantPublishedRoom gives w's room, if any, a viewer grant, keeping one it
// already has.
func grantPublishedRoom(ctx context.Context, tx pgx.Tx, w ArtifactWrite) error {
	if w.RoomID == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO artifact_grants (id, artifact_id, role, room_id, granted_by)
		VALUES ($1, $2, 'viewer', $3, $4) ON CONFLICT (artifact_id, grantee) DO NOTHING`, NewUUID(), w.ID, w.RoomID, w.By)
	return err
}

// StaleVersionError is an update whose base version is no longer current.
type StaleVersionError struct{ Current int }

func (e *StaleVersionError) Error() string {
	return fmt.Sprintf("store: artifact is at version %d", e.Current)
}

// artifactCols selects an artifact with its owner and authors, from
// artifacts x joined to members o (owner), c (created_by), u (updated_by).
const artifactCols = `x.id, x.title, x.description, x.bucket, x.version, x.created_at, x.updated_at, x.editors_can_share, x.public,
	o.id, o.handle, o.name, o.kind, c.id, c.handle, c.name, c.kind, u.id, u.handle, u.name, u.kind`

const artifactFrom = ` FROM artifacts x JOIN members o ON o.id = x.owner_id
	JOIN members c ON c.id = x.created_by JOIN members u ON u.id = x.updated_by`

func scanArtifact(row pgx.Row) (Artifact, error) {
	var a Artifact
	err := row.Scan(&a.ID, &a.Title, &a.Description, &a.Bucket, &a.Version, &a.CreatedAt, &a.UpdatedAt, &a.EditorsCanShare, &a.Public,
		&a.Owner.ID, &a.Owner.Handle, &a.Owner.Name, &a.Owner.Kind,
		&a.CreatedBy.ID, &a.CreatedBy.Handle, &a.CreatedBy.Name, &a.CreatedBy.Kind,
		&a.UpdatedBy.ID, &a.UpdatedBy.Handle, &a.UpdatedBy.Name, &a.UpdatedBy.Kind)
	return a, notFound(err)
}

// GetArtifact loads one artifact by id. It does not check access: callers
// decide who may see it (api.ArtifactAccess). An artifact pending deletion
// (0077) is ErrNotFound here, as everywhere it would be served or listed;
// ArtifactToDelete finds it.
func (s *Store) GetArtifact(ctx context.Context, id string) (Artifact, error) {
	return scanArtifact(s.Pool.QueryRow(ctx, `SELECT `+artifactCols+artifactFrom+` WHERE x.id = $1 AND x.status = 'active'`, id))
}

// ArtifactsOwnedBy lists a person's artifacts, the most recently updated
// first.
func (s *Store) ArtifactsOwnedBy(ctx context.Context, ownerID string, limit int) ([]Artifact, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+artifactCols+artifactFrom+`
		WHERE x.owner_id = $1 AND x.status = 'active' ORDER BY x.updated_at DESC, x.id LIMIT $2`, ownerID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Artifact, error) { return scanArtifact(r) })
}

// ArtifactFiles lists one version's files by path.
func (s *Store) ArtifactFiles(ctx context.Context, id string, version int) ([]ArtifactFile, error) {
	rows, err := s.Pool.Query(ctx, `SELECT path, content_type, size, sha256, object_key FROM artifact_files
		WHERE artifact_id = $1 AND version = $2 ORDER BY path`, id, version)
	if err != nil {
		return nil, notFound(err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ArtifactFile, error) {
		var f ArtifactFile
		err := r.Scan(&f.Path, &f.ContentType, &f.Size, &f.SHA256, &f.ObjectKey)
		return f, err
	})
}

// GetArtifactFile loads one file of one version.
func (s *Store) GetArtifactFile(ctx context.Context, id string, version int, path string) (ArtifactFile, error) {
	f := ArtifactFile{Path: path}
	err := s.Pool.QueryRow(ctx, `SELECT content_type, size, sha256, object_key FROM artifact_files
		WHERE artifact_id = $1 AND version = $2 AND path = $3`, id, version, path).
		Scan(&f.ContentType, &f.Size, &f.SHA256, &f.ObjectKey)
	return f, notFound(err)
}

// ArtifactVersions lists an artifact's versions, newest first.
func (s *Store) ArtifactVersions(ctx context.Context, id string) ([]ArtifactVersion, error) {
	rows, err := s.Pool.Query(ctx, `SELECT v.version, v.created_at, v.files, v.size, m.id, m.handle, m.name, m.kind
		FROM artifact_versions v JOIN members m ON m.id = v.created_by
		WHERE v.artifact_id = $1 ORDER BY v.version DESC`, id)
	if err != nil {
		return nil, notFound(err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ArtifactVersion, error) {
		var v ArtifactVersion
		err := r.Scan(&v.Version, &v.CreatedAt, &v.Files, &v.Size, &v.CreatedBy.ID, &v.CreatedBy.Handle, &v.CreatedBy.Name, &v.CreatedBy.Kind)
		return v, err
	})
}

// ArtifactObjectKeys is every object an artifact's versions refer to, each
// once: what a deletion must remove before its bucket (0077).
func (s *Store) ArtifactObjectKeys(ctx context.Context, id string) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT DISTINCT object_key FROM artifact_files WHERE artifact_id = $1 ORDER BY 1`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// CreateArtifact records a new artifact and its version 1. put stores the
// version's objects; it runs inside the transaction, so a failed put
// leaves no rows.
func (s *Store) CreateArtifact(ctx context.Context, w ArtifactWrite, put func() error) (Artifact, error) {
	if w.Title == nil {
		return Artifact{}, errors.New("store: artifact title is required")
	}
	desc := ""
	if w.Description != nil {
		desc = *w.Description
	}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO artifacts (id, owner_id, title, description, bucket, version, created_by, updated_by)
			VALUES ($1, $2, $3, $4, $5, 1, $6, $6)`, w.ID, w.OwnerID, *w.Title, desc, w.Bucket, w.By); err != nil {
			return err
		}
		if err := put(); err != nil {
			return err
		}
		if err := insertArtifactVersion(ctx, tx, w, 1); err != nil {
			return err
		}
		return grantPublishedRoom(ctx, tx, w)
	})
	if err != nil {
		return Artifact{}, err
	}
	return s.GetArtifact(ctx, w.ID)
}

// UpdateArtifact records version Base+1 of an artifact. The artifact's row
// is locked first, so of two updates from the same base one wins and the
// other gets a StaleVersionError with the current version, before its put
// runs: it never overwrites the winner's objects.
func (s *Store) UpdateArtifact(ctx context.Context, w ArtifactWrite, put func() error) (Artifact, error) {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var cur int
		if err := tx.QueryRow(ctx, `SELECT version FROM artifacts WHERE id = $1 AND status = 'active' FOR UPDATE`, w.ID).Scan(&cur); err != nil {
			return notFound(err)
		}
		if cur != w.Base {
			return &StaleVersionError{Current: cur}
		}
		if err := put(); err != nil {
			return err
		}
		next := cur + 1
		if _, err := tx.Exec(ctx, `UPDATE artifacts SET version = $2, updated_by = $3, updated_at = now(),
				title = COALESCE($4, title), description = COALESCE($5, description) WHERE id = $1`,
			w.ID, next, w.By, w.Title, w.Description); err != nil {
			return err
		}
		if err := insertArtifactVersion(ctx, tx, w, next); err != nil {
			return err
		}
		return grantPublishedRoom(ctx, tx, w)
	})
	if err != nil {
		return Artifact{}, err
	}
	return s.GetArtifact(ctx, w.ID)
}

func insertArtifactVersion(ctx context.Context, tx pgx.Tx, w ArtifactWrite, version int) error {
	var size int64
	for _, f := range w.Files {
		size += f.Size
	}
	if _, err := tx.Exec(ctx, `INSERT INTO artifact_versions (artifact_id, version, created_by, via_key_id, files, size)
		VALUES ($1, $2, $3, NULLIF($4, '')::uuid, $5, $6)`, w.ID, version, w.By, w.KeyID, len(w.Files), size); err != nil {
		return err
	}
	for _, f := range w.Files {
		if _, err := tx.Exec(ctx, `INSERT INTO artifact_files (artifact_id, version, path, object_key, content_type, size, sha256)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, w.ID, version, f.Path, f.ObjectKey, f.ContentType, f.Size, f.SHA256); err != nil {
			return err
		}
	}
	return nil
}
