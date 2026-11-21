package server

import (
	"context"
	"time"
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
