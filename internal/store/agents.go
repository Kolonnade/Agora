package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// Agent is a hosted agent: a member backed by a coding-agent CLI that a
// runner runs on its owner's behalf.
type Agent struct {
	ID            string      `json:"id"`
	Handle        string      `json:"handle"`
	Name          string      `json:"name"`
	Avatar        string      `json:"avatar"`
	Status        string      `json:"status"`
	Kind          string      `json:"kind"`
	Owner         AgentOwner  `json:"owner"`
	Runtime       string      `json:"runtime"`
	Model         string      `json:"model"`
	Effort        string      `json:"effort"`
	Role          string      `json:"role"`
	Instructions  string      `json:"instructions"`
	Scopes        []string    `json:"scopes"`
	Access        string      `json:"access"`
	MentionPolicy string      `json:"mention_policy"`
	Shared        bool        `json:"shared"`
	Rooms         []AgentRoom `json:"rooms"`
	Runner        AgentRunner `json:"runner"`
	CreatedAt     time.Time   `json:"created_at"`
	UpdatedAt     time.Time   `json:"updated_at"`
}

// AgentOwner is the person an agent belongs to.
type AgentOwner struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
}

// AgentRoom is a room an agent is in.
type AgentRoom struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// AgentRunner says whether a runner that can run the agent has reported in.
type AgentRunner struct {
	Online bool       `json:"online"`
	Name   string     `json:"name,omitempty"`
	SeenAt *time.Time `json:"seen_at,omitempty"`
}

// RunnerFresh is how recently a runner must have reported to count as online.
const RunnerFresh = 90 * time.Second

var agentCols = `m.id, m.handle, m.name, ` + avatarExpr("m") + `, m.status, m.kind, o.id, o.handle, o.name,
	g.runtime, g.model, g.effort, g.role, g.instructions, g.scopes, g.access, g.mention_policy, g.shared, g.created_at, g.updated_at`

const agentFrom = ` FROM agents g JOIN members m ON m.id = g.member_id JOIN members o ON o.id = m.owner_id`

func scanAgent(r pgx.Row) (Agent, error) {
	var a Agent
	err := r.Scan(&a.ID, &a.Handle, &a.Name, &a.Avatar, &a.Status, &a.Kind, &a.Owner.ID, &a.Owner.Handle, &a.Owner.Name,
		&a.Runtime, &a.Model, &a.Effort, &a.Role, &a.Instructions, &a.Scopes, &a.Access, &a.MentionPolicy, &a.Shared, &a.CreatedAt, &a.UpdatedAt)
	a.Rooms = []AgentRoom{}
	return a, notFound(err)
}

// fillAgents loads rooms and runner status.
func (s *Store) fillAgents(ctx context.Context, as []Agent) error {
	if len(as) == 0 {
		return nil
	}
	ids := make([]string, len(as))
	idx := map[string]int{}
	for i, a := range as {
		ids[i] = a.ID
		idx[a.ID] = i
	}
	rows, err := s.Pool.Query(ctx, `SELECT rm.member_id, r.id, r.slug, r.name FROM room_members rm JOIN rooms r ON r.id = rm.room_id
		WHERE rm.member_id = ANY($1::uuid[]) AND r.status = 'active' ORDER BY lower(r.name)`, ids)
	if err != nil {
		return err
	}
	for rows.Next() {
		var mid string
		var r AgentRoom
		if err := rows.Scan(&mid, &r.ID, &r.Slug, &r.Name); err != nil {
			rows.Close()
			return err
		}
		as[idx[mid]].Rooms = append(as[idx[mid]].Rooms, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range as {
		var name string
		var seen time.Time
		err := s.Pool.QueryRow(ctx, `SELECT CASE WHEN name <> '' THEN name ELSE hostname END, seen_at FROM runners
			WHERE member_id = $1 AND runtimes ? $2 ORDER BY seen_at DESC LIMIT 1`, as[i].Owner.ID, as[i].Runtime).Scan(&name, &seen)
		if err == pgx.ErrNoRows {
			continue
		}
		if err != nil {
			return err
		}
		as[i].Runner = AgentRunner{Online: time.Since(seen) < RunnerFresh, Name: name, SeenAt: &seen}
	}
	return nil
}

// NewAgent is a new agent's settings.
type NewAgent struct {
	OwnerID       string
	Handle        string
	Name          string
	Runtime       string
	Model         string
	Effort        string
	Role          string
	Instructions  string
	Scopes        []string
	Access        string
	MentionPolicy string
	Shared        bool
}

// CreateAgent creates an agent member and its settings. A taken handle is
// ErrConflict.
func (s *Store) CreateAgent(ctx context.Context, n NewAgent) (Agent, error) {
	var id string
	err := s.tx(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO members (kind, owner_id, handle, name) VALUES ('agent', $1, $2, $3) RETURNING id`,
			n.OwnerID, n.Handle, n.Name).Scan(&id)
		if isUnique(err) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO agents (member_id, runtime, model, effort, instructions, scopes, access, mention_policy, shared, role)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`, id, n.Runtime, n.Model, n.Effort, n.Instructions, n.Scopes, n.Access, n.MentionPolicy, n.Shared, n.Role)
		return err
	})
	if err != nil {
		return Agent{}, err
	}
	return s.AgentByRef(ctx, id)
}

