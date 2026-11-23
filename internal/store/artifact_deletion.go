package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Deleting an artifact waits, as deleting a room does (0077). Deleting
// schedules it: the artifact becomes pending_delete, which hides it at once
// from every list, search, card and content link (each asks for status
// 'active'), and keeps its rows, grants, objects and bucket until
// delete_at. Its owner can restore it until then (RestoreArtifact), with
// everything as it was. The server's deletion worker moves artifacts past
// delete_at to 'deleting' (BeginDueArtifactDeletions) and removes every
// object, the bucket and the rows (ArtifactsDeleting,
// FinishArtifactDeletion).

// ErrArtifactNotPending is returned when restoring an artifact that is not
// pending deletion.
var ErrArtifactNotPending = errors.New("store: the artifact is not pending deletion")

// ArtifactRef is an artifact found whatever its status, for deleting and
// restoring: those act on artifacts that are hidden from everyone.
type ArtifactRef struct {
	ID       string     `json:"id"`
	Title    string     `json:"title"`
	OwnerID  string     `json:"-"`
	Bucket   string     `json:"-"`
	Status   string     `json:"status"`
	DeleteAt *time.Time `json:"delete_at,omitempty"`
}

const artifactRefCols = `id, title, owner_id, bucket, status, delete_at`

func scanArtifactRef(row pgx.Row) (ArtifactRef, error) {
	var a ArtifactRef
	err := row.Scan(&a.ID, &a.Title, &a.OwnerID, &a.Bucket, &a.Status, &a.DeleteAt)
	return a, notFound(err)
}

// ArtifactToDelete returns an active or pending artifact by id. One being
// deleted (or gone) is ErrNotFound.
func (s *Store) ArtifactToDelete(ctx context.Context, id string) (ArtifactRef, error) {
	return scanArtifactRef(s.Pool.QueryRow(ctx, `SELECT `+artifactRefCols+` FROM artifacts
		WHERE id::text = $1 AND status IN ('active', 'pending_delete')`, id))
}

// ScheduleArtifactDeletion makes an active artifact pending deletion at
// deleteAt, requested by byID. One that is not active is ErrNotFound.
func (s *Store) ScheduleArtifactDeletion(ctx context.Context, id, byID string, deleteAt time.Time) (ArtifactRef, error) {
	return scanArtifactRef(s.Pool.QueryRow(ctx, `UPDATE artifacts SET status = 'pending_delete', delete_at = $2,
			deleted_by = NULLIF($3, '')::uuid, deletion_requested_at = now()
		WHERE id = $1 AND status = 'active' RETURNING `+artifactRefCols, id, deleteAt, byID))
}

// RestoreArtifact cancels a pending deletion: the artifact is active again
// with its versions, files and grants. An active one is
// ErrArtifactNotPending; one being deleted, or gone, ErrNotFound.
func (s *Store) RestoreArtifact(ctx context.Context, id string) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE artifacts SET status = 'active', delete_at = NULL, deleted_by = NULL, deletion_requested_at = NULL
		WHERE id = $1 AND status = 'pending_delete'`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var active bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM artifacts WHERE id = $1 AND status = 'active')`, id).Scan(&active); err != nil {
		return err
	}
	if active {
		return ErrArtifactNotPending
	}
	return ErrNotFound
}

// PendingArtifact is an artifact waiting to be deleted, as its owner sees
// it.
type PendingArtifact struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Version     int       `json:"version"`
	DeleteAt    time.Time `json:"delete_at"`
	RequestedAt time.Time `json:"deletion_requested_at"`
	// DeletedBy is the handle of who asked for the deletion.
	DeletedBy *string `json:"deleted_by"`
}

// PendingArtifactDeletions lists the artifacts ownerID owns that are
// pending deletion, soonest first.
func (s *Store) PendingArtifactDeletions(ctx context.Context, ownerID string) ([]PendingArtifact, error) {
	rows, err := s.Pool.Query(ctx, `SELECT x.id, x.title, x.description, x.version, x.delete_at, COALESCE(x.deletion_requested_at, x.updated_at),
			(SELECT handle FROM members WHERE id = x.deleted_by)
		FROM artifacts x WHERE x.owner_id = $1 AND x.status = 'pending_delete' ORDER BY x.delete_at, lower(x.title), x.id`, ownerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PendingArtifact, error) {
		var p PendingArtifact
		err := row.Scan(&p.ID, &p.Title, &p.Description, &p.Version, &p.DeleteAt, &p.RequestedAt, &p.DeletedBy)
		return p, err
	})
}

// BeginDueArtifactDeletions marks every pending artifact whose delete_at is
// at or before now as deleting, and returns them. From then on it cannot be
// restored.
func (s *Store) BeginDueArtifactDeletions(ctx context.Context, now time.Time) ([]ArtifactRef, error) {
	rows, err := s.Pool.Query(ctx, `UPDATE artifacts SET status = 'deleting'
		WHERE status = 'pending_delete' AND delete_at <= $1 RETURNING `+artifactRefCols, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ArtifactRef, error) { return scanArtifactRef(r) })
}

// ArtifactsDeleting lists the artifacts being deleted, oldest deadline
// first.
func (s *Store) ArtifactsDeleting(ctx context.Context) ([]ArtifactRef, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+artifactRefCols+` FROM artifacts WHERE status = 'deleting' ORDER BY delete_at, id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ArtifactRef, error) { return scanArtifactRef(r) })
}

// FinishArtifactDeletion removes a deleting artifact's rows: its versions,
// files and grants go with it (ON DELETE CASCADE). Its objects and bucket
// must already be gone.
func (s *Store) FinishArtifactDeletion(ctx context.Context, id string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM artifacts WHERE id = $1 AND status = 'deleting'`, id)
	return err
}
