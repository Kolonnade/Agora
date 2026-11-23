package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	pstore "github.com/Kolonnade/Poikile/store"

	"github.com/Kolonnade/Agora/internal/store"
)

// RemindBefore is how long before a pending room is deleted its owner gets
// the reminder in their inbox.
const RemindBefore = 24 * time.Hour

// RemindDeletions runs one pass of deletion reminders (0032), at now: the
// owner of each room deleted within RemindBefore gets one inbox item
// (reason deletion).
func (s *Server) RemindDeletions(ctx context.Context, now time.Time) {
	rooms, err := s.Store.RoomsToRemind(ctx, now, RemindBefore)
	if err != nil {
		s.Log.Error("rooms to remind", "err", err)
		return
	}
	for _, rm := range rooms {
		sent, err := s.Store.RemindDeletion(ctx, rm.ID)
		if err != nil {
			s.Log.Error("remind room deletion", "room", rm.Slug, "err", err)
			continue
		}
		if sent {
			s.Log.Info("reminded owner of room deletion", "room", rm.Slug, "delete_at", rm.DeleteAt)
		}
	}
}

// BeginDueDeletions runs one pass of the cleanup job (0032), at now: each
// room pending deletion whose delete_at has passed is marked deleting, and
// DeleteRooms then removes its files, bucket and rows. A room that fails is
// tried again on the next pass.
func (s *Server) BeginDueDeletions(ctx context.Context, now time.Time) {
	rooms, err := s.Store.RoomsDueDeletion(ctx, now)
	if err != nil {
		s.Log.Error("rooms due deletion", "err", err)
		return
	}
	for _, rm := range rooms {
		if err := s.Store.BeginRoomDeletion(ctx, rm.ID); err != nil {
			s.Log.Error("begin room deletion", "room", rm.Slug, "err", err)
			continue
		}
		s.Log.Info("room due deletion", "room", rm.Slug, "delete_at", rm.DeleteAt)
	}
}

// DeleteArtifacts runs one pass of artifact deletion (0077), at now: each
// artifact pending deletion whose delete_at has passed is marked deleting
// (it can no longer be restored), and every artifact being deleted loses
// every object its versions recorded, then its bucket, then its rows, and
// the deletion goes in its owner's audit log. An artifact that fails is
// logged and tried again on the next pass; the others go on.
func (s *Server) DeleteArtifacts(ctx context.Context, now time.Time) {
	due, err := s.Store.BeginDueArtifactDeletions(ctx, now)
	if err != nil {
		s.Log.Error("artifacts due deletion", "err", err)
	}
	for _, a := range due {
		s.Log.Info("artifact due deletion", "artifact", a.ID, "delete_at", a.DeleteAt)
	}
	list, err := s.Store.ArtifactsDeleting(ctx)
	if err != nil {
		s.Log.Error("artifacts deleting", "err", err)
		return
	}
	for _, a := range list {
		if err := s.deleteArtifact(ctx, a); err != nil {
			if errors.Is(err, pstore.ErrBucketNotEmpty) {
				// Every object artifact_files names is gone, but the bucket
				// still holds one it doesn't: most likely left by a create
				// or update whose cleanup failed (0075). The artifact stays
				// 'deleting' and is tried again every pass; remove the
				// stray object by hand.
				s.Log.Error("delete artifact: its bucket still holds objects no version records; remove them by hand (retried every pass)",
					"artifact", a.ID, "bucket", a.Bucket, "err", err)
				continue
			}
			s.Log.Error("delete artifact", "artifact", a.ID, "bucket", a.Bucket, "err", err)
			continue
		}
		s.Store.Audit(ctx, a.OwnerID, "", store.DeletionLabel, "artifact.deleted", "", a.ID+" ("+a.Title+")")
		s.Log.Info("artifact deleted", "artifact", a.ID, "bucket", a.Bucket)
	}
}

// deleteArtifact removes every object an artifact's versions recorded,
// then its bucket, then its rows. Each step is idempotent, so a failed
// artifact resumes where it stopped.
func (s *Server) deleteArtifact(ctx context.Context, a store.ArtifactRef) error {
	keys, err := s.Store.ArtifactObjectKeys(ctx, a.ID)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if err := s.Assets.DeleteObject(ctx, a.Bucket, k); err != nil {
			return fmt.Errorf("object %s: %w", k, err)
		}
	}
	if err := s.Assets.DeleteBucket(ctx, a.Bucket); err != nil {
		return fmt.Errorf("bucket: %w", err)
	}
	return s.Store.FinishArtifactDeletion(ctx, a.ID)
}
