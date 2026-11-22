package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Kolonnade/Agora/internal/sessionaction"
)

// Interactive sessions (0035): a person's Claude Code (or Codex, OpenCode)
// session running kolo mcp reports presence with heartbeats, publishes its
// named actions, and takes action requests from the rooms linked to the
// git repository it runs in.

// ErrNotSessionOwner: only the session's owner may do that.
var ErrNotSessionOwner = errors.New("store: not the session's owner")

// SessionOffline is how long a session may go without a heartbeat before
// it is shown offline: three missed 30-second heartbeats, and some slack.
const SessionOffline = 100 * time.Second

// SessionForget is how long an offline session is kept.
const SessionForget = 24 * time.Hour

// Request time limits: awaiting a person's approval, waiting to be
// delivered to the session, and delivered but not finished.
const (
	RequestApprovalTTL  = time.Hour
	RequestPendingTTL   = 15 * time.Minute
	RequestDeliveredTTL = 70 * time.Minute
)

// LiveSession is one session as rooms see it. It never holds a path, a
// hostname or a username.
type LiveSession struct {
	ID    string `json:"id"`
	Owner Author `json:"owner"`
	// Label is the key's label; Mention is @handle/label.
	Label          string                 `json:"label"`
	Mention        string                 `json:"mention"`
	Harness        string                 `json:"harness"`
	HarnessVersion string                 `json:"harness_version,omitempty"`
	Remote         string                 `json:"remote,omitempty"`
	StartedAt      time.Time              `json:"started_at"`
	LastSeen       time.Time              `json:"last_seen"`
	Busy           bool                   `json:"busy"`
	Online         bool                   `json:"online"`
	Actions        []sessionaction.Public `json:"actions"`
	KeyID          string                 `json:"-"`
}

// Action returns the published action called name.
func (l LiveSession) Action(name string) (sessionaction.Public, bool) {
	for _, a := range l.Actions {
		if a.Name == name {
			return a, true
		}
	}
	return sessionaction.Public{}, false
}

var sessionCols = `s.id, m.id, m.handle, m.name, ` + avatarExpr("m") + `, m.kind, k.label, s.harness, s.harness_version, COALESCE(s.remote, ''),
	s.started_at, s.last_seen, s.busy, s.actions, s.key_id, s.last_seen > now() - make_interval(secs => ` + itoa(int64(SessionOffline/time.Second)) + `)`

const sessionFrom = ` FROM live_sessions s JOIN members m ON m.id = s.member_id JOIN api_keys k ON k.id = s.key_id `

func scanSession(row pgx.Row) (LiveSession, error) {
	var l LiveSession
	var acts []byte
	err := row.Scan(&l.ID, &l.Owner.ID, &l.Owner.Handle, &l.Owner.Name, &l.Owner.Avatar, &l.Owner.Kind, &l.Label, &l.Harness, &l.HarnessVersion,
		&l.Remote, &l.StartedAt, &l.LastSeen, &l.Busy, &acts, &l.KeyID, &l.Online)
	if err != nil {
		return l, err
	}
	l.Mention = "@" + l.Owner.Handle + "/" + l.Label
	if err := json.Unmarshal(acts, &l.Actions); err != nil || l.Actions == nil {
		l.Actions = []sessionaction.Public{}
	}
	return l, nil
}

