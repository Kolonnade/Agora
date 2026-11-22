package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Pinning an agent to a runner, and what a runner's computer is like (0067).
// An agent pinned to a runner (agents.runner_key_id) is run only by that
// runner: ClaimRun, the runner's heartbeat and every "is a runner online
// for it" check (runnerOnlineSQL) look at that runner only. When it is
// offline the agent's runs wait. A runner reports its computer's
// environment and its owner's notes with each heartbeat; the Runners page
// and the agent page show them, and kolo gives them to every run.

// RunnerEnvironment is what a runner reports about its computer: no
// secrets, environment values or user names.
type RunnerEnvironment struct {
	// OS is darwin or linux; OSVersion e.g. "macOS 15.1" or "Debian
	// GNU/Linux 12 (bookworm)"; Arch e.g. arm64; Hardware the model when
	// known (e.g. "Mac16,10" or "Raspberry Pi 5 Model B Rev 1.0").
	OS        string `json:"os"`
	OSVersion string `json:"os_version,omitempty"`
	Arch      string `json:"arch"`
	Hardware  string `json:"hardware,omitempty"`
	CPUs      int    `json:"cpus"`
	MemoryMB  int    `json:"memory_mb"`
	// Sandbox is the outer sandbox (seatbelt, bwrap or none), Network its
	// network rule for workspace runs (allow-list: localhost and the
	// allowed hosts only; open).
	Sandbox string `json:"sandbox"`
	Network string `json:"network"`
	// Tools are the ones found of git, go, node, python3, docker and psql.
	Tools []string `json:"tools"`
	// Postgres: something answered on localhost:5432. Browser: a browser
	// that can run headless was found ("" when none).
	Postgres bool   `json:"postgres"`
	Browser  string `json:"browser,omitempty"`
}

// MaxRunnerNotes is the longest an owner's notes for a runner may be, in
// characters.
const MaxRunnerNotes = 500

// decodeEnvironment reads a stored environment; nil when there is none.
func decodeEnvironment(b []byte) *RunnerEnvironment {
	if len(b) == 0 {
		return nil
	}
	var e RunnerEnvironment
	if json.Unmarshal(b, &e) != nil || (e.OS == "" && e.Arch == "") {
		return nil
	}
	return &e
}

// Summary is the environment in one line, e.g. "macOS 15.1, arm64 (Mac16,10)
// · 10 CPUs, 32 GB · Seatbelt, network allow-list · git, go, node ·
// Postgres reachable · browser: chrome".
func (e *RunnerEnvironment) Summary() string {
	if e == nil {
		return ""
	}
	var parts []string
	sys := e.OSVersion
	if sys == "" {
		sys = e.OS
	}
	if e.Arch != "" {
		sys += ", " + e.Arch
	}
	if e.Hardware != "" {
		sys += " (" + e.Hardware + ")"
	}
	parts = append(parts, sys)
	var hw []string
	if e.CPUs > 0 {
		hw = append(hw, plural(e.CPUs, "CPU", "CPUs"))
	}
	if e.MemoryMB > 0 {
		hw = append(hw, MemoryWords(e.MemoryMB))
	}
	if len(hw) > 0 {
		parts = append(parts, strings.Join(hw, ", "))
	}
	sb := SandboxName(e.Sandbox)
	if e.Network != "" {
		sb += ", network " + e.Network
	}
	parts = append(parts, sb)
	if len(e.Tools) > 0 {
		parts = append(parts, strings.Join(e.Tools, ", "))
	} else {
		parts = append(parts, "no dev tools found")
	}
	if e.Postgres {
		parts = append(parts, "Postgres reachable")
	} else {
		parts = append(parts, "no Postgres")
	}
	if e.Browser != "" {
		parts = append(parts, "browser: "+e.Browser)
	} else {
		parts = append(parts, "no headless browser")
	}
	return strings.Join(parts, " · ")
}

// SandboxName is the outer sandbox's name in words.
func SandboxName(s string) string {
	switch s {
	case "seatbelt":
		return "Seatbelt"
	case "bwrap":
		return "bubblewrap"
	case "", "none":
		return "no outer sandbox"
	}
	return s
}