// AgentByRef finds an agent by id or handle.
func (s *Store) AgentByRef(ctx context.Context, ref string) (Agent, error) {
	var a Agent
	var err error
	if isUUID(ref) {
		a, err = scanAgent(s.Pool.QueryRow(ctx, `SELECT `+agentCols+agentFrom+` WHERE m.id = $1`, ref))
	} else {
		a, err = scanAgent(s.Pool.QueryRow(ctx, `SELECT `+agentCols+agentFrom+` WHERE m.handle = lower(ltrim($1, '@'))`, ref))
	}
	if err != nil {
		return a, err
	}
	as := []Agent{a}
	err = s.fillAgents(ctx, as)
	return as[0], err
}

// ListAgents lists the agents a person owns, then shared ones, or every
// agent when all is set (admin).
func (s *Store) ListAgents(ctx context.Context, personID string, all bool) ([]Agent, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+agentCols+agentFrom+`
		WHERE ($2 OR o.id = $1 OR (g.shared AND m.status = 'active'))
		ORDER BY o.id <> $1, m.status, lower(m.name)`, personID, all)
	if err != nil {
		return nil, err
	}
	as, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Agent, error) { return scanAgent(r) })
	if err != nil {
		return nil, err
	}
	return as, s.fillAgents(ctx, as)
}

// AgentPatch changes some of an agent's settings; nil fields stay.
type AgentPatch struct {
	Name          *string
	Handle        *string
	Runtime       *string
	Model         *string
	Effort        *string
	Role          *string
	Instructions  *string
	Scopes        []string
	Access        *string
	MentionPolicy *string
	Shared        *bool
	Status        *string
}

// UpdateAgent applies p.
func (s *Store) UpdateAgent(ctx context.Context, id string, p AgentPatch) (Agent, error) {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE members SET name = COALESCE($2, name), handle = COALESCE($3, handle),
			status = COALESCE($4, status), updated_at = now() WHERE id = $1 AND kind = 'agent'`, id, p.Name, p.Handle, p.Status)
		if isUnique(err) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		var scopes any
		if p.Scopes != nil {
			scopes = p.Scopes
		}
		tag, err := tx.Exec(ctx, `UPDATE agents SET runtime = COALESCE($2, runtime), model = COALESCE($3, model), effort = COALESCE($4, effort),
			instructions = COALESCE($5, instructions), scopes = COALESCE($6::text[], scopes), access = COALESCE($7, access),
			mention_policy = COALESCE($8, mention_policy), shared = COALESCE($9, shared), role = COALESCE($10, role), updated_at = now() WHERE member_id = $1`,
			id, p.Runtime, p.Model, p.Effort, p.Instructions, scopes, p.Access, p.MentionPolicy, p.Shared, p.Role)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if p.Status != nil && *p.Status == "disabled" {
			return cancelRuns(ctx, tx, id, "agent disabled")
		}
		return nil
	})
	if err != nil {
		return Agent{}, err
	}
	return s.AgentByRef(ctx, id)
}

// RetireAgent disables an agent, removes it from every room and cancels its
// open runs. Its messages stay.
func (s *Store) RetireAgent(ctx context.Context, id string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE members SET status = 'disabled', updated_at = now() WHERE id = $1 AND kind = 'agent'`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		rows, err := tx.Query(ctx, `DELETE FROM room_members WHERE member_id = $1 RETURNING room_id`, id)
		if err != nil {
			return err
		}
		rooms, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, r := range rooms {
			if _, err := emit(ctx, tx, r, "", "member.removed", map[string]any{"member_id": id}); err != nil {
				return err
			}
		}
		return cancelRuns(ctx, tx, id, "agent retired")
	})
}

