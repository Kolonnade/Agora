package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// LatestRelease is what the last good update check found (0204).
type LatestRelease struct {
	Version  string // "" until a check has succeeded
	NotesURL string
}

// ClaimUpdateCheck reports whether this process should check for a new
// release now: true at most once per every, across restarts and processes.
func (s *Store) ClaimUpdateCheck(ctx context.Context, every time.Duration) (bool, error) {
	now := s.now()
	tag, err := s.Pool.Exec(ctx, `INSERT INTO update_check (checked_at) VALUES ($1)
		ON CONFLICT (only_row) DO UPDATE SET checked_at = $1 WHERE update_check.checked_at <= $2`, now, now.Add(-every))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// RetryUpdateCheck makes the next check due at the given time.
func (s *Store) RetryUpdateCheck(ctx context.Context, at time.Time, every time.Duration) error {
	_, err := s.Pool.Exec(ctx, `UPDATE update_check SET checked_at = $1`, at.Add(-every))
	return err
}

// SaveLatestRelease records what a check found.
func (s *Store) SaveLatestRelease(ctx context.Context, r LatestRelease) error {
	_, err := s.Pool.Exec(ctx, `UPDATE update_check SET latest = $1, notes_url = $2`, r.Version, r.NotesURL)
	return err
}

// LatestRelease returns what the last good check found; zero before one.
func (s *Store) LatestRelease(ctx context.Context) (LatestRelease, error) {
	var r LatestRelease
	err := s.Pool.QueryRow(ctx, `SELECT latest, notes_url FROM update_check`).Scan(&r.Version, &r.NotesURL)
	if errors.Is(err, pgx.ErrNoRows) {
		return LatestRelease{}, nil
	}
	return r, err
}
