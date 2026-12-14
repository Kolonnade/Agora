package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/agentrisk"
	"github.com/jackc/pgx/v5"
)

// Agent is a hosted agent: a member backed by a coding-agent CLI that a
// runner runs on its owner's behalf.
type Agent struct {
	ID      string     `json:"id"`
	Handle  string     `json:"handle"`
	Name    string     `json:"name"`
	Avatar  string     `json:"avatar"`
	Status  string     `json:"status"`
	Kind    string     `json:"kind"`
	Owner   AgentOwner `json:"owner"`
	Runtime string     `json:"runtime"`
	Model   string     `json:"model"`
	Effort  string     `json:"effort"`
	// ImageModel is the OpenRouter model the agent makes images with
	// (openrouter/<author>/<slug>; 0096), "" for none. It belongs to the
	// agent, not to a profile.
	ImageModel    string   `json:"image_model"`
	Role          string   `json:"role"`
	Instructions  string   `json:"instructions"`
	Scopes        []string `json:"scopes"`
	Access        string   `json:"access"`
	MentionPolicy string   `json:"mention_policy"`
	Shared        bool     `json:"shared"`
	// ShareSteps lets room members other than the owner see live steps of
	// this agent's runs (0101; default false: owner only).
	ShareSteps bool `json:"share_steps"`
	// MaxRunsPerDay bounds the runs started in any 24 hours; 0 is
	// unlimited. RunsToday is how many of them count right now.
	MaxRunsPerDay int         `json:"max_runs_per_day"`
	RunsToday     int         `json:"runs_today"`
	Rooms         []AgentRoom `json:"rooms"`
	Runner        AgentRunner `json:"runner"`
	CreatedAt     time.Time   `json:"created_at"`
	UpdatedAt     time.Time   `json:"updated_at"`
	// DeletedAt is when the agent was deleted (0081): it is disabled, in no
	// room, and left out of lists unless asked for.
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
	// Runtime, Model and Effort above are the active profile's (0037).
	// ActiveProfile names it; Profiles are all of them, oldest first.
	ActiveProfile   string         `json:"active_profile"`
	ActiveProfileID string         `json:"active_profile_id"`
	Profiles        []AgentProfile `json:"profiles"`
	// PinKeyID is the runner the agent is pinned to (0067), "" for any of
	// its owner's runners; Runner describes it.
	PinKeyID string `json:"-"`
	// Warnings are the risky setups of a full-access agent (0107), for
	// its owner only; set by the API, never stored.
	Warnings []agentrisk.Warning `json:"warnings,omitempty"`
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
// For an agent pinned to a runner (0067) it is that runner: Online only
// when it is online and reports the agent's runtime.
type AgentRunner struct {
	Online bool       `json:"online"`
	Name   string     `json:"name,omitempty"`
	SeenAt *time.Time `json:"seen_at,omitempty"`
	// Pinned: the agent runs only on this runner, whose key is KeyID.
	// MissingRuntime: it does not report the agent's runtime, so the
	// agent's runs wait until it does.
	Pinned         bool   `json:"pinned,omitempty"`
	KeyID          string `json:"key_id,omitempty"`
	MissingRuntime bool   `json:"missing_runtime,omitempty"`
	// Environment and Notes are what the pinned runner reported about its
	// computer and its owner's notes for it (shown to the owner only).
	Environment *RunnerEnvironment `json:"environment,omitempty"`
	Notes       string             `json:"notes,omitempty"`
}

// RunnerFresh is how recently a runner must have reported to count as online.
const RunnerFresh = 90 * time.Second

// runnerOnlineSQL is an SQL condition: the member owner has a runner whose key
// is live and which reported the runtime within RunnerFresh, and which is
// the runner pin when pin is not NULL (an agent pinned to a runner, 0067).
// All three arguments are SQL expressions.
func runnerOnlineSQL(owner, runtime, pin string) string {
	return `EXISTS (SELECT 1 FROM runners u JOIN api_keys k ON k.id = u.key_id AND k.revoked_at IS NULL
		AND (k.expires_at IS NULL OR k.expires_at > now())
		WHERE u.member_id = ` + owner + ` AND u.runtimes ? ` + runtime + `
		  AND (` + pin + ` IS NULL OR u.key_id = ` + pin + `) AND u.remove_requested_at IS NULL
		  AND u.seen_at > now() - interval '` + strconv.Itoa(int(RunnerFresh.Seconds())) + ` seconds')`
}

// countedRunSQL selects the runs of agent that count against its daily
// limit: those created in the last 24 hours that were claimed or still may
// be. Runs refused for the limit, or failed for want of a runner, never ran
// and do not count.
func countedRunSQL(agent string) string {
	return `SELECT count(*) FROM agent_runs c WHERE c.agent_id = ` + agent + ` AND c.created_at > now() - interval '24 hours'
		AND (c.started_at IS NOT NULL OR c.status IN ('queued', 'running'))`
}

// underLimitSQL is an SQL condition: the agent (alias g of agents) has not
// reached its daily run limit.
func underLimitSQL(g string) string {
	return `(` + g + `.max_runs_per_day = 0 OR (` + countedRunSQL(g+".member_id") + `) < ` + g + `.max_runs_per_day)`
}

var agentCols = `m.id, m.handle, m.name, ` + avatarExpr("m") + `, m.status, m.kind, o.id, o.handle, o.name,
	g.runtime, g.model, g.effort, COALESCE(g.active_profile_id::text, ''), g.role, g.instructions, g.scopes, g.access, g.mention_policy, g.shared, g.share_steps, g.max_runs_per_day, g.created_at, g.updated_at,
	COALESCE(g.runner_key_id::text, ''), m.deleted_at, g.image_model`

const agentFrom = ` FROM agents g JOIN members m ON m.id = g.member_id JOIN members o ON o.id = m.owner_id`

func scanAgent(r pgx.Row) (Agent, error) {
	var a Agent
	err := r.Scan(&a.ID, &a.Handle, &a.Name, &a.Avatar, &a.Status, &a.Kind, &a.Owner.ID, &a.Owner.Handle, &a.Owner.Name,
		&a.Runtime, &a.Model, &a.Effort, &a.ActiveProfileID, &a.Role, &a.Instructions, &a.Scopes, &a.Access, &a.MentionPolicy, &a.Shared, &a.ShareSteps, &a.MaxRunsPerDay, &a.CreatedAt, &a.UpdatedAt,
		&a.PinKeyID, &a.DeletedAt, &a.ImageModel)
	a.Rooms = []AgentRoom{}
	a.Profiles = []AgentProfile{}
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
	rows, err = s.Pool.Query(ctx, `SELECT c.agent_id::text, count(*) FROM agent_runs c WHERE c.agent_id = ANY($1::uuid[])
		AND c.created_at > now() - interval '24 hours' AND (c.started_at IS NOT NULL OR c.status IN ('queued', 'running'))
		GROUP BY c.agent_id`, ids)
	if err != nil {
		return err
	}
	for rows.Next() {
		var mid string
		var n int
		if err := rows.Scan(&mid, &n); err != nil {
			rows.Close()
			return err
		}
		as[idx[mid]].RunsToday = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if err := s.fillProfiles(ctx, as, idx); err != nil {
		return err
	}
	for i := range as {
		if as[i].PinKeyID != "" {
			if err := s.fillPinnedRunner(ctx, &as[i]); err != nil {
				return err
			}
			continue
		}
		var name string
		var seen time.Time
		err := s.Pool.QueryRow(ctx, `SELECT CASE WHEN u.name <> '' THEN u.name ELSE u.hostname END, u.seen_at FROM runners u
			JOIN api_keys k ON k.id = u.key_id AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now())
			WHERE u.member_id = $1 AND u.runtimes ? $2 ORDER BY u.seen_at DESC LIMIT 1`, as[i].Owner.ID, as[i].Runtime).Scan(&name, &seen)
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
	ShareSteps    bool
	MaxRunsPerDay int
	// ImageModel is the agent's image model (0096), "" for none.
	ImageModel string
	// RunnerKeyID pins it to one of the owner's runners (0067); "" for any.
	RunnerKeyID string
}

// CreateAgent creates an agent member and its settings. A taken handle, or
// one a person gave up in the last 30 days (0046), is ErrConflict.
func (s *Store) CreateAgent(ctx context.Context, n NewAgent) (Agent, error) {
	var id string
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if err := agentHandleFree(ctx, tx, "", n.Handle); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `INSERT INTO members (kind, owner_id, handle, name) VALUES ('agent', $1, $2, $3) RETURNING id`,
			n.OwnerID, n.Handle, n.Name).Scan(&id)
		if isUnique(err) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if n.MentionPolicy == "" {
			n.MentionPolicy = "owner"
		}
		_, err = tx.Exec(ctx, `INSERT INTO agents (member_id, runtime, model, effort, instructions, scopes, access, mention_policy, shared, share_steps, role, max_runs_per_day, runner_key_id, image_model)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, NULLIF($13, '')::uuid, $14)`, id, n.Runtime, n.Model, n.Effort, n.Instructions, n.Scopes, n.Access, n.MentionPolicy, n.Shared, n.ShareSteps, n.Role, n.MaxRunsPerDay, n.RunnerKeyID, n.ImageModel)
		if err != nil {
			return err
		}
		// Its settings are its first profile, A, and that one is active.
		_, err = tx.Exec(ctx, `WITH p AS (INSERT INTO agent_profiles (agent_id, name, runtime, model, effort) VALUES ($1, $2, $3, $4, $5) RETURNING id)
			UPDATE agents SET active_profile_id = (SELECT id FROM p) WHERE member_id = $1`, id, FirstProfile, n.Runtime, n.Model, n.Effort)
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
// agent when all is set (admin). Deleted agents are left out unless
// withDeleted (0081).
func (s *Store) ListAgents(ctx context.Context, personID string, all, withDeleted bool) ([]Agent, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+agentCols+agentFrom+`
		WHERE ($2 OR o.id = $1 OR (g.shared AND m.status = 'active')) AND ($3 OR m.deleted_at IS NULL)
		ORDER BY o.id <> $1, m.status, lower(m.name)`, personID, all, withDeleted)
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
	ShareSteps    *bool
	MaxRunsPerDay *int
	Status        *string
	// ImageModel sets the agent's image model (0096); "" removes it.
	ImageModel *string
	// ActiveProfile, the id of one of the agent's profiles, makes it the
	// active one (0037). Runtime, Model and Effort then change that
	// profile; without it, the profile active now.
	ActiveProfile *string
	// Runner pins the agent to the runner with this key (0067); "" unpins
	// it (any of the owner's runners).
	Runner *string
}

// UpdateAgent applies p.
func (s *Store) UpdateAgent(ctx context.Context, id string, p AgentPatch) (Agent, error) {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if p.Handle != nil {
			if err := agentHandleFree(ctx, tx, id, *p.Handle); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE members SET name = COALESCE($2, name), handle = COALESCE($3, handle),
			status = COALESCE($4, status),
			deleted_at = CASE WHEN $4 = 'active' THEN NULL ELSE deleted_at END,
			updated_at = now() WHERE id = $1 AND kind = 'agent'`, id, p.Name, p.Handle, p.Status)
		if isUnique(err) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if p.ActiveProfile != nil {
			if err := switchProfile(ctx, tx, id, *p.ActiveProfile); err != nil {
				return err
			}
		}
		var scopes any
		if p.Scopes != nil {
			scopes = p.Scopes
		}
		tag, err := tx.Exec(ctx, `UPDATE agents SET runtime = COALESCE($2, runtime), model = COALESCE($3, model), effort = COALESCE($4, effort),
			instructions = COALESCE($5, instructions), scopes = COALESCE($6::text[], scopes), access = COALESCE($7, access),
			mention_policy = COALESCE($8, mention_policy), shared = COALESCE($9, shared), share_steps = COALESCE($10, share_steps), role = COALESCE($11, role),
			max_runs_per_day = COALESCE($12, max_runs_per_day),
			runner_key_id = CASE WHEN $13::text IS NULL THEN runner_key_id ELSE NULLIF($13::text, '')::uuid END,
			image_model = COALESCE($14, image_model),
			updated_at = now() WHERE member_id = $1`,
			id, p.Runtime, p.Model, p.Effort, p.Instructions, scopes, p.Access, p.MentionPolicy, p.Shared, p.ShareSteps, p.Role, p.MaxRunsPerDay, p.Runner, p.ImageModel)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if p.Runtime != nil || p.Model != nil || p.Effort != nil {
			// They are the active profile's settings: keep it in step.
			if _, err := tx.Exec(ctx, `UPDATE agent_profiles p SET runtime = g.runtime, model = g.model, effort = g.effort, updated_at = now()
				FROM agents g WHERE g.member_id = $1 AND p.id = g.active_profile_id`, id); err != nil {
				return err
			}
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

// AddScopesToAgents adds scopes to every active (not disabled or deleted)
// agent ownerID owns that lacks any of them, and returns the handles of
// those it changed, in order (0090). Runs claimed from now on get them.
func (s *Store) AddScopesToAgents(ctx context.Context, ownerID string, scopes []string) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `UPDATE agents g
		SET scopes = g.scopes || ARRAY(SELECT x FROM unnest($2::text[]) AS x WHERE NOT x = ANY(g.scopes)), updated_at = now()
		FROM members m
		WHERE m.id = g.member_id AND m.owner_id = $1 AND m.kind = 'agent' AND m.status = 'active' AND m.deleted_at IS NULL
			AND NOT g.scopes @> $2::text[]
		RETURNING m.handle`, ownerID, scopes)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	slices.Sort(out)
	return out, err
}

// RetireAgent disables an agent, removes it from every room and cancels its
// open runs. Its messages stay.
func (s *Store) RetireAgent(ctx context.Context, id string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE members SET status = 'disabled', deleted_at = now(), updated_at = now() WHERE id = $1 AND kind = 'agent'`, id)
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
			avatar_version = avatar_version + 1, updated_at = now()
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
	// Version is the kolo version the runner reported; KeyLabel names its key.
	Version  string    `json:"version"`
	KeyLabel string    `json:"key_label"`
	SeenAt   time.Time `json:"seen_at"`
	Online   bool      `json:"online"`
	// Concurrency is the runner's --concurrency (0: it did not say), and
	// Workers its worker processes, as of its last report (0038).
	Concurrency int            `json:"concurrency"`
	Workers     []RunnerWorker `json:"workers"`
	// Kinds are the claim kinds it takes besides agent runs (git_status,
	// task_job: kolo runner --pipeline), as of its last report (0050).
	Kinds []string `json:"kinds"`
	// Tasks are the active pipeline tasks whose worktree is on this
	// runner (their home runner, 0055).
	Tasks []RunnerTask `json:"tasks"`
	// Environment is what it reported about its computer (nil from a kolo
	// before 0067), Notes its owner's notes for it, and Agents the handles
	// of the agents pinned to it (0067).
	Environment *RunnerEnvironment `json:"environment"`
	Notes       string             `json:"notes"`
	Agents      []string           `json:"agents"`
}

// RunnerWorker is one worker process of a runner (0040): the active one,
// or an old one draining after `kolo runner reload`.
type RunnerWorker struct {
	Pid          int        `json:"pid"`
	Version      string     `json:"version,omitempty"`
	State        string     `json:"state"`
	Concurrency  int        `json:"concurrency,omitempty"`
	DrainStarted *time.Time `json:"drain_started,omitempty"`
	// Runs are the ids of its runs in progress.
	Runs []string `json:"runs"`
}

// RunnerLoad is what a runner reports about its capacity with a heartbeat.
type RunnerLoad struct {
	Concurrency int
	Workers     []RunnerWorker
	// Kinds are the claim kinds the runner takes (0050); nil for none.
	Kinds []string
	// Environment is what the runner says about its computer, and Notes
	// its owner's notes for it (0067); nil and "" from an older kolo.
	Environment *RunnerEnvironment
	Notes       string
	// RuntimesHash is the runner's hash of its runtimes report (0118),
	// and KeepRuntimes keeps the stored report: the heartbeat left it out
	// because the hash had not changed.
	RuntimesHash string
	KeepRuntimes bool
}

// RunnerHeartbeat records that a runner is alive and what it can run.
func (s *Store) RunnerHeartbeat(ctx context.Context, keyID, memberID, name, hostname, version string, runtimes json.RawMessage) error {
	return s.RunnerReport(ctx, keyID, memberID, name, hostname, version, runtimes, RunnerLoad{})
}

// RunnerReport is RunnerHeartbeat with the runner's cap and workers.
func (s *Store) RunnerReport(ctx context.Context, keyID, memberID, name, hostname, version string, runtimes json.RawMessage, load RunnerLoad) error {
	if len(runtimes) == 0 {
		runtimes = json.RawMessage(`{}`)
	}
	if load.Workers == nil {
		load.Workers = []RunnerWorker{}
	}
	workers, err := json.Marshal(load.Workers)
	if err != nil {
		return err
	}
	if load.Kinds == nil {
		load.Kinds = []string{}
	}
	env := []byte(`{}`)
	if load.Environment != nil {
		if env, err = json.Marshal(load.Environment); err != nil {
			return err
		}
	}
	_, err = s.Pool.Exec(ctx, `INSERT INTO runners (key_id, member_id, name, hostname, runtimes, version, concurrency, workers, kinds, environment, notes, runtimes_hash, seen_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, CASE WHEN $13 THEN '' ELSE $12 END, now())
		ON CONFLICT (key_id) DO UPDATE SET name = EXCLUDED.name, hostname = EXCLUDED.hostname,
			runtimes = CASE WHEN $13 THEN runners.runtimes ELSE EXCLUDED.runtimes END,
			runtimes_hash = CASE WHEN $13 THEN runners.runtimes_hash ELSE EXCLUDED.runtimes_hash END,
			version = EXCLUDED.version, concurrency = EXCLUDED.concurrency, workers = EXCLUDED.workers, kinds = EXCLUDED.kinds,
			environment = EXCLUDED.environment, notes = EXCLUDED.notes, seen_at = now()`,
		keyID, memberID, name, hostname, runtimes, version, load.Concurrency, workers, load.Kinds, env, load.Notes, load.RuntimesHash, load.KeepRuntimes)
	return err
}

// RunnerRuntimesHash is the hash of the runtimes report last stored for
// the runner, "" when there is none (0118).
func (s *Store) RunnerRuntimesHash(ctx context.Context, keyID string) (string, error) {
	var h string
	err := s.Pool.QueryRow(ctx, `SELECT runtimes_hash FROM runners WHERE key_id = $1`, keyID).Scan(&h)
	if err == pgx.ErrNoRows {
		return "", nil
	}
	return h, err
}

// Runners lists a person's runners whose keys are live, most recently seen
// first.
func (s *Store) Runners(ctx context.Context, memberID string) ([]Runner, error) {
	// Runners asked to remove themselves that went offline instead are
	// forgotten now (0088).
	if err := s.finishRemovals(ctx, memberID); err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT u.key_id, u.member_id, u.name, u.hostname, u.runtimes, u.version, k.label, u.seen_at,
		u.concurrency, u.workers, u.kinds, u.environment, u.notes,
		COALESCE((SELECT array_agg(am.handle ORDER BY am.handle) FROM agents ag JOIN members am ON am.id = ag.member_id
			WHERE ag.runner_key_id = u.key_id AND am.status = 'active'), '{}')
		FROM runners u
		JOIN api_keys k ON k.id = u.key_id AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now())
		WHERE u.member_id = $1 AND u.remove_requested_at IS NULL ORDER BY u.seen_at DESC`, memberID)
	if err != nil {
		return nil, err
	}
	us, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Runner, error) {
		var u Runner
		var workers, env []byte
		err := r.Scan(&u.KeyID, &u.MemberID, &u.Name, &u.Hostname, &u.Runtimes, &u.Version, &u.KeyLabel, &u.SeenAt, &u.Concurrency, &workers, &u.Kinds,
			&env, &u.Notes, &u.Agents)
		u.Online = time.Since(u.SeenAt) < RunnerFresh
		if err == nil && json.Unmarshal(workers, &u.Workers) != nil {
			u.Workers = nil
		}
		if u.Workers == nil {
			u.Workers = []RunnerWorker{}
		}
		u.Environment = decodeEnvironment(env)
		return u, err
	})
	if err != nil || len(us) == 0 {
		return us, err
	}
	pinned, err := s.runnerTasks(ctx, memberID)
	if err != nil {
		return nil, err
	}
	for i := range us {
		us[i].Tasks = pinned[us[i].KeyID]
		if us[i].Tasks == nil {
			us[i].Tasks = []RunnerTask{}
		}
	}
	return us, nil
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
	// The run's next step and what the server did when it ended (0060):
	// NextStep is what the agent gave with update_task; EndAction,
	// EndReason and EndBy the decision ("" when none was made).
	NextStep  string `json:"next_step,omitempty"`
	EndAction string `json:"end_action,omitempty"`
	EndReason string `json:"end_reason,omitempty"`
	EndBy     string `json:"end_by,omitempty"`
	// ScheduleID and Schedule are the schedule that fired a run with
	// reason "schedule" (0126), and its name.
	ScheduleID string `json:"schedule_id,omitempty"`
	Schedule   string `json:"schedule,omitempty"`
	// WakeText is the request of a run a rule woke, with no trigger
	// message (0153): a status change, the lead's queue, a continue.
	WakeText string `json:"wake_text,omitempty"`
	// Usage is what the run used, as kolo reported it (0097); nil when it
	// reported none. Only the agent's owner sees it.
	Usage *RunUsage `json:"usage,omitempty"`

	usageScan *usageScan
}

const runCols = `x.id, x.agent_id, m.handle, x.room_id, r.slug, x.message_id, x.thread_id, x.reason, x.status, x.attempts,
	x.reply_message_id, x.error, x.created_at, x.started_at, x.finished_at, x.next_step, x.end_action, x.end_reason, x.end_by,
	COALESCE(x.schedule_id::text, ''), COALESCE((SELECT sc.name FROM agent_schedules sc WHERE sc.id = x.schedule_id), ''), x.wake_text, ` + usageCols

const runFrom = ` FROM agent_runs x JOIN members m ON m.id = x.agent_id JOIN rooms r ON r.id = x.room_id`

func scanRun(row pgx.Row) (Run, error) {
	var x Run
	err := row.Scan(x.dest()...)
	x.Usage = x.usageScan.usage()
	return x, notFound(err)
}

// dest is what runCols scan into; usage fills Usage after the scan.
func (x *Run) dest(more ...any) []any {
	x.usageScan = &usageScan{}
	d := append([]any{&x.ID, &x.AgentID, &x.AgentHandle, &x.RoomID, &x.Room, &x.MessageID, &x.ThreadID, &x.Reason, &x.Status, &x.Attempts,
		&x.ReplyMessageID, &x.Error, &x.CreatedAt, &x.StartedAt, &x.FinishedAt, &x.NextStep, &x.EndAction, &x.EndReason, &x.EndBy, &x.ScheduleID, &x.Schedule, &x.WakeText},
		x.usageScan.dest()...)
	return append(d, more...)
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

// runBudget locks the agent's settings row and reports its daily run limit
// and how many runs count against it now (0, 0 when there is no limit).
func runBudget(ctx context.Context, q querier, agentID string) (limit, used int, err error) {
	if err = q.QueryRow(ctx, `SELECT max_runs_per_day FROM agents WHERE member_id = $1 FOR UPDATE`, agentID).Scan(&limit); err != nil {
		return 0, 0, err
	}
	if limit == 0 {
		return 0, 0, nil
	}
	err = q.QueryRow(ctx, countedRunSQL("$1"), agentID).Scan(&used)
	return limit, used, err
}

// LimitError is the error a run gets when its agent has used its daily runs.
func LimitError(handle string, limit int) string {
	return fmt.Sprintf("@%s reached its limit of %d runs a day; its owner can raise max_runs_per_day, or it runs again once older runs are 24 hours old", handle, limit)
}

// insertRun queues a run, or, when the agent has used its daily runs,
// records it as failed at once so the room and the runs list say why.
func insertRun(ctx context.Context, tx pgx.Tx, agentID, roomID, msgID, threadID, reason string) error {
	return insertTaskRun(ctx, tx, agentID, roomID, msgID, threadID, reason, "")
}

// insertTaskRun is insertRun for a run that belongs to task taskID ("" for
// none, or for a run whose trigger shows its task: see RunTask).
func insertTaskRun(ctx context.Context, tx pgx.Tx, agentID, roomID, msgID, threadID, reason, taskID string) error {
	limit, used, err := runBudget(ctx, tx, agentID)
	if err != nil {
		return err
	}
	status, errText := "queued", ""
	if limit > 0 && used >= limit {
		var handle string
		if err := tx.QueryRow(ctx, `SELECT handle FROM members WHERE id = $1`, agentID).Scan(&handle); err != nil {
			return err
		}
		status, errText = "failed", LimitError(handle, limit)
	}
	var id string
	err = tx.QueryRow(ctx, `INSERT INTO agent_runs (agent_id, room_id, message_id, thread_id, reason, status, error, finished_at, task_id)
		VALUES ($1, $2, $3, NULLIF($4,'')::uuid, $5, $6, $7, CASE WHEN $6 = 'failed' THEN now() END, NULLIF($8,'')::uuid) RETURNING id`,
		agentID, roomID, msgID, threadID, reason, status, errText, taskID).Scan(&id)
	if err != nil {
		return err
	}
	return emitRun(ctx, tx, id)
}

// emitRun tells the room about a run's status. A queued run whose owner has
// no runner online for its runtime carries "offline": true, so the room can
// say it will answer when the runner reconnects.
func emitRun(ctx context.Context, q querier, runID string) error {
	var (
		roomID, slug, status, errText, agentID, handle, name, avatar, reason, ownerID, schedule string
		thread, msg                                                                             *string
		online                                                                                  bool
	)
	err := q.QueryRow(ctx, `SELECT x.room_id, r.slug, x.status, x.error, x.thread_id, x.message_id, x.reason, m.id, m.handle, m.name, `+avatarExpr("m")+`, m.owner_id::text,
		`+runnerOnlineSQL("m.owner_id", "g.runtime", "g.runner_key_id")+`,
		COALESCE((SELECT sc.name FROM agent_schedules sc WHERE sc.id = x.schedule_id), '')
		FROM agent_runs x JOIN rooms r ON r.id = x.room_id JOIN members m ON m.id = x.agent_id JOIN agents g ON g.member_id = m.id
		WHERE x.id = $1`, runID).
		Scan(&roomID, &slug, &status, &errText, &thread, &msg, &reason, &agentID, &handle, &name, &avatar, &ownerID, &online, &schedule)
	if err != nil {
		return err
	}
	_, err = emit(ctx, q, roomID, "", "agent.run", map[string]any{
		"run_id": runID, "room": slug, "status": status, "reason": reason, "error": errText, "thread_id": thread, "message_id": msg,
		"offline": status == "queued" && !online,
		// The schedule that fired the run (0126), for "working (scheduled: …)".
		"schedule": schedule,
		// owner_id lets the stream send the event to the agent's owner
		// even when they are not in the room, for the agents activity page
		// (0038).
		"agent": map[string]any{"id": agentID, "handle": handle, "name": name, "avatar": avatar, "owner_id": ownerID},
	})
	if err != nil {
		return err
	}
	return syncRunStatus(ctx, q, runID)
}

// ExpireQueuedRuns fails runs that have been queued longer than ttl and
// cannot start: their owner has no runner online for the agent's runtime,
// or the agent can no longer run there (it left the room, or it or the room
// is no longer active). A run waiting behind its agent's previous run, with
// a runner online, keeps waiting. It returns how many runs it failed.
func (s *Store) ExpireQueuedRuns(ctx context.Context, ttl time.Duration) (int, error) {
	var n int
	err := s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `WITH stale AS (
			SELECT x.id, m.handle, `+runnerOnlineSQL("m.owner_id", "g.runtime", "COALESCE(x.bound_runner_key_id, g.runner_key_id)")+` AS online,
				(SELECT `+runnerNameSQL("pu")+` FROM runners pu WHERE pu.key_id = g.runner_key_id) AS pin,
				(SELECT `+runnerNameSQL("bu")+` FROM runners bu WHERE bu.key_id = x.bound_runner_key_id) AS bound,
				(m.status = 'active' AND r.status = 'active' AND r.retired_at IS NULL AND EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = x.room_id AND rm.member_id = x.agent_id)) AS can_run
			FROM agent_runs x JOIN members m ON m.id = x.agent_id JOIN agents g ON g.member_id = m.id JOIN rooms r ON r.id = x.room_id
			WHERE x.status = 'queued' AND x.created_at < now() - make_interval(secs => $1)
			FOR UPDATE OF x SKIP LOCKED)
			UPDATE agent_runs x SET status = 'failed', finished_at = now(), lease_until = NULL,
				error = CASE WHEN NOT stale.can_run THEN '@' || stale.handle || ' can no longer run in this room'
					WHEN stale.bound IS NOT NULL THEN 'runner ' || stale.bound || ' fired this scheduled run, then went offline before running it'
					WHEN stale.pin IS NOT NULL THEN '@' || stale.handle || ' is pinned to runner ' || stale.pin || ', which was offline'
					ELSE 'no runner was online for @' || stale.handle END
			FROM stale WHERE x.id = stale.id AND (NOT stale.online OR NOT stale.can_run)
			RETURNING x.id`, ttl.Seconds())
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
		n = len(ids)
		return nil
	})
	return n, err
}

// RunnerOnline reports whether ownerID has a runner online for runtime.
func (s *Store) RunnerOnline(ctx context.Context, ownerID, runtime string) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, `SELECT `+runnerOnlineSQL("$1::uuid", "$2::text", "NULL::uuid"), ownerID, runtime).Scan(&ok)
	return ok, err
}

// RunToken is the key minted for one run.
type RunToken struct {
	Label string
	Hash  []byte
	Hint  string
}

// claimArgs are ClaimRunLive's query arguments: $4 (one_shot) only for a
// live claim, the only query that names it.
func claimArgs(live bool, ownerID string, runtimes []string, runnerKeyID string, oneShot []string) []any {
	args := []any{ownerID, runtimes, runnerKeyID}
	if live {
		if oneShot == nil {
			oneShot = []string{}
		}
		args = append(args, oneShot)
	}
	return args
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
// given runtimes, to a runner. An agent runs one thing at a time. An agent
// pinned to a runner (0067) is run only by that runner. A coder's
// run for a pipeline task whose worktree is on another of the owner's
// runners is left for that runner (0055). Runs whose
// runner stopped heartbeating are requeued once, then failed. tok is the
// run token to mint for the agent.
func (s *Store) ClaimRun(ctx context.Context, runnerKeyID, ownerID string, runtimes []string, tok RunToken) (*ClaimedRun, error) {
	return s.ClaimRunLive(ctx, runnerKeyID, ownerID, runtimes, tok, false)
}

// coderRunSQL: run alias a is a coder's task run (0175): its task's
// assignee or claimant is the run's agent, the task's team has no
// pipeline, and it isn't the lead's queue wake. %s is the run's task
// (runTaskSQL for that alias).
const coderRunSQL = `(%[1]s.reason <> 'queue' AND EXISTS (SELECT 1 FROM tasks ct WHERE ct.id = %[2]s
	AND (ct.assignee_member_id = %[1]s.agent_id OR ct.claimed_member_id = %[1]s.agent_id)
	AND NOT EXISTS (SELECT 1 FROM teams ctm WHERE ctm.id = ct.team_id AND ctm.pipeline)))`

// liveBusySQL is ClaimRun's rule for which running runs keep an agent's
// queued run x waiting. Runners without live runtimes: any running run of
// the agent (one at a time). A runner with live runtimes (0173, 0181)
// runs an agent in several rooms at once, so only a run in x's room
// counts, and even that one doesn't when both are the agent's coder task
// runs and it is the only one there: x is delivered into the running
// turn's live session (steered in, or held for its boundary), not run
// after it as a cold start. Except for the agents the runner names in
// $4 (one_shot, 0187): it runs their coder runs one-shot, so it couldn't
// deliver x, and x would wait for the running run and then run on its own
// as a second run of the queue.
func liveBusySQL(live bool) string {
	if !live {
		return `EXISTS (SELECT 1 FROM agent_runs y WHERE y.agent_id = x.agent_id AND y.status = 'running')`
	}
	ySQL := strings.ReplaceAll(runTaskSQL, "x.", "y.")
	return `EXISTS (SELECT 1 FROM agent_runs y WHERE y.agent_id = x.agent_id AND y.status = 'running' AND y.room_id = x.room_id
		AND NOT (NOT (x.agent_id::text = ANY($4::text[])) AND ` + fmt.Sprintf(coderRunSQL, "x", runTaskSQL) + ` AND ` + fmt.Sprintf(coderRunSQL, "y", ySQL) + `
			AND (SELECT count(*) FROM agent_runs z WHERE z.agent_id = x.agent_id AND z.room_id = x.room_id AND z.status = 'running') < 2))`
}

// ClaimRunLive is ClaimRun for a runner that says whether it has live
// runtimes (the claim's "live" kind): see liveBusySQL. oneShot are the
// agents (ids) whose coder runs it runs one-shot (0187).
func (s *Store) ClaimRunLive(ctx context.Context, runnerKeyID, ownerID string, runtimes []string, tok RunToken, live bool, oneShot ...string) (*ClaimedRun, error) {
	var out *ClaimedRun
	// snap is the agent's profile as the run is claimed: a switch after
	// this applies from its next run, never to this one (0037).
	var snap Agent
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
		err = tx.QueryRow(ctx, `SELECT x.id, x.agent_id, x.attempts, g.runtime, g.model, g.effort, COALESCE(g.active_profile_id::text, '') FROM agent_runs x
			JOIN members m ON m.id = x.agent_id AND m.status = 'active'
			JOIN agents g ON g.member_id = x.agent_id
			JOIN rooms r ON r.id = x.room_id AND r.status = 'active' AND r.retired_at IS NULL
			JOIN room_members rm ON rm.room_id = x.room_id AND rm.member_id = x.agent_id
			WHERE x.status = 'queued' AND m.owner_id = $1 AND g.runtime = ANY($2)
			  AND (g.runner_key_id IS NULL OR g.runner_key_id = $3::uuid)
			  AND (x.bound_runner_key_id IS NULL OR x.bound_runner_key_id = $3::uuid)
			  AND NOT `+liveBusySQL(live)+`
			  AND NOT EXISTS (SELECT 1 FROM tasks pt WHERE pt.id = `+runTaskSQL+` AND `+pinnedAwaySQL("x.agent_id", "$1", "$3::uuid")+`)
			ORDER BY x.created_at LIMIT 1 FOR UPDATE OF x SKIP LOCKED`, claimArgs(live, ownerID, runtimes, runnerKeyID, oneShot)...).
			Scan(&runID, &agentID, &attempts, &snap.Runtime, &snap.Model, &snap.Effort, &snap.ActiveProfileID)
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
			lease_until = now() + make_interval(secs => $4), started_at = now(), error = '', watch_url = '' WHERE id = $1`, runID, runnerKeyID, tokID, int(LeaseFor.Seconds()))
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
	if err == nil {
		out.Agent.Runtime, out.Agent.Model, out.Agent.Effort = snap.Runtime, snap.Model, snap.Effort
		out.Agent.ActiveProfileID = snap.ActiveProfileID
		for i := range out.Agent.Profiles {
			p := &out.Agent.Profiles[i]
			p.Active = p.ID == snap.ActiveProfileID
			if p.Active {
				out.Agent.ActiveProfile = p.Name
			}
		}
	}
	return out, err
}