func cancelRuns(ctx context.Context, tx pgx.Tx, agentID, why string) error {
	rows, err := tx.Query(ctx, `UPDATE agent_runs SET status = 'cancelled', error = $2, finished_at = now()
		WHERE agent_id = $1 AND status IN ('queued', 'running') RETURNING id`, agentID, why)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := emitRun(ctx, tx, id); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE api_keys SET revoked_at = now() WHERE member_id = $1 AND revoked_at IS NULL`, agentID)
	return err
}

// --- avatars ---

// SetAvatar stores a member's avatar image (PNG), replacing any other.
func (s *Store) SetAvatar(ctx context.Context, memberID string, png []byte) error {
	return s.avatar(ctx, memberID, png)
}

// ClearAvatar removes an uploaded avatar.
func (s *Store) ClearAvatar(ctx context.Context, memberID string) error {
	return s.avatar(ctx, memberID, nil)
}

func (s *Store) avatar(ctx context.Context, memberID string, png []byte) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		m, err := scanMember(tx.QueryRow(ctx, `UPDATE members SET avatar_image = $2,
			avatar_version = CASE WHEN $2::bytea IS NULL THEN 0 ELSE GREATEST(avatar_version, 0) + 1 END, updated_at = now()
			WHERE id = $1 RETURNING `+memberCols, memberID, png))
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT room_id FROM room_members WHERE member_id = $1`, memberID)
		if err != nil {
			return err
		}
		rooms, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		m.Email = ""
		for _, r := range rooms {
			if _, err := emit(ctx, tx, r, "", "member.updated", map[string]any{"member": m}); err != nil {
				return err
			}
		}
		return nil
	})
}

// Avatar returns a member's uploaded avatar.
func (s *Store) Avatar(ctx context.Context, memberID string) ([]byte, int, error) {
	var img []byte
	var v int
	err := s.Pool.QueryRow(ctx, `SELECT avatar_image, avatar_version FROM members WHERE id = $1 AND avatar_image IS NOT NULL`, memberID).Scan(&img, &v)
	return img, v, notFound(err)
}

// --- runners and runs ---

// Runner is a machine running agents for a member.
type Runner struct {
	KeyID    string          `json:"key_id"`
	MemberID string          `json:"-"`
	Name     string          `json:"name"`
	Hostname string          `json:"hostname"`
	Runtimes json.RawMessage `json:"runtimes"`
	SeenAt   time.Time       `json:"seen_at"`
	Online   bool            `json:"online"`
}

// RunnerHeartbeat records that a runner is alive and what it can run.
func (s *Store) RunnerHeartbeat(ctx context.Context, keyID, memberID, name, hostname string, runtimes json.RawMessage) error {
	if len(runtimes) == 0 {
		runtimes = json.RawMessage(`{}`)
	}
	_, err := s.Pool.Exec(ctx, `INSERT INTO runners (key_id, member_id, name, hostname, runtimes, seen_at) VALUES ($1, $2, $3, $4, $5, now())
		ON CONFLICT (key_id) DO UPDATE SET name = EXCLUDED.name, hostname = EXCLUDED.hostname, runtimes = EXCLUDED.runtimes, seen_at = now()`,
		keyID, memberID, name, hostname, runtimes)
	return err
}