func (s *Store) sessions(ctx context.Context, where string, args ...any) ([]LiveSession, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+sessionCols+sessionFrom+`WHERE k.revoked_at IS NULL AND m.status = 'active' AND `+where+
		` ORDER BY (s.last_seen > now() - make_interval(secs => `+itoa(int64(SessionOffline/time.Second))+`)) DESC, s.last_seen DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LiveSession{}
	for rows.Next() {
		l, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// SessionBeat is one heartbeat from kolo mcp.
type SessionBeat struct {
	MemberID, KeyID string
	Instance        string
	Harness         string
	HarnessVersion  string
	// Remote is normalized (host/owner/repo) or "".
	Remote    string
	StartedAt time.Time
	Busy      bool
	Actions   []sessionaction.Public
}

// SessionHeartbeat records a heartbeat, creating the session on the first.
// The rooms it shows in are told (room.session) when it appears, comes
// back online, or changes its status, remote or actions.
func (s *Store) SessionHeartbeat(ctx context.Context, b SessionBeat) (LiveSession, error) {
	acts, err := json.Marshal(b.Actions)
	if err != nil {
		return LiveSession{}, err
	}
	var id string
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var (
			busy, online bool
			remote       *string
			old          []byte
		)
		err := tx.QueryRow(ctx, `SELECT busy, remote, actions, last_seen > now() - make_interval(secs => `+itoa(int64(SessionOffline/time.Second))+`)
			FROM live_sessions WHERE key_id = $1 AND instance = $2 FOR UPDATE`, b.KeyID, b.Instance).Scan(&busy, &remote, &old, &online)
		isNew := err == pgx.ErrNoRows
		if err != nil && !isNew {
			return err
		}
		err = tx.QueryRow(ctx, `INSERT INTO live_sessions (member_id, key_id, instance, harness, harness_version, remote, started_at, busy, actions)
			VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), $7, $8, $9)
			ON CONFLICT (key_id, instance) DO UPDATE SET harness = EXCLUDED.harness, harness_version = EXCLUDED.harness_version,
				remote = EXCLUDED.remote, busy = EXCLUDED.busy, actions = EXCLUDED.actions, last_seen = now()
			RETURNING id`, b.MemberID, b.KeyID, b.Instance, b.Harness, b.HarnessVersion, b.Remote, b.StartedAt, b.Busy, acts).Scan(&id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM live_sessions WHERE last_seen < now() - make_interval(secs => $1)`, int64(SessionForget/time.Second)); err != nil {
			return err
		}
		oldRemote := ""
		if remote != nil {
			oldRemote = *remote
		}
		if !isNew && online && busy == b.Busy && oldRemote == b.Remote && jsonEqual(old, acts) {
			return nil
		}
		state := "online"
		if b.Busy {
			state = "busy"
		}
		rooms := []string{}
		if oldRemote != "" && oldRemote != b.Remote {
			// It left the rooms of its old remote.
			ids, err := matchingRooms(ctx, tx, id, oldRemote)
			if err != nil {
				return err
			}
			for _, r := range ids {
				if err := emitSession(ctx, tx, r, id, "gone"); err != nil {
					return err
				}
			}
		}
		if b.Remote != "" {
			if rooms, err = matchingRooms(ctx, tx, id, b.Remote); err != nil {
				return err
			}
		}
		for _, r := range rooms {
			if err := emitSession(ctx, tx, r, id, state); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return LiveSession{}, err
	}
	return s.SessionByID(ctx, id)
}

func jsonEqual(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return string(xa) == string(ya)
}

func emitSession(ctx context.Context, q querier, roomID, sessionID, state string) error {
	var slug string
	if err := q.QueryRow(ctx, `SELECT slug FROM rooms WHERE id = $1`, roomID).Scan(&slug); err != nil {
		return err
	}
	_, err := emit(ctx, q, roomID, "", "room.session", map[string]any{"room": slug, "session_id": sessionID, "state": state})
	return err
}

// matchingRooms are the rooms a session shows in: rooms linked to remote,
// that its owner is in and its key may reach.
func matchingRooms(ctx context.Context, q querier, sessionID, remote string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT r.id FROM live_sessions s JOIN api_keys k ON k.id = s.key_id
		JOIN rooms r ON r.repo_remote = $2 AND r.status = 'active'
		JOIN room_members rm ON rm.room_id = r.id AND rm.member_id = s.member_id
		WHERE s.id = $1 AND (k.room_ids IS NULL OR r.id = ANY(k.room_ids))`, sessionID, remote)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// EndSession removes a session (kolo mcp is stopping). Only the session's
// own key, or its owner, may.
func (s *Store) EndSession(ctx context.Context, id, memberID string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var remote *string
		err := tx.QueryRow(ctx, `SELECT remote FROM live_sessions WHERE id = $1 AND member_id = $2`, id, memberID).Scan(&remote)
		if err != nil {
			return notFound(err)
		}
		if remote != nil {
			rooms, err := matchingRooms(ctx, tx, id, *remote)
			if err != nil {
				return err
			}
			for _, r := range rooms {
				if err := emitSession(ctx, tx, r, id, "gone"); err != nil {
					return err
				}
			}
		}
		_, err = tx.Exec(ctx, `UPDATE session_requests SET status = 'timed_out', reason = 'the session ended', updated_at = now(), finished_at = now()
			WHERE session_id = $1 AND status IN ('awaiting_approval', 'pending', 'delivered')`, id)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM live_sessions WHERE id = $1`, id)
		return err
	})
}