// HeartbeatRun extends a running run's lease, and its token's life by
// RunTokenTTL, so a long run keeps a working token (0064). budgetSeconds,
// when positive, is the budget the runner gave the agent. It returns the
// run's last progress report (nil when none), which the runner counts as
// progress. A run that is no longer running (cancelled, or failed after
// its lease ran out) is ErrConflict.
func (s *Store) HeartbeatRun(ctx context.Context, runID, runnerKeyID string, budgetSeconds int) (*RunProgress, error) {
	var at, eta *time.Time
	var doing string
	var tok *string
	var pcti *int
	err := s.Pool.QueryRow(ctx, `UPDATE agent_runs SET lease_until = now() + make_interval(secs => $3),
			budget_seconds = CASE WHEN $4 > 0 THEN $4 ELSE budget_seconds END
		WHERE id = $1 AND runner_key_id = $2 AND status = 'running'
		RETURNING progress_at, progress_doing, progress_eta_at, progress_percent, token_key_id::text`,
		runID, runnerKeyID, int(LeaseFor.Seconds()), max(0, min(budgetSeconds, 7*24*3600))).Scan(&at, &doing, &eta, &pcti, &tok)
	if err == pgx.ErrNoRows {
		return nil, ErrConflict
	}
	if err != nil {
		return nil, notFound(err)
	}
	if tok != nil {
		if _, err := s.Pool.Exec(ctx, `UPDATE api_keys SET expires_at = GREATEST(expires_at, now() + make_interval(secs => $2))
			WHERE id = $1 AND revoked_at IS NULL`, *tok, int(RunTokenTTL.Seconds())); err != nil {
			return nil, err
		}
	}
	return progressOf(at, doing, eta, pcti), nil
}

