package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Warm terminals (0180): a runner's live runtime processes, reported with
// its heartbeat, and the owner's requests to stop one.

// MaxRunnerWarm is how many warm processes one heartbeat may report.
const MaxRunnerWarm = 64

// RunnerWarm is one warm live process as the runner reports it.
type RunnerWarm struct {
	AgentID  string    `json:"agent_id"`
	RoomID   string    `json:"room_id"`
	Scope    string    `json:"scope"`
	Runtime  string    `json:"runtime"`
	Since    time.Time `json:"since"`
	LastUsed time.Time `json:"last_used"`
	Busy     bool      `json:"busy"`
	Terminal string    `json:"terminal,omitempty"`
	WatchURL string    `json:"watch_url,omitempty"`
}

// WarmStop is the owner's request to stop an agent's warm process in a
// room ("" for every room).
type WarmStop struct {
	AgentID string `json:"agent_id"`
	RoomID  string `json:"room_id"`
}

// AgentWarm is one warm process of an agent, for its page.
type AgentWarm struct {
	RunnerWarm
	Room     AgentRoom `json:"room"`
	Runner   string    `json:"runner"`
	RunnerID string    `json:"runner_id"`
}

// SetRunnerWarm stores the warm processes a runner reported.
func (s *Store) SetRunnerWarm(ctx context.Context, keyID string, warm []RunnerWarm) error {
	if warm == nil {
		warm = []RunnerWarm{}
	}
	b, err := json.Marshal(warm)
	if err != nil {
		return err
	}
	_, err = s.Pool.Exec(ctx, `UPDATE runners SET warm = $2 WHERE key_id = $1`, keyID, b)
	return err
}

// TakeWarmStops returns the runner's pending stop requests and clears them.
func (s *Store) TakeWarmStops(ctx context.Context, keyID string) ([]WarmStop, error) {
	var b []byte
	err := s.Pool.QueryRow(ctx, `UPDATE runners u SET warm_stops = '[]'
		FROM (SELECT key_id, warm_stops FROM runners WHERE key_id = $1 FOR UPDATE) old
		WHERE u.key_id = old.key_id RETURNING old.warm_stops`, keyID).Scan(&b)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return []WarmStop{}, nil
		}
		return nil, err
	}
	out := []WarmStop{}
	_ = json.Unmarshal(b, &out)
	return out, nil
}

// AgentWarm lists where an agent is warm: the warm processes its owner's
// online runners reported, with each room's slug and name (rooms that are
// no longer active are left out).
func (s *Store) AgentWarm(ctx context.Context, agentID, ownerID string) ([]AgentWarm, error) {
	rows, err := s.Pool.Query(ctx, `SELECT u.key_id, u.name, w.value, COALESCE(r.slug, ''), COALESCE(r.name, '')
		FROM runners u CROSS JOIN LATERAL jsonb_array_elements(u.warm) w
		LEFT JOIN rooms r ON r.id::text = w.value->>'room_id' AND r.status = 'active'
		WHERE u.member_id = $1 AND u.remove_requested_at IS NULL AND u.seen_at > now() - make_interval(secs => $3)
			AND w.value->>'agent_id' = $2
		ORDER BY u.name, w.value->>'since'`, ownerID, agentID, RunnerFresh.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentWarm{}
	for rows.Next() {
		var x AgentWarm
		var b []byte
		if err := rows.Scan(&x.RunnerID, &x.Runner, &b, &x.Room.Slug, &x.Room.Name); err != nil {
			return nil, err
		}
		if json.Unmarshal(b, &x.RunnerWarm) != nil || x.Room.Slug == "" {
			continue
		}
		x.Room.ID = x.RoomID
		out = append(out, x)
	}
	return out, rows.Err()
}

// RequestWarmStop asks the owner's runners that report the agent warm in
// roomID ("" for any room) to stop those processes at their next
// heartbeat. It returns how many runners were asked.
func (s *Store) RequestWarmStop(ctx context.Context, ownerID, agentID, roomID string) (int, error) {
	stop, err := json.Marshal([]WarmStop{{AgentID: agentID, RoomID: roomID}})
	if err != nil {
		return 0, err
	}
	tag, err := s.Pool.Exec(ctx, `UPDATE runners u SET warm_stops = u.warm_stops || $4::jsonb
		WHERE u.member_id = $1 AND u.remove_requested_at IS NULL
			AND EXISTS (SELECT 1 FROM jsonb_array_elements(u.warm) w
				WHERE w.value->>'agent_id' = $2 AND ($3 = '' OR w.value->>'room_id' = $3))
			AND jsonb_array_length(u.warm_stops) < 64`, ownerID, agentID, roomID, stop)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}