// Runners lists a person's runners, most recently seen first.
func (s *Store) Runners(ctx context.Context, memberID string) ([]Runner, error) {
	rows, err := s.Pool.Query(ctx, `SELECT u.key_id, u.member_id, u.name, u.hostname, u.runtimes, u.seen_at FROM runners u
		JOIN api_keys k ON k.id = u.key_id AND k.revoked_at IS NULL
		WHERE u.member_id = $1 ORDER BY u.seen_at DESC`, memberID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Runner, error) {
		var u Runner
		err := r.Scan(&u.KeyID, &u.MemberID, &u.Name, &u.Hostname, &u.Runtimes, &u.SeenAt)
		u.Online = time.Since(u.SeenAt) < RunnerFresh
		return u, err
	})
}

// Run is one piece of work for an agent.
type Run struct {
	ID             string     `json:"id"`
	AgentID        string     `json:"agent_id"`
	AgentHandle    string     `json:"agent"`
	RoomID         string     `json:"room_id"`
	Room           string     `json:"room"`
	MessageID      *string    `json:"message_id"`
	ThreadID       *string    `json:"thread_id"`
	Reason         string     `json:"reason"`
	Status         string     `json:"status"`
	Attempts       int        `json:"attempts"`
	ReplyMessageID *string    `json:"reply_message_id"`
	Error          string     `json:"error,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	StartedAt      *time.Time `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at"`
}

const runCols = `x.id, x.agent_id, m.handle, x.room_id, r.slug, x.message_id, x.thread_id, x.reason, x.status, x.attempts,
	x.reply_message_id, x.error, x.created_at, x.started_at, x.finished_at`

const runFrom = ` FROM agent_runs x JOIN members m ON m.id = x.agent_id JOIN rooms r ON r.id = x.room_id`

func scanRun(row pgx.Row) (Run, error) {
	var x Run
	err := row.Scan(&x.ID, &x.AgentID, &x.AgentHandle, &x.RoomID, &x.Room, &x.MessageID, &x.ThreadID, &x.Reason, &x.Status, &x.Attempts,
		&x.ReplyMessageID, &x.Error, &x.CreatedAt, &x.StartedAt, &x.FinishedAt)
	return x, notFound(err)
}

// RunsForAgent lists an agent's recent runs.
func (s *Store) RunsForAgent(ctx context.Context, agentID string, limit int) ([]Run, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+runCols+runFrom+` WHERE x.agent_id = $1 ORDER BY x.created_at DESC LIMIT $2`, agentID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Run, error) { return scanRun(r) })
}

// RunByID returns one run.
func (s *Store) RunByID(ctx context.Context, id string) (Run, error) {
	return scanRun(s.Pool.QueryRow(ctx, `SELECT `+runCols+runFrom+` WHERE x.id = $1`, id))
}

