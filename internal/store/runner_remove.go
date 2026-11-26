package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/jackc/pgx/v5"
)

// Removing a runner (0088). A runner removes itself with its own key (kolo
// runner disconnect): RemoveRunner forgets it at once. Its owner removes one
// from the web or with kolo runner remove: RemoveRunnerByOwner forgets an
// offline runner at once, and asks an online one to remove itself
// (runners.remove_requested_at), so its service is unloaded before its key
// is revoked and launchd or systemd doesn't restart it against a 401.
//
// Forgetting deletes the runners row, which unpins the agents pinned to it
// (agents.runner_key_id) and clears the home runner of the pipeline tasks
// whose worktree was there (both ON DELETE SET NULL), and revokes the key
// when it is a runner key (agents:run and nothing else). A person's own key
// that a runner used is never revoked here.

// RemoveGrace is how long an online runner asked to remove itself has to
// do so before Agora forgets it and revokes its key anyway.
const RemoveGrace = 30 * time.Minute

// RemovedRunner is what removing a runner did, or would do (dry run).
type RemovedRunner struct {
	KeyID    string `json:"key_id"`
	KeyLabel string `json:"key_label"`
	// Name is the runner's name (or hostname); "" when Agora had no runner
	// on the key.
	Name string `json:"name"`
	// Removed: there was a runner to forget (or, Pending, to ask).
	Removed bool `json:"removed"`
	// Pending: the runner was online, so it was asked to remove itself at
	// its next heartbeat; until then it claims nothing and is not listed.
	Pending bool `json:"pending"`
	// RunnerKey: the key is a runner key, so it is (or would be) revoked;
	// KeyRevoked: it is revoked now, by this or before (in a dry run: it
	// would be).
	RunnerKey  bool `json:"runner_key"`
	KeyRevoked bool `json:"key_revoked"`
	// Unpinned are the handles of the agents pinned to it, which any of
	// the owner's runners may now run.
	Unpinned []string `json:"unpinned"`
	// Tasks are the active pipeline tasks whose worktree was on it.
	Tasks []RunnerTask `json:"tasks"`
	// Changed: this call forgot, asked or revoked something.
	Changed bool `json:"-"`
}

// IsRunnerKey reports whether scopes are a runner key's: agents:run only.
func IsRunnerKey(scopes []string) bool {
	return len(scopes) == 1 && scopes[0] == string(authz.AgentsRun)
}

var errDryRun = errors.New("dry run")

// RemoveRunner forgets memberID's runner on keyID and revokes the key if it
// is a runner key. With dry it changes nothing and says what it would do.
// ErrNotFound when the key is not memberID's, or when it is a live key of
// another kind with no runner on it. Removing again is not an error: the
// result says nothing was there.
func (s *Store) RemoveRunner(ctx context.Context, memberID, keyID string, dry bool) (RemovedRunner, error) {
	var out RemovedRunner
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var err error
		out, err = s.removeRunner(ctx, tx, memberID, keyID, dry, false)
		return err
	})
	if errors.Is(err, errDryRun) {
		err = nil
	}
	return out, err
}

// RemoveRunnerByOwner is Remove on the web, or kolo runner remove: an
// offline runner is forgotten at once, an online one asked to remove
// itself (Pending).
func (s *Store) RemoveRunnerByOwner(ctx context.Context, memberID, keyID string) (RemovedRunner, error) {
	var out RemovedRunner
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var err error
		out, err = s.removeRunner(ctx, tx, memberID, keyID, false, true)
		return err
	})
	return out, err
}