// SessionByID is one session.
func (s *Store) SessionByID(ctx context.Context, id string) (LiveSession, error) {
	l, err := scanSession(s.Pool.QueryRow(ctx, `SELECT `+sessionCols+sessionFrom+`WHERE s.id = $1`, id))
	return l, notFound(err)
}

// SessionByMention is the newest session of @handle/label.
func (s *Store) SessionByMention(ctx context.Context, handle, label string) (LiveSession, error) {
	ls, err := s.sessions(ctx, `lower(m.handle) = lower($1) AND k.label = $2`, handle, label)
	if err != nil {
		return LiveSession{}, err
	}
	if len(ls) == 0 {
		return LiveSession{}, ErrNotFound
	}
	return ls[0], nil
}

// SessionsInRoom are the sessions a room shows: on its repository's
// remote, owned by one of its members, with a key that may reach it.
func (s *Store) SessionsInRoom(ctx context.Context, roomID string) ([]LiveSession, error) {
	return s.sessions(ctx, `s.remote IS NOT NULL AND EXISTS (SELECT 1 FROM rooms r JOIN room_members rm ON rm.room_id = r.id AND rm.member_id = s.member_id
		WHERE r.id = $1 AND r.repo_remote = s.remote AND r.status = 'active' AND (k.room_ids IS NULL OR r.id = ANY(k.room_ids)))`, roomID)
}

// SessionsOf are a person's own sessions.
func (s *Store) SessionsOf(ctx context.Context, memberID string) ([]LiveSession, error) {
	return s.sessions(ctx, `s.member_id = $1`, memberID)
}

// SessionsVisibleTo are the viewer's own sessions and those shown in the
// rooms they are in.
func (s *Store) SessionsVisibleTo(ctx context.Context, viewerID string) ([]LiveSession, error) {
	return s.sessions(ctx, `(s.member_id = $1 OR (s.remote IS NOT NULL AND EXISTS (SELECT 1 FROM rooms r
		JOIN room_members rm ON rm.room_id = r.id AND rm.member_id = s.member_id
		JOIN room_members me ON me.room_id = r.id AND me.member_id = $1
		WHERE r.repo_remote = s.remote AND r.status = 'active' AND (k.room_ids IS NULL OR r.id = ANY(k.room_ids)))))`, viewerID)
}

// SessionRoom is a room a session shows in.
type SessionRoom struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// SessionRooms are the rooms the session shows in; with viewerID, only
// those the viewer is in too.
func (s *Store) SessionRooms(ctx context.Context, sessionID, viewerID string) ([]SessionRoom, error) {
	rows, err := s.Pool.Query(ctx, `SELECT r.id, r.slug, r.name FROM live_sessions s JOIN api_keys k ON k.id = s.key_id
		JOIN rooms r ON r.repo_remote = s.remote AND r.status = 'active'
		JOIN room_members rm ON rm.room_id = r.id AND rm.member_id = s.member_id
		WHERE s.id = $1 AND (k.room_ids IS NULL OR r.id = ANY(k.room_ids))
		AND ($2 = '' OR EXISTS (SELECT 1 FROM room_members v WHERE v.room_id = r.id AND v.member_id = $2::uuid))
		ORDER BY r.slug`, sessionID, viewerID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SessionRoom, error) {
		var r SessionRoom
		return r, row.Scan(&r.ID, &r.Slug, &r.Name)
	})
	if out == nil {
		out = []SessionRoom{}
	}
	return out, err
}