func insertRun(ctx context.Context, tx pgx.Tx, agentID, roomID, msgID, threadID, reason string) error {
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO agent_runs (agent_id, room_id, message_id, thread_id, reason)
		VALUES ($1, $2, $3, NULLIF($4,'')::uuid, $5) RETURNING id`, agentID, roomID, msgID, threadID, reason).Scan(&id)
	if err != nil {
		return err
	}
	return emitRun(ctx, tx, id)
}

// emitRun tells the room about a run's status.
func emitRun(ctx context.Context, q querier, runID string) error {
	var (
		roomID, slug, status, errText, agentID, handle, name, avatar, reason string
		thread, msg                                                          *string
	)
	err := q.QueryRow(ctx, `SELECT x.room_id, r.slug, x.status, x.error, x.thread_id, x.message_id, x.reason, m.id, m.handle, m.name, `+avatarExpr("m")+`
		FROM agent_runs x JOIN rooms r ON r.id = x.room_id JOIN members m ON m.id = x.agent_id WHERE x.id = $1`, runID).
		Scan(&roomID, &slug, &status, &errText, &thread, &msg, &reason, &agentID, &handle, &name, &avatar)
	if err != nil {
		return err
	}
	_, err = emit(ctx, q, roomID, "", "agent.run", map[string]any{
		"run_id": runID, "room": slug, "status": status, "reason": reason, "error": errText, "thread_id": thread, "message_id": msg,
		"agent": map[string]any{"id": agentID, "handle": handle, "name": name, "avatar": avatar},
	})
	return err
}

// RunToken is the key minted for one run.
type RunToken struct {
	Label string
	Hash  []byte
	Hint  string
}

// ClaimedRun is a run handed to a runner.
type ClaimedRun struct {
	Run     Run
	Agent   Agent
	Attempt int
}

// LeaseFor is how long a runner may hold a run between heartbeats.
const LeaseFor = 2 * time.Minute

// ClaimRun hands the oldest queued run of ownerID's agents, for one of the
// given runtimes, to a runner. An agent runs one thing at a time. Runs whose
// runner stopped heartbeating are requeued once, then failed. tok is the
// run token to mint for the agent.
func (s *Store) ClaimRun(ctx context.Context, runnerKeyID, ownerID string, runtimes []string, tok RunToken) (*ClaimedRun, error) {
	var out *ClaimedRun
	err := s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE agent_runs SET status = CASE WHEN attempts >= 2 THEN 'failed' ELSE 'queued' END,
			error = CASE WHEN attempts >= 2 THEN 'the runner stopped responding' ELSE error END,
			finished_at = CASE WHEN attempts >= 2 THEN now() END, lease_until = NULL
			WHERE status = 'running' AND lease_until < now() RETURNING id, token_key_id`)
		if err != nil {
			return err
		}
		type stale struct {
			id  string
			tok *string
		}
		var stales []stale
		for rows.Next() {
			var x stale
			if err := rows.Scan(&x.id, &x.tok); err != nil {
				rows.Close()
				return err
			}
			stales = append(stales, x)
		}
		rows.Close()
		for _, x := range stales {
			if x.tok != nil {
				_, _ = tx.Exec(ctx, `UPDATE api_keys SET revoked_at = now() WHERE id = $1`, *x.tok)
			}
			if err := emitRun(ctx, tx, x.id); err != nil {
				return err
			}
		}

		var runID, agentID string
		var attempts int
		err = tx.QueryRow(ctx, `SELECT x.id, x.agent_id, x.attempts FROM agent_runs x
			JOIN members m ON m.id = x.agent_id AND m.status = 'active'
			JOIN agents g ON g.member_id = x.agent_id
			JOIN rooms r ON r.id = x.room_id AND r.status = 'active'
			JOIN room_members rm ON rm.room_id = x.room_id AND rm.member_id = x.agent_id
			WHERE x.status = 'queued' AND m.owner_id = $1 AND g.runtime = ANY($2)
			  AND NOT EXISTS (SELECT 1 FROM agent_runs y WHERE y.agent_id = x.agent_id AND y.status = 'running')
			ORDER BY x.created_at LIMIT 1 FOR UPDATE OF x SKIP LOCKED`, ownerID, runtimes).Scan(&runID, &agentID, &attempts)
		if err == pgx.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		var scopes []string
		if err := tx.QueryRow(ctx, `SELECT scopes FROM agents WHERE member_id = $1`, agentID).Scan(&scopes); err != nil {
			return err
		}
		var tokID string
		err = tx.QueryRow(ctx, `INSERT INTO api_keys (member_id, label, secret_hash, hint, scopes, mention_policy, expires_at)
			VALUES ($1, $2, $3, $4, $5, 'owner', now() + interval '2 hours') RETURNING id`,
			agentID, tok.Label, tok.Hash, tok.Hint, scopes).Scan(&tokID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE agent_runs SET status = 'running', attempts = attempts + 1, runner_key_id = $2, token_key_id = $3,
			lease_until = now() + make_interval(secs => $4), started_at = now(), error = '' WHERE id = $1`, runID, runnerKeyID, tokID, int(LeaseFor.Seconds()))
		if err != nil {
			return err
		}
		if err := emitRun(ctx, tx, runID); err != nil {
			return err
		}
		run, err := scanRun(tx.QueryRow(ctx, `SELECT `+runCols+runFrom+` WHERE x.id = $1`, runID))
		if err != nil {
			return err
		}
		out = &ClaimedRun{Run: run, Attempt: attempts + 1}
		return nil
	})
	if err != nil || out == nil {
		return nil, err
	}
	out.Agent, err = s.AgentByRef(ctx, out.Run.AgentID)
	return out, err
}

// HeartbeatRun extends a running run's lease. A run that is no longer
// running (cancelled, or failed after its lease ran out) is ErrConflict.
func (s *Store) HeartbeatRun(ctx context.Context, runID, runnerKeyID string) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE agent_runs SET lease_until = now() + make_interval(secs => $3)
		WHERE id = $1 AND runner_key_id = $2 AND status = 'running'`, runID, runnerKeyID, int(LeaseFor.Seconds()))
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return nil
}