// MemoryWords is memory in MB as "8 GB" or "512 MB".
func MemoryWords(mb int) string {
	if mb >= 1024 {
		gb := float64(mb) / 1024
		if gb >= 10 || gb == float64(int(gb)) {
			return fmt.Sprintf("%.0f GB", gb)
		}
		return fmt.Sprintf("%.1f GB", gb)
	}
	return fmt.Sprintf("%d MB", mb)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// fillPinnedRunner sets a pinned agent's Runner from its runner.
func (s *Store) fillPinnedRunner(ctx context.Context, a *Agent) error {
	var name string
	var seen time.Time
	var live, has bool
	var env []byte
	var notes string
	err := s.Pool.QueryRow(ctx, `SELECT `+runnerNameSQL("u")+`, u.seen_at,
		(k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now())), u.runtimes ? $2, u.environment, u.notes
		FROM runners u JOIN api_keys k ON k.id = u.key_id WHERE u.key_id = $1::uuid`, a.PinKeyID, a.Runtime).
		Scan(&name, &seen, &live, &has, &env, &notes)
	if err == pgx.ErrNoRows {
		a.Runner = AgentRunner{Pinned: true, KeyID: a.PinKeyID}
		return nil
	}
	if err != nil {
		return err
	}
	online := live && time.Since(seen) < RunnerFresh
	a.Runner = AgentRunner{Online: online && has, Name: name, SeenAt: &seen, Pinned: true, KeyID: a.PinKeyID,
		MissingRuntime: !has, Environment: decodeEnvironment(env), Notes: notes}
	return nil
}

// PinConflict is an active pipeline task the agent codes whose worktree
// is on another of its owner's runners than the one it would be pinned to.
type PinConflict struct {
	TaskID string `json:"task_id"`
	Title  string `json:"title"`
	// Runner is the name of the runner that holds the task's worktree.
	Runner string `json:"runner"`
}

// PinConflicts lists the active pipeline tasks agentID (of ownerID) codes
// (it claimed them, or they are assigned to it and unclaimed) whose home
// runner (0055) is a runner of ownerID other than keyID: pinning the agent
// to keyID would leave them with no runner that may run them, until their
// worktree is moved.
func (s *Store) PinConflicts(ctx context.Context, agentID, ownerID, keyID string) ([]PinConflict, error) {
	rows, err := s.Pool.Query(ctx, `SELECT pt.id::text, pt.title, `+runnerNameSQL("hr")+` FROM tasks pt
		JOIN runners hr ON hr.key_id = pt.pipeline_runner_id AND hr.member_id = $2::uuid
		WHERE pt.pipeline_runner_id <> $3::uuid AND pt.status NOT IN ('done', 'cancelled')
		  AND EXISTS (SELECT 1 FROM teams pteam WHERE pteam.id = pt.team_id AND pteam.pipeline)
		  AND (pt.claimed_member_id = $1::uuid OR (pt.claimed_member_id IS NULL AND pt.assignee_member_id = $1::uuid))
		ORDER BY pt.created_at LIMIT 20`, agentID, ownerID, keyID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (PinConflict, error) {
		var c PinConflict
		err := r.Scan(&c.TaskID, &c.Title, &c.Runner)
		return c, err
	})
}

// pinnedAgentRuns lists ownerID's agents pinned to a runner other than
// keyID that have queued runs, as PinnedWork (kind "agent"), so that
// runner can say why it does not take them.
func (s *Store) pinnedAgentRuns(ctx context.Context, ownerID, keyID string) ([]PinnedWork, error) {
	rows, err := s.Pool.Query(ctx, `SELECT '', '', 'agent', m.handle, `+runnerNameSQL("u")+`, u.seen_at,
			(k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now()))
		FROM agents g JOIN members m ON m.id = g.member_id AND m.owner_id = $1 AND m.status = 'active'
		JOIN runners u ON u.key_id = g.runner_key_id JOIN api_keys k ON k.id = u.key_id
		WHERE g.runner_key_id <> $2::uuid AND EXISTS (SELECT 1 FROM agent_runs x WHERE x.agent_id = g.member_id AND x.status = 'queued')
		ORDER BY m.handle LIMIT 50`, ownerID, keyID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (PinnedWork, error) {
		var w PinnedWork
		var seen time.Time
		var live bool
		err := r.Scan(&w.TaskID, &w.Title, &w.Kind, &w.Agent, &w.Runner, &seen, &live)
		w.Online = live && time.Since(seen) < RunnerFresh
		return w, err
	})
}
