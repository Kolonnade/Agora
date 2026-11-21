package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// RetireRooms runs one pass of automatic retirement (0024), at now: a work
// room whose team retires them (retire_after_days), whose tasks are all
// done or cancelled and that has been quiet that long, is retired (archived,
// read-only and kept). Nothing is deleted.
func (s *Server) RetireRooms(ctx context.Context, now time.Time) {
	cs, err := s.Store.RoomsToRetire(ctx, now)
	if err != nil {
		s.Log.Error("rooms to retire", "err", err)
		return
	}
	for _, c := range cs {
		what := fmt.Sprintf("The %d tasks this work room was opened for are", c.Tasks)
		if c.Tasks == 1 {
			what = "The task this work room was opened for is"
		}
		days := fmt.Sprintf("%d days", c.Days)
		if c.Days == 1 {
			days = "a day"
		}
		body := fmt.Sprintf("**Retired automatically.** %s done or cancelled, and it has been quiet for %s (team %s retires finished work rooms then). It is now archived and read-only: no new messages, files, pins or tasks, and no agent runs. It stays here, and can still be read, searched and downloaded from. Its owner can un-retire it.",
			what, days, c.TeamSlug)
		notice := store.Post{AuthorID: c.OwnerID, KeyLabel: store.RetireLabel, Body: body}
		if _, err := s.Store.RetireRoom(ctx, c.RoomID, "", notice); err != nil {
			if !errors.Is(err, store.ErrRetired) {
				s.Log.Error("auto-retire room", "room", c.Slug, "err", err)
			}
			continue
		}
		s.Store.Audit(ctx, c.OwnerID, "", store.RetireLabel, "room.retire", c.RoomID, c.Slug+" (automatic)")
		s.Log.Info("room retired automatically", "room", c.Slug, "team", c.TeamSlug)
	}
}
