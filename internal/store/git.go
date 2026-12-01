package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Kolonnade/Agora/internal/gitstatus"
)

// RoomRepo is the git repository a room is linked to (0034): its remote
// in normalized form (host/owner/repo, no credentials), default branch and
// display name. URL is the remote's web page.
type RoomRepo struct {
	Remote string `json:"remote"`
	Branch string `json:"branch"`
	Name   string `json:"name,omitempty"`
	URL    string `json:"url"`
}

type repoCols struct{ remote, branch, name *string }

func (c repoCols) repo() *RoomRepo {
	if c.remote == nil || *c.remote == "" {
		return nil
	}
	r := &RoomRepo{Remote: *c.remote, Branch: "main", URL: gitstatus.WebURL(*c.remote)}
	if c.branch != nil && *c.branch != "" {
		r.Branch = *c.branch
	}
	if c.name != nil {
		r.Name = *c.name
	}
	return r
}

// SetRoomRepo links a room to a repository, or unlinks it (nil). The
// remote and branch must already be checked (gitstatus.NormalizeRemote,
// gitstatus.ValidBranch). Snapshots of another remote, and refresh
// requests, are dropped.
func (s *Store) SetRoomRepo(ctx context.Context, roomID string, repo *RoomRepo) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var remote, branch, name any
		if repo != nil {
			remote, branch, name = repo.Remote, repo.Branch, repo.Name
		}
		var slug, n, topic string
		err := tx.QueryRow(ctx, `UPDATE rooms SET repo_remote = $2, repo_branch = $3, repo_name = NULLIF($4, ''), updated_at = now()
			WHERE id = $1 AND status = 'active' RETURNING slug, name, topic`, roomID, remote, branch, name).Scan(&slug, &n, &topic)
		if err != nil {
			return notFound(err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM room_git_snapshots WHERE room_id = $1 AND remote IS DISTINCT FROM $2`, roomID, remote); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM room_git_requests WHERE room_id = $1`, roomID); err != nil {
			return err
		}
		var out *RoomRepo
		if repo != nil {
			out = &RoomRepo{Remote: repo.Remote, Branch: repo.Branch, Name: repo.Name, URL: gitstatus.WebURL(repo.Remote)}
		}
		_, err = emit(ctx, tx, roomID, "", "room.updated", map[string]any{"room": slug, "name": n, "topic": topic, "repo": out})
		return err
	})
}

// SetRoomProjectPath sets a room's project folder (0128); "" clears it.
// The room's repository is the folder's (AdoptProjectRepo), so a new
// folder clears it until a runner reports the new one.
func (s *Store) SetRoomProjectPath(ctx context.Context, roomID, path string) error {
	var cur string
	if err := s.Pool.QueryRow(ctx, `SELECT project_path FROM rooms WHERE id = $1`, roomID).Scan(&cur); err != nil {
		return notFound(err)
	}
	if cur != path {
		if err := s.SetRoomRepo(ctx, roomID, nil); err != nil {
			return err
		}
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		var slug, n, topic string
		err := tx.QueryRow(ctx, `UPDATE rooms SET project_path = $2, updated_at = now()
			WHERE id = $1 AND status = 'active' RETURNING slug, name, topic`, roomID, path).Scan(&slug, &n, &topic)
		if err != nil {
			return notFound(err)
		}
		_, err = emit(ctx, tx, roomID, "", "room.updated", map[string]any{"room": slug, "name": n, "topic": topic, "project_path": path})
		return err
	})
}

// GitReport is one checkout's summary as kolo sent it.
type GitReport struct {
	RoomID   string
	MemberID string
	// Checkout is an opaque id made on the member's machine.
	Checkout string
	// Source is runner, cli or mcp.
	Source  string
	Summary gitstatus.Summary
}

// MaxCheckouts is how many checkouts one member keeps in a room; the
// least recently reported go first.
const MaxCheckouts = 5