// FinishRun records a run's outcome and revokes its token. When status is
// "cancelled", it records usage on an already-cancelled run held by this
// runner (0101: a stopped run's usage is still recorded).
func (s *Store) FinishRun(ctx context.Context, runID, runnerKeyID, status, errText, replyID string, usage *UsageReport) (Run, error) {
	var out Run
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if status == "cancelled" {
			var usageAt *time.Time
			err := tx.QueryRow(ctx, `SELECT usage_at FROM agent_runs WHERE id = $1 AND runner_key_id = $2 AND status = 'cancelled' FOR UPDATE`,
				runID, runnerKeyID).Scan(&usageAt)
			if err == pgx.ErrNoRows {
				return ErrConflict
			}
			if err != nil {
				return notFound(err)
			}
			if usage != nil && usageAt == nil {
				if err := recordRunUsage(ctx, tx, runID, usage); err != nil {
					return err
				}
			}
			out, err = scanRun(tx.QueryRow(ctx, `SELECT `+runCols+runFrom+` WHERE x.id = $1`, runID))
			return err
		}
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
		if usage != nil {
			if err := recordRunUsage(ctx, tx, runID, usage); err != nil {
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
func (s *Store) RunContext(ctx context.Context, roomID string, trigger Message, limit int, notBefore time.Time) ([]Message, error) {
	if trigger.ThreadID != nil {
		root, err := s.MessageByID(ctx, *trigger.ThreadID)
		if err != nil {
			return nil, err
		}
		replies, err := s.ListMessages(ctx, roomID, ListOptions{ThreadID: *trigger.ThreadID, Limit: limit - 1, NotBefore: notBefore})
		if err != nil {
			return nil, err
		}
		return append([]Message{root}, replies...), nil
	}
	return s.ListMessages(ctx, roomID, ListOptions{Limit: limit, NotBefore: notBefore})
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
// latest, newest first. A run's usage is kept only for viewerID's own
// agents (0097).
func (s *Store) RunsInRoom(ctx context.Context, roomID, viewerID string, active bool, limit int) ([]RoomRun, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+runCols+`, m.id, m.handle, m.name, `+avatarExpr("m")+`, m.kind, COALESCE(m.owner_id::text, '')`+runFrom+`
		WHERE x.room_id = $1 AND (NOT $2 OR x.status IN ('queued', 'running')) ORDER BY x.created_at DESC LIMIT $3`, roomID, active, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (RoomRun, error) {
		var x RoomRun
		var owner string
		err := r.Scan(x.Run.dest(&x.Agent.ID, &x.Agent.Handle, &x.Agent.Name, &x.Agent.Avatar, &x.Agent.Kind, &owner)...)
		if owner != "" && owner == viewerID {
			x.Usage = x.usageScan.usage()
		}
		return x, err
	})
}