func (s *Store) removeRunner(ctx context.Context, tx pgx.Tx, memberID, keyID string, dry, ask bool) (RemovedRunner, error) {
	out := RemovedRunner{KeyID: keyID, Unpinned: []string{}, Tasks: []RunnerTask{}}
	var scopes []string
	var revoked bool
	err := tx.QueryRow(ctx, `SELECT label, scopes, revoked_at IS NOT NULL FROM api_keys WHERE id = $1 AND member_id = $2 FOR UPDATE`,
		keyID, memberID).Scan(&out.KeyLabel, &scopes, &revoked)
	if err != nil {
		return out, notFound(err)
	}
	out.RunnerKey = IsRunnerKey(scopes)
	out.KeyRevoked = revoked
	var name, host string
	var online, asked bool
	err = tx.QueryRow(ctx, `SELECT name, hostname, seen_at > now() - interval '`+strconv.Itoa(int(RunnerFresh.Seconds()))+` seconds',
		remove_requested_at IS NOT NULL FROM runners WHERE key_id = $1 FOR UPDATE`, keyID).Scan(&name, &host, &online, &asked)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if !out.RunnerKey && !revoked {
			return out, ErrNotFound
		}
	case err != nil:
		return out, err
	default:
		out.Removed = true
		out.Name = name
		if out.Name == "" {
			out.Name = host
		}
	}
	if out.Removed {
		rows, err := tx.Query(ctx, `SELECT m.handle FROM agents g JOIN members m ON m.id = g.member_id
			WHERE g.runner_key_id = $1 ORDER BY m.handle`, keyID)
		if err != nil {
			return out, err
		}
		hs, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return out, err
		}
		out.Unpinned = append(out.Unpinned, hs...)
		ts, err := s.tasksWhere(ctx, tx, `t.pipeline_runner_id = $1 AND t.status NOT IN ('done', 'cancelled')`, keyID)
		if err != nil {
			return out, err
		}
		for _, t := range ts {
			out.Tasks = append(out.Tasks, RunnerTask{ID: t.ID, Title: t.Title, Status: t.Status, Team: t.Team, Room: t.Room, MessageID: t.MessageID})
		}
		slices.Sort(out.Unpinned)
	}
	if ask && out.Removed && online && !revoked {
		// Online: ask it to remove itself, so its service is gone before
		// its key is. It leaves the list, and its agents and tasks are
		// free for the owner's other runners, at once.
		out.Pending = true
		out.KeyRevoked = false
		if dry {
			return out, errDryRun
		}
		out.Changed = !asked
		if _, err := tx.Exec(ctx, `UPDATE runners SET remove_requested_at = COALESCE(remove_requested_at, now()) WHERE key_id = $1`, keyID); err != nil {
			return out, err
		}
		if _, err := tx.Exec(ctx, `UPDATE agents SET runner_key_id = NULL WHERE runner_key_id = $1`, keyID); err != nil {
			return out, err
		}
		if _, err := tx.Exec(ctx, `UPDATE tasks SET pipeline_runner_id = NULL WHERE pipeline_runner_id = $1`, keyID); err != nil {
			return out, err
		}
		return out, nil
	}
	if out.RunnerKey && !revoked {
		out.KeyRevoked = true
	}
	if dry {
		return out, errDryRun
	}
	out.Changed = out.Removed || (out.RunnerKey && !revoked)
	if out.Removed {
		if _, err := tx.Exec(ctx, `DELETE FROM runners WHERE key_id = $1`, keyID); err != nil {
			return out, err
		}
	}
	if out.RunnerKey && !revoked {
		if _, err := tx.Exec(ctx, `UPDATE api_keys SET revoked_at = now() WHERE id = $1`, keyID); err != nil {
			return out, err
		}
	}
	return out, nil
}

// RunnerRemoveRequested reports whether the runner on keyID was asked to
// remove itself.
func (s *Store) RunnerRemoveRequested(ctx context.Context, keyID string) (bool, error) {
	var asked bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runners WHERE key_id = $1 AND remove_requested_at IS NOT NULL)`, keyID).Scan(&asked)
	return asked, err
}

// RunnerClaimSeen marks the runner seen as it claims (a claim is proof of
// life, 0118) and reports whether its owner asked it to remove itself.
// A runner that has not yet sent a heartbeat has no row and is not marked.
func (s *Store) RunnerClaimSeen(ctx context.Context, keyID string) (bool, error) {
	var asked bool
	err := s.Pool.QueryRow(ctx, `UPDATE runners SET seen_at = now() WHERE key_id = $1 RETURNING remove_requested_at IS NOT NULL`, keyID).Scan(&asked)
	if err == pgx.ErrNoRows {
		return false, nil
	}
	return asked, err
}

// finishRemovals forgets memberID's runners that were asked to remove
// themselves and went offline instead, or did not within RemoveGrace (a
// kolo from before 0088), revoking their runner keys.
func (s *Store) finishRemovals(ctx context.Context, memberID string) error {
	rows, err := s.Pool.Query(ctx, `SELECT key_id::text FROM runners WHERE member_id = $1 AND remove_requested_at IS NOT NULL
		AND (seen_at < now() - interval '`+strconv.Itoa(int(RunnerFresh.Seconds()))+` seconds'
		  OR remove_requested_at < now() - interval '`+strconv.Itoa(int(RemoveGrace.Seconds()))+` seconds')`, memberID)
	if err != nil {
		return err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, k := range keys {
		if _, err := s.RemoveRunner(ctx, memberID, k, false); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}