// FinishRun records a run's outcome and revokes its token.
func (s *Store) FinishRun(ctx context.Context, runID, runnerKeyID, status, errText, replyID string) (Run, error) {
	var out Run
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var tok *string
		err := tx.QueryRow(ctx, `UPDATE agent_runs SET status = $3, error = $4, finished_at = now(), lease_until = NULL,
			reply_message_id = (SELECT id FROM messages WHERE id = NULLIF($5,'')::uuid AND author_id = agent_runs.agent_id)
			WHERE id = $1 AND runner_key_id = $2 AND status = 'running' RETURNING token_key_id`,
			runID, runnerKeyID, status, errText, replyID).Scan(&tok)
		if err == pgx.ErrNoRows {
			return ErrConflict
		}
		if err != nil {
			return notFound(err)
		}
		if tok != nil {
			if _, err := tx.Exec(ctx, `UPDATE api_keys SET revoked_at = now() WHERE id = $1`, *tok); err != nil {
				return err
			}
		}
		if err := emitRun(ctx, tx, runID); err != nil {
			return err
		}
		out, err = scanRun(tx.QueryRow(ctx, `SELECT `+runCols+runFrom+` WHERE x.id = $1`, runID))
		return err
	})
	return out, err
}

// RunOwnedBy reports whether a run belongs to an agent of ownerID.
func (s *Store) RunOwnedBy(ctx context.Context, runID, ownerID string) bool {
	var ok bool
	_ = s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_runs x JOIN members m ON m.id = x.agent_id
		WHERE x.id = $1 AND m.owner_id = $2)`, runID, ownerID).Scan(&ok)
	return ok
}

// RunContext returns what an agent needs to see for a run: the thread when
// the trigger is in one, else the room's latest top-level messages, oldest
// first. It runs at claim time and includes messages posted after the
// trigger, so a follow-up sent while the run was queued is not lost.
func (s *Store) RunContext(ctx context.Context, roomID string, trigger Message, limit int) ([]Message, error) {
	if trigger.ThreadID != nil {
		root, err := s.MessageByID(ctx, *trigger.ThreadID)
		if err != nil {
			return nil, err
		}
		replies, err := s.ListMessages(ctx, roomID, ListOptions{ThreadID: *trigger.ThreadID, Limit: limit - 1})
		if err != nil {
			return nil, err
		}
		return append([]Message{root}, replies...), nil
	}
	return s.ListMessages(ctx, roomID, ListOptions{Limit: limit})
}

// MemberKind returns a member's kind and, for an agent, its owner.
func (s *Store) MemberKind(ctx context.Context, id string) (kind, owner string, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT kind, COALESCE(owner_id::text, '') FROM members WHERE id = $1`, id).Scan(&kind, &owner)
	return kind, owner, notFound(err)
}

// RoomRun is a run as a room sees it, with who is running.
type RoomRun struct {
	Run
	Agent Author `json:"agent_member"`
}

// RunsInRoom lists a room's runs: open ones only when active is set, else the
// latest, newest first.
func (s *Store) RunsInRoom(ctx context.Context, roomID string, active bool, limit int) ([]RoomRun, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+runCols+`, m.id, m.handle, m.name, `+avatarExpr("m")+`, m.kind`+runFrom+`
		WHERE x.room_id = $1 AND (NOT $2 OR x.status IN ('queued', 'running')) ORDER BY x.created_at DESC LIMIT $3`, roomID, active, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (RoomRun, error) {
		var x RoomRun
		err := r.Scan(&x.ID, &x.AgentID, &x.AgentHandle, &x.RoomID, &x.Room, &x.MessageID, &x.ThreadID, &x.Reason, &x.Status, &x.Attempts,
			&x.ReplyMessageID, &x.Error, &x.CreatedAt, &x.StartedAt, &x.FinishedAt, &x.Agent.ID, &x.Agent.Handle, &x.Agent.Name, &x.Agent.Avatar, &x.Agent.Kind)
		return x, err
	})
}