// SessionRequest is one call of a session's action.
type SessionRequest struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	// Session is the session's @handle/label.
	Session string            `json:"session"`
	RoomID  string            `json:"room_id"`
	Room    string            `json:"room"`
	Action  string            `json:"action"`
	Kind    string            `json:"kind"`
	Args    map[string]string `json:"args"`
	Caller  Author            `json:"caller"`
	// CallerOwnerID is set when the caller is a hosted agent.
	CallerOwnerID string `json:"caller_owner_id,omitempty"`
	CallerLabel   string `json:"caller_label,omitempty"`
	Confirm       bool   `json:"confirm"`
	// Status: awaiting_approval, pending, delivered, ok, failed, refused,
	// timed_out.
	Status     string     `json:"status"`
	ApprovedBy string     `json:"approved_by,omitempty"`
	Reason     string     `json:"reason,omitempty"`
	Output     string     `json:"output,omitempty"`
	ExitCode   *int       `json:"exit_code,omitempty"`
	ThreadID   string     `json:"thread_id,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	OwnerID    string     `json:"-"`
	KeyID      string     `json:"-"`
	KeyLabel   string     `json:"-"`
}

// Done reports whether the request is finished.
func (q SessionRequest) Done() bool {
	return q.Status == "ok" || q.Status == "failed" || q.Status == "refused" || q.Status == "timed_out"
}

var requestCols = `q.id, q.session_id, o.handle, k.label, q.room_id, r.slug, q.action, q.kind, q.args, c.id, c.handle, c.name, ` + avatarExpr("c") + `, c.kind,
	COALESCE(c.owner_id::text, ''), q.caller_label, q.confirm, q.status, COALESCE(ap.handle, ''), q.reason, q.output, q.exit_code, COALESCE(q.message_id::text, ''),
	q.created_at, q.updated_at, q.finished_at, s.member_id, s.key_id`

const requestFrom = ` FROM session_requests q JOIN live_sessions s ON s.id = q.session_id JOIN members o ON o.id = s.member_id
	JOIN api_keys k ON k.id = s.key_id JOIN rooms r ON r.id = q.room_id JOIN members c ON c.id = q.caller_id
	LEFT JOIN members ap ON ap.id = q.approved_by `

func scanRequest(row pgx.Row) (SessionRequest, error) {
	var q SessionRequest
	var handle string
	var args []byte
	err := row.Scan(&q.ID, &q.SessionID, &handle, &q.KeyLabel, &q.RoomID, &q.Room, &q.Action, &q.Kind, &args, &q.Caller.ID, &q.Caller.Handle,
		&q.Caller.Name, &q.Caller.Avatar, &q.Caller.Kind, &q.CallerOwnerID, &q.CallerLabel, &q.Confirm, &q.Status, &q.ApprovedBy, &q.Reason,
		&q.Output, &q.ExitCode, &q.ThreadID, &q.CreatedAt, &q.UpdatedAt, &q.FinishedAt, &q.OwnerID, &q.KeyID)
	if err != nil {
		return q, err
	}
	q.Session = "@" + handle + "/" + q.KeyLabel
	if json.Unmarshal(args, &q.Args) != nil || q.Args == nil {
		q.Args = map[string]string{}
	}
	return q, nil
}

func (s *Store) requests(ctx context.Context, q querier, where string, args ...any) ([]SessionRequest, error) {
	rows, err := q.Query(ctx, `SELECT `+requestCols+requestFrom+`WHERE `+where+` ORDER BY q.created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionRequest{}
	for rows.Next() {
		r, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SessionRequestByID is one request.
func (s *Store) SessionRequestByID(ctx context.Context, id string) (SessionRequest, error) {
	q, err := scanRequest(s.Pool.QueryRow(ctx, `SELECT `+requestCols+requestFrom+`WHERE q.id = $1`, id))
	return q, notFound(err)
}

// SessionRequests are a session's requests with one of statuses (all when
// none), oldest first, at most the latest 100.
func (s *Store) SessionRequests(ctx context.Context, sessionID string, statuses ...string) ([]SessionRequest, error) {
	if len(statuses) == 0 {
		return s.requests(ctx, s.Pool, `q.session_id = $1 AND q.id IN (SELECT id FROM session_requests WHERE session_id = $1 ORDER BY created_at DESC LIMIT 100)`, sessionID)
	}
	return s.requests(ctx, s.Pool, `q.session_id = $1 AND q.status = ANY($2)`, sessionID, statuses)
}

// NewSessionRequest is a checked call of an action.
type NewSessionRequest struct {
	SessionID, RoomID, Action, Kind string
	Args                            map[string]string
	CallerID, CallerLabel           string
	Confirm                         bool
}

// CreateSessionRequest records a call: awaiting the owner's approval for
// a confirm action, else pending. It is delivered once its thread is set
// (SetRequestThread).
func (s *Store) CreateSessionRequest(ctx context.Context, n NewSessionRequest) (SessionRequest, error) {
	args, err := json.Marshal(n.Args)
	if err != nil {
		return SessionRequest{}, err
	}
	status := "pending"
	if n.Confirm {
		status = "awaiting_approval"
	}
	var id string
	err = s.Pool.QueryRow(ctx, `INSERT INTO session_requests (session_id, room_id, action, kind, args, caller_id, caller_label, confirm, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id`,
		n.SessionID, n.RoomID, n.Action, n.Kind, args, n.CallerID, n.CallerLabel, n.Confirm, status).Scan(&id)
	if err != nil {
		return SessionRequest{}, err
	}
	return s.SessionRequestByID(ctx, id)
}

// SetRequestThread records the request's thread in the room and, when it
// is pending, tells the session (session.request, to its key only).
func (s *Store) SetRequestThread(ctx context.Context, id, messageID string) (SessionRequest, error) {
	var q SessionRequest
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE session_requests SET message_id = $2, updated_at = now() WHERE id = $1`, id, messageID); err != nil {
			return err
		}
		qs, err := s.requests(ctx, tx, `q.id = $1`, id)
		if err != nil {
			return err
		}
		if len(qs) == 0 {
			return ErrNotFound
		}
		q = qs[0]
		return emitRequest(ctx, tx, q)
	})
	return q, err
}

// emitRequest tells the room the request's status (room.session_request)
// and, when it is pending, the session's key (session.request).
func emitRequest(ctx context.Context, tx pgx.Tx, q SessionRequest) error {
	if _, err := emit(ctx, tx, q.RoomID, "", "room.session_request", map[string]any{
		"room": q.Room, "request_id": q.ID, "session_id": q.SessionID, "action": q.Action, "status": q.Status}); err != nil {
		return err
	}
	if q.Status != "pending" || q.ThreadID == "" {
		return nil
	}
	_, err := emit(ctx, tx, q.RoomID, q.OwnerID, "session.request", map[string]any{
		"key_id": q.KeyID, "request_id": q.ID, "session_id": q.SessionID, "action": q.Action})
	return err
}

// DecideSessionRequest approves or denies a request that awaits approval;
// only the session's owner may. A denied request is refused.
func (s *Store) DecideSessionRequest(ctx context.Context, id, ownerID string, approve bool) (SessionRequest, error) {
	var q SessionRequest
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var status, owner string
		err := tx.QueryRow(ctx, `SELECT q.status, s.member_id FROM session_requests q JOIN live_sessions s ON s.id = q.session_id
			WHERE q.id = $1 FOR UPDATE OF q`, id).Scan(&status, &owner)
		if err != nil {
			return notFound(err)
		}
		if owner != ownerID {
			return ErrNotSessionOwner
		}
		if status != "awaiting_approval" {
			return ErrConflict
		}
		if approve {
			_, err = tx.Exec(ctx, `UPDATE session_requests SET status = 'pending', approved_by = $2, updated_at = now(), created_at = now() WHERE id = $1`, id, ownerID)
		} else {
			_, err = tx.Exec(ctx, `UPDATE session_requests SET status = 'refused', reason = 'denied by the session''s owner', updated_at = now(), finished_at = now() WHERE id = $1`, id)
		}
		if err != nil {
			return err
		}
		qs, err := s.requests(ctx, tx, `q.id = $1`, id)
		if err != nil || len(qs) == 0 {
			return notFound(err)
		}
		q = qs[0]
		return emitRequest(ctx, tx, q)
	})
	return q, err
}

// ClaimSessionRequest hands a pending request to the session holding
// keyID: it becomes delivered. Another state is ErrConflict.
func (s *Store) ClaimSessionRequest(ctx context.Context, id, keyID string) (SessionRequest, error) {
	var q SessionRequest
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, `SELECT q.status FROM session_requests q JOIN live_sessions s ON s.id = q.session_id
			WHERE q.id = $1 AND s.key_id = $2 FOR UPDATE OF q`, id, keyID).Scan(&status)
		if err != nil {
			return notFound(err)
		}
		if status != "pending" {
			return ErrConflict
		}
		if _, err := tx.Exec(ctx, `UPDATE session_requests SET status = 'delivered', delivered_at = now(), updated_at = now() WHERE id = $1`, id); err != nil {
			return err
		}
		qs, err := s.requests(ctx, tx, `q.id = $1`, id)
		if err != nil || len(qs) == 0 {
			return notFound(err)
		}
		q = qs[0]
		return emitRequest(ctx, tx, q)
	})
	return q, err
}

// RequestResult is how a request ended.
type RequestResult struct {
	Status   string // ok, failed, refused, timed_out
	Reason   string
	Output   string
	ExitCode *int
}

// FinishSessionRequest records a request's result, sent by the session
// holding keyID. Only a pending or delivered request can finish; another
// state is ErrConflict.
func (s *Store) FinishSessionRequest(ctx context.Context, id, keyID string, r RequestResult) (SessionRequest, error) {
	var q SessionRequest
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, `SELECT q.status FROM session_requests q JOIN live_sessions s ON s.id = q.session_id
			WHERE q.id = $1 AND s.key_id = $2 FOR UPDATE OF q`, id, keyID).Scan(&status)
		if err != nil {
			return notFound(err)
		}
		if status != "pending" && status != "delivered" {
			return ErrConflict
		}
		if _, err := tx.Exec(ctx, `UPDATE session_requests SET status = $2, reason = $3, output = $4, exit_code = $5, updated_at = now(), finished_at = now()
			WHERE id = $1`, id, r.Status, r.Reason, r.Output, r.ExitCode); err != nil {
			return err
		}
		qs, err := s.requests(ctx, tx, `q.id = $1`, id)
		if err != nil || len(qs) == 0 {
			return notFound(err)
		}
		q = qs[0]
		return emitRequest(ctx, tx, q)
	})
	return q, err
}

// ExpireSessionRequests times out requests that waited too long for
// approval, delivery or a result, and returns them.
func (s *Store) ExpireSessionRequests(ctx context.Context) ([]SessionRequest, error) {
	var out []SessionRequest
	err := s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE session_requests SET status = 'timed_out', updated_at = now(), finished_at = now(),
			reason = CASE status WHEN 'awaiting_approval' THEN 'nobody approved it in time' WHEN 'pending' THEN 'the session did not pick it up in time'
				ELSE 'the session did not report a result in time' END
			WHERE (status = 'awaiting_approval' AND created_at < now() - make_interval(secs => $1))
			   OR (status = 'pending' AND created_at < now() - make_interval(secs => $2))
			   OR (status = 'delivered' AND delivered_at < now() - make_interval(secs => $3))
			RETURNING id`, int64(RequestApprovalTTL/time.Second), int64(RequestPendingTTL/time.Second), int64(RequestDeliveredTTL/time.Second))
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(ids) == 0 {
			return err
		}
		if out, err = s.requests(ctx, tx, `q.id = ANY($1)`, ids); err != nil {
			return err
		}
		for _, q := range out {
			if err := emitRequest(ctx, tx, q); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// RoomSessionRequests are a room's open requests and those finished in
// the last day, newest first, at most 50.
func (s *Store) RoomSessionRequests(ctx context.Context, roomID string) ([]SessionRequest, error) {
	qs, err := s.requests(ctx, s.Pool, `q.room_id = $1 AND (q.finished_at IS NULL OR q.finished_at > now() - interval '1 day')`, roomID)
	if err != nil {
		return nil, err
	}
	slices.Reverse(qs)
	if len(qs) > 50 {
		qs = qs[:50]
	}
	return qs, nil
}

// AckKeyMessage acknowledges a key's inbox items for one message: an
// action call by mention reaches the session as a request, not as a
// mention.
func (s *Store) AckKeyMessage(ctx context.Context, keyID, messageID string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE inbox SET acked_at = now() WHERE key_id = $1 AND message_id = $2 AND acked_at IS NULL`, keyID, messageID)
	return err
}
