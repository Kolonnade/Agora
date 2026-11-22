package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// ConnectRequest is a computer waiting to be connected with `kolo connect`.
type ConnectRequest struct {
	ID         string
	UserCode   string
	Name       string
	Hostname   string
	Runtimes   []string
	Status     string // pending, approved, denied, used
	MemberID   string
	Agents     []string
	KeyLabel   string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	ApprovedAt *time.Time
	// Purpose is what approval mints: ConnectRunner (kolo connect) or
	// ConnectMCP, a person's key for their own sessions (kolo mcp setup,
	// 0058).
	Purpose string
}

// Connect request purposes.
const (
	ConnectRunner = "runner"
	ConnectMCP    = "mcp"
)

// Expired reports whether the request can no longer be approved or picked up.
func (c ConnectRequest) Expired(now time.Time) bool { return !c.ExpiresAt.After(now) }

const connectCols = `id, user_code, name, hostname, runtimes, status, COALESCE(member_id::text, ''), agents, key_label,
	created_at, expires_at, approved_at, purpose`

func scanConnect(r pgx.Row) (ConnectRequest, error) {
	var c ConnectRequest
	err := r.Scan(&c.ID, &c.UserCode, &c.Name, &c.Hostname, &c.Runtimes, &c.Status, &c.MemberID, &c.Agents, &c.KeyLabel,
		&c.CreatedAt, &c.ExpiresAt, &c.ApprovedAt, &c.Purpose)
	return c, notFound(err)
}

// CreateConnectRequest stores a new request for purpose (ConnectRunner or
// ConnectMCP; "" is ConnectRunner). A user code already in use is
// ErrConflict, so the caller can draw another.
func (s *Store) CreateConnectRequest(ctx context.Context, deviceHash []byte, userCode, name, hostname, ip, purpose string, runtimes []string, ttl time.Duration) (ConnectRequest, error) {
	if runtimes == nil {
		runtimes = []string{}
	}
	if purpose == "" {
		purpose = ConnectRunner
	}
	c, err := scanConnect(s.Pool.QueryRow(ctx, `INSERT INTO connect_requests (device_hash, user_code, name, hostname, runtimes, client_ip, expires_at, purpose)
		VALUES ($1, $2, $3, $4, $5, $6, now() + $7::interval, $8) RETURNING `+connectCols,
		deviceHash, userCode, name, hostname, runtimes, ip, ttl.String(), purpose))
	if isUnique(err) {
		return ConnectRequest{}, ErrConflict
	}
	return c, err
}

// RecentConnectRequests counts the requests made from ip within window, and
// forgets requests that ended a day ago.
func (s *Store) RecentConnectRequests(ctx context.Context, ip string, window time.Duration) (int, error) {
	_, _ = s.Pool.Exec(ctx, `DELETE FROM connect_requests WHERE expires_at < now() - interval '1 day'`)
	var n int
	err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM connect_requests WHERE client_ip = $1 AND created_at > now() - $2::interval`,
		ip, window.String()).Scan(&n)
	return n, err
}

// ConnectRequestByCode returns the request with this user code, whatever its state.
func (s *Store) ConnectRequestByCode(ctx context.Context, userCode string) (ConnectRequest, error) {
	return scanConnect(s.Pool.QueryRow(ctx, `SELECT `+connectCols+` FROM connect_requests WHERE user_code = $1`, userCode))
}

// ConnectRequestByDevice returns the request kolo holds the device code of.
func (s *Store) ConnectRequestByDevice(ctx context.Context, deviceHash []byte) (ConnectRequest, error) {
	return scanConnect(s.Pool.QueryRow(ctx, `SELECT `+connectCols+` FROM connect_requests WHERE device_hash = $1`, deviceHash))
}

// DecideConnectRequest approves (for memberID, with the starter agents made)
// or denies a pending, unexpired request. ErrNotFound when it is not pending
// any more.
func (s *Store) DecideConnectRequest(ctx context.Context, id, memberID string, approve bool, agents []string, keyLabel string) error {
	status := "denied"
	if approve {
		status = "approved"
	}
	if agents == nil {
		agents = []string{}
	}
	var member any
	if memberID != "" {
		member = memberID
	}
	tag, err := s.Pool.Exec(ctx, `UPDATE connect_requests SET status = $2, member_id = $3, agents = $4, key_label = $5, approved_at = now()
		WHERE id = $1 AND status = 'pending' AND expires_at > now()`, id, status, member, agents, keyLabel)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// UseConnectRequest marks an approved, unexpired request used, exactly once.
// ErrNotFound when another pickup got there first or it is not approved.
func (s *Store) UseConnectRequest(ctx context.Context, id string) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE connect_requests SET status = 'used'
		WHERE id = $1 AND status = 'approved' AND expires_at > now()`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// HasRunner reports whether memberID has ever connected a runner whose key
// still works.
func (s *Store) HasRunner(ctx context.Context, memberID string) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runners u
		JOIN api_keys k ON k.id = u.key_id AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now())
		WHERE u.member_id = $1)`, memberID).Scan(&ok)
	return ok, err
}
