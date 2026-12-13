package runner

import (
	"context"
	"time"
)

// Live runtimes (0173, 0181): with Runner.LiveRuntimes on, a coder's queue
// runs and a reviewer's runs go to a long-lived CLI process per agent,
// room and session scope instead of a one-shot CLI. One run is one turn in
// that process. The runner keeps everything that needs the run token
// (the local MCP endpoint, heartbeat, steps, finish); the process that
// owns the CLI, `kolo runtime-host`, gets only what is fixed for the
// process's life (LiveSpec) and the turns' text.
//
// runner never imports the runtime adapters (internal/kolo/runner/runtime
// imports runner). The host side (internal/kolo/runtimehost) implements
// LiveHosts, and cmd/kolo hands it to the Runner.

// LiveHosts starts host processes. internal/kolo/runtimehost.Manager is
// the real one.
type LiveHosts interface {
	// Supports reports whether a live adapter exists for the runtime
	// (claude, codex, opencode).
	Supports(runtime string) bool
	// Open starts a host for spec and the runtime in it, and returns once
	// the runtime can take a turn.
	Open(ctx context.Context, spec LiveSpec) (LiveHost, error)
}

// LiveHost is one host process with one runtime and its session.
type LiveHost interface {
	// Send gives the runtime one turn: Delivery says whether it started,
	// waits for the running turn's boundary (queued) or joined the running
	// turn (steered).
	Send(ctx context.Context, turnID, text string) (LiveDelivery, error)
	// Events are the runtime's events; closed after LiveExited.
	Events() <-chan LiveEvent
	// Interrupt stops the running turn and keeps the session.
	Interrupt(ctx context.Context) error
	// Narrow cuts the process's network to its provider and Agora, for
	// the rest of its life (0138, 0166).
	Narrow(ctx context.Context) error
	// Stop ends the process at a turn boundary (waiting up to ctx), then
	// more firmly.
	Stop(ctx context.Context) error
	// SessionID is the runtime's session, to save for a resume.
	SessionID() string
	// Steers: a message during a turn joins it (Codex); otherwise it waits
	// for the boundary (Claude Code holds it).
	Steers() bool
	// Pid is the host process's id (0 in-process).
	Pid() int
}

// LiveDelivery is what Send did with a turn.
type LiveDelivery string

const (
	LiveStarted LiveDelivery = "started"
	LiveQueued  LiveDelivery = "queued"
	LiveSteered LiveDelivery = "steered"
)

// Live event kinds (the runtime package's, by value).
const (
	LiveStep      = "step"
	LiveText      = "text"
	LiveUsage     = "usage"
	LiveTurnEnd   = "turn_end"
	LiveCompacted = "compacted"
	LiveExited    = "exited"
)

// LiveEvent is one event of a live runtime.
type LiveEvent struct {
	Kind   string    `json:"kind"`
	TurnID string    `json:"turn_id,omitempty"`
	At     time.Time `json:"at,omitzero"`
	Step   *Step     `json:"step,omitempty"`
	Text   string    `json:"text,omitempty"`
	Usage  *Usage    `json:"usage,omitempty"`
	// Context is Usage.Context, which Usage's JSON leaves out.
	Context   int64  `json:"context,omitempty"`
	Status    string `json:"status,omitempty"` // completed, interrupted, failed
	Err       string `json:"error,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	ExitCode  int    `json:"exit_code,omitempty"`
}

// LiveSpec is what is fixed for a host process's life, as the runner
// sends it to the host over its socket: the runtime package's Spec
// without the functions. It holds secrets (the per-process MCP secret,
// the scrubbed environment), so it travels only over the host's 0600
// socket and is never written to disk or logged.
type LiveSpec struct {
	// Key names the process (agent, room, scope); Name labels it in the
	// host's view.
	Key  string `json:"key"`
	Name string `json:"name"`

	Runtime string `json:"runtime"`
	Bin     string `json:"bin"`

	Home     string   `json:"home"`
	WorkDir  string   `json:"work_dir"`
	StartDir string   `json:"start_dir,omitempty"`
	Scratch  string   `json:"scratch"`
	StateDir string   `json:"state_dir"`
	Deny     []string `json:"deny,omitempty"`

	// Sandbox is the outer sandbox (nil: none). Narrowed starts the
	// process narrowed (a resumed session that holds third-party
	// content, 0166).
	Sandbox  *Sandbox `json:"sandbox,omitempty"`
	Narrowed bool     `json:"narrowed,omitempty"`

	Outer        bool     `json:"outer,omitempty"`
	NetHosts     []string `json:"net_hosts,omitempty"`
	CodexNetwork bool     `json:"codex_network,omitempty"`
	Access       string   `json:"access"`

	System  string `json:"system"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	Compact int64  `json:"compact,omitempty"`
	Skills  string `json:"skills,omitempty"`

	// MCPURL is the runner's stable MCP endpoint for this process, and
	// MCPSecret its per-process bearer (never a run token).
	MCPURL    string `json:"mcp_url"`
	MCPSecret string `json:"mcp_secret"`

	SessionID string `json:"session_id,omitempty"`
	ResumeID  string `json:"resume_id,omitempty"`

	Env       []string `json:"env"`
	CodexHome string   `json:"codex_home,omitempty"`

	// OpenCodePlugins lets OpenCode load the owner's plugins (0186).
	OpenCodePlugins bool `json:"opencode_plugins,omitempty"`

	// StopGraceMS is how long each step of a stop waits (0: the default).
	StopGraceMS int `json:"stop_grace_ms,omitempty"`
}