// ReportGit stores a checkout's summary as the latest snapshot, keeping
// the one before it when it changed, and tells the room (room.git). It
// reports whether the summary changed.
func (s *Store) ReportGit(ctx context.Context, g GitReport) (bool, error) {
	g.Summary.Clamp()
	b, err := json.Marshal(g.Summary)
	if err != nil {
		return false, err
	}
	hash := g.Summary.Hash()
	var changed bool
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var last *time.Time
		err := tx.QueryRow(ctx, `SELECT reported_at FROM room_git_snapshots WHERE room_id = $1 AND member_id = $2 AND checkout = $3 FOR UPDATE`,
			g.RoomID, g.MemberID, g.Checkout).Scan(&last)
		if err != nil && err != pgx.ErrNoRows {
			return err
		}
		err = tx.QueryRow(ctx, `INSERT INTO room_git_snapshots (room_id, member_id, checkout, remote, source, summary, hash)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (room_id, member_id, checkout) DO UPDATE SET
				prev = CASE WHEN room_git_snapshots.hash <> EXCLUDED.hash THEN room_git_snapshots.summary ELSE room_git_snapshots.prev END,
				changed_at = CASE WHEN room_git_snapshots.hash <> EXCLUDED.hash THEN now() ELSE room_git_snapshots.changed_at END,
				summary = EXCLUDED.summary, hash = EXCLUDED.hash, remote = EXCLUDED.remote, source = EXCLUDED.source, reported_at = now()
			RETURNING changed_at = reported_at`,
			g.RoomID, g.MemberID, g.Checkout, g.Summary.Remote, g.Source, b, hash).Scan(&changed)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM room_git_snapshots WHERE room_id = $1 AND member_id = $2 AND checkout NOT IN (
			SELECT checkout FROM room_git_snapshots WHERE room_id = $1 AND member_id = $2 ORDER BY reported_at DESC LIMIT $3)`,
			g.RoomID, g.MemberID, MaxCheckouts); err != nil {
			return err
		}
		// The room is told when something changed, or when an unchanged
		// snapshot was refreshed after a while (its "updated" time moves).
		if !changed && last != nil && time.Since(*last) < time.Minute {
			return nil
		}
		var slug, handle string
		if err := tx.QueryRow(ctx, `SELECT r.slug, m.handle FROM rooms r, members m WHERE r.id = $1 AND m.id = $2`, g.RoomID, g.MemberID).Scan(&slug, &handle); err != nil {
			return err
		}
		_, err = emit(ctx, tx, g.RoomID, "", "room.git", map[string]any{
			"room": slug, "member": map[string]string{"id": g.MemberID, "handle": handle}, "checkout": g.Checkout, "changed": changed})
		return err
	})
	return changed, err
}

// GitSnapshot is the latest summary of one member's checkout.
type GitSnapshot struct {
	Member     Author             `json:"member"`
	Checkout   string             `json:"checkout"`
	Source     string             `json:"source"`
	Summary    gitstatus.Summary  `json:"summary"`
	Prev       *gitstatus.Summary `json:"prev,omitempty"`
	ReportedAt time.Time          `json:"reported_at"`
	ChangedAt  time.Time          `json:"changed_at"`
	// RunnerOnline is, for an agent, whether its owner has a runner online
	// for its runtime (nil for a person).
	RunnerOnline *bool `json:"runner_online,omitempty"`
	// Stale is set by the caller: the snapshot is old, or its runner is
	// offline.
	Stale bool `json:"stale"`
}

// GitSnapshots lists the snapshots of remote in a room, of members still
// in it, most recently reported first.
func (s *Store) GitSnapshots(ctx context.Context, roomID, remote string) ([]GitSnapshot, error) {
	rows, err := s.Pool.Query(ctx, `SELECT m.id, m.handle, m.name, `+avatarExpr("m")+`, m.kind, x.checkout, x.source, x.summary, x.prev,
			x.reported_at, x.changed_at, CASE WHEN g.member_id IS NULL THEN NULL ELSE `+runnerOnlineSQL("m.owner_id", "g.runtime", "g.runner_key_id")+` END
		FROM room_git_snapshots x
		JOIN members m ON m.id = x.member_id
		JOIN room_members rm ON rm.room_id = x.room_id AND rm.member_id = x.member_id
		LEFT JOIN agents g ON g.member_id = m.id
		WHERE x.room_id = $1 AND x.remote = $2
		ORDER BY x.reported_at DESC`, roomID, remote)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (GitSnapshot, error) {
		var g GitSnapshot
		var sum, prev []byte
		err := r.Scan(&g.Member.ID, &g.Member.Handle, &g.Member.Name, &g.Member.Avatar, &g.Member.Kind, &g.Checkout, &g.Source, &sum, &prev,
			&g.ReportedAt, &g.ChangedAt, &g.RunnerOnline)
		if err != nil {
			return g, err
		}
		if err := json.Unmarshal(sum, &g.Summary); err != nil {
			return g, err
		}
		g.Summary.Clamp()
		if len(prev) > 0 {
			var p gitstatus.Summary
			if json.Unmarshal(prev, &p) == nil {
				p.Clamp()
				g.Prev = &p
			}
		}
		return g, nil
	})
}

// RequestGitRefresh asks the runners of the room's agents for fresh
// snapshots: one request per owner of an active agent in the room, unless
// that owner was asked in the last minute. It returns how many owners
// were asked.
func (s *Store) RequestGitRefresh(ctx context.Context, roomID, by string) (int, error) {
	var n int
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM room_git_requests WHERE created_at < now() - interval '1 hour'`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO room_git_requests (room_id, owner_id, requested_by)
			SELECT DISTINCT $1::uuid, m.owner_id, $2::uuid FROM room_members rm
			JOIN members m ON m.id = rm.member_id AND m.kind = 'agent' AND m.status = 'active' AND m.owner_id IS NOT NULL
			WHERE rm.room_id = $1
			  AND NOT EXISTS (SELECT 1 FROM room_git_requests q WHERE q.room_id = $1 AND q.owner_id = m.owner_id
				AND q.created_at > now() - interval '1 minute')`, roomID, by)
		if err != nil {
			return err
		}
		n = int(tag.RowsAffected())
		return nil
	})
	return n, err
}

// GitRequest is a refresh request handed to a runner: report for these
// agents in this room.
type GitRequest struct {
	ID       string
	RoomID   string
	RoomSlug string
	RoomName string
	Repo     *RoomRepo
	Agents   []Author
}

// GitRequestTTL is how long an unclaimed refresh request waits.
const GitRequestTTL = 2 * time.Minute

// ClaimGitRequest hands the oldest open refresh request for ownerID's
// agents to a runner, or nil.
func (s *Store) ClaimGitRequest(ctx context.Context, ownerID string) (*GitRequest, error) {
	var q GitRequest
	err := s.Pool.QueryRow(ctx, `UPDATE room_git_requests SET claimed_at = now() WHERE id = (
			SELECT q.id FROM room_git_requests q JOIN rooms r ON r.id = q.room_id AND r.status = 'active' AND r.retired_at IS NULL AND r.repo_remote IS NOT NULL
			WHERE q.owner_id = $1 AND q.claimed_at IS NULL AND q.created_at > now() - make_interval(secs => $2)
			ORDER BY q.created_at LIMIT 1 FOR UPDATE OF q SKIP LOCKED)
		RETURNING id, room_id`, ownerID, GitRequestTTL.Seconds()).Scan(&q.ID, &q.RoomID)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var repo repoCols
	if err := s.Pool.QueryRow(ctx, `SELECT slug, name, repo_remote, repo_branch, repo_name FROM rooms WHERE id = $1`, q.RoomID).
		Scan(&q.RoomSlug, &q.RoomName, &repo.remote, &repo.branch, &repo.name); err != nil {
		return nil, err
	}
	q.Repo = repo.repo()
	rows, err := s.Pool.Query(ctx, `SELECT m.id, m.handle, m.name, m.kind FROM room_members rm
		JOIN members m ON m.id = rm.member_id AND m.kind = 'agent' AND m.status = 'active' AND m.owner_id = $2
		WHERE rm.room_id = $1 ORDER BY m.handle`, q.RoomID, ownerID)
	if err != nil {
		return nil, err
	}
	q.Agents, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Author, error) {
		var a Author
		err := r.Scan(&a.ID, &a.Handle, &a.Name, &a.Kind)
		return a, err
	})
	if err != nil {
		return nil, err
	}
	if q.Repo == nil || len(q.Agents) == 0 {
		return nil, nil
	}
	return &q, nil
}

// OwnAgentInRoom finds, for a runner reporting git status, the active
// room (by slug or id) and the agent (by handle or id) of ownerID in it.
// The owner need not be in the room. ErrNotFound when any of that fails.
// AdoptProjectRepo makes remote (with its default branch) the repository
// of a room with a project folder (0128), when it isn't already: a runner
// found the folder is a checkout of it. It reports the room's repository
// after, and false for a room without a project folder.
func (s *Store) AdoptProjectRepo(ctx context.Context, roomID, remote, branch string) (*RoomRepo, bool, error) {
	var path string
	var rc repoCols
	err := s.Pool.QueryRow(ctx, `SELECT project_path, repo_remote, repo_branch, repo_name FROM rooms WHERE id = $1`, roomID).
		Scan(&path, &rc.remote, &rc.branch, &rc.name)
	if err != nil {
		return nil, false, notFound(err)
	}
	if path == "" {
		return rc.repo(), false, nil
	}
	if cur := rc.repo(); cur != nil && cur.Remote == remote && (branch == "" || cur.Branch == branch) {
		return cur, true, nil
	}
	if branch == "" {
		branch = "main"
	}
	repo := &RoomRepo{Remote: remote, Branch: branch}
	if err := s.SetRoomRepo(ctx, roomID, repo); err != nil {
		return nil, true, err
	}
	repo.URL = gitstatus.WebURL(remote)
	return repo, true, nil
}

func (s *Store) OwnAgentInRoom(ctx context.Context, roomRef, agentRef, ownerID string) (roomID, agentID string, repo *RoomRepo, retired bool, err error) {
	var rc repoCols
	var retiredAt *time.Time
	err = s.Pool.QueryRow(ctx, `SELECT r.id, m.id, r.repo_remote, r.repo_branch, r.repo_name, r.retired_at FROM rooms r
		JOIN room_members rm ON rm.room_id = r.id
		JOIN members m ON m.id = rm.member_id AND m.kind = 'agent' AND m.status = 'active' AND m.owner_id = $3
		WHERE r.status = 'active' AND (r.slug = $1 OR r.id::text = $1) AND (m.handle = $2 OR m.id::text = $2)`,
		roomRef, agentRef, ownerID).Scan(&roomID, &agentID, &rc.remote, &rc.branch, &rc.name, &retiredAt)
	return roomID, agentID, rc.repo(), retiredAt != nil, notFound(err)
}
