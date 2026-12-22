// Package runtime is kolo's contract for long-lived agent runtimes (0169):
// one Go interface that Claude Code, Codex and OpenCode adapters implement
// (0170, 0171, 0172), the fallbacks for what a tool can't do natively, the
// process plumbing they share (kolo's sandbox, proxy and env scrub, JSON
// lines, free ports), and a fake runtime. The conformance scenario that
// holds every adapter to the same behaviour is in package runtimetest.
//
// One Runtime value is one process's life with one session in it: Start
// it, Send it turns, read its Events, Stop it. Resuming is a new Runtime
// started with Spec.ResumeID. The plan is docs/design/persistent-runtimes.md
// ("Runtime adapter"); the tool mappings are in docs/runtimes.md.
//
// Dependencies point one way: this package imports runner (the one-shot
// builders, steps, usage and sandbox it reuses); runner must never import
// it. The host that owns a runtime (0173, kolo runtime-host) sits above
// both.
//
// Nothing in kolo uses this package yet; 0173 wires it in.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/usage"
)

// Runtime names, the same as the runner's (registry keys).
const (
	Claude   = cli.Claude
	Codex    = cli.Codex
	OpenCode = cli.OpenCode
)

// Runtime is one long-lived agent CLI process holding one session.
//
// The contract every adapter keeps, checked by runtimetest.Run:
//
//   - Start launches the process (under Spec.Confine, with Spec.Env) and
//     returns once it can take a turn. ctx bounds the start only; the
//     process outlives it. A fresh session uses Spec.SessionID when the
//     tool lets kolo choose the id; Spec.ResumeID resumes a saved one.
//   - Send starts a turn when idle (Started). During a turn the message
//     joins the running turn when Capabilities.Steer (Steered: no turn end
//     of its own, its events carry the running turn's id); otherwise it
//     waits for the turn boundary and runs as the next turn with its own
//     TurnEnd (Queued), whether the tool queues it (NativeQueue) or the
//     adapter holds it (Turns.Hold). A Turn with per-turn rights (System,
//     Tools) is refused with ErrRightsPerTurn when !RightsPerTurn: the
//     caller restarts the process with the other session (NeedsRestart).
//   - Every turn Send accepted as Started or Queued ends with exactly one
//     KindTurnEnd event (completed, interrupted or failed), preceded by
//     one KindUsage event with that turn's usage (not the session's
//     running total). Steps and text carry the turn's id.
//   - Interrupt stops the running turn and keeps the session: its TurnEnd
//     says interrupted, and turns waiting for the boundary end interrupted
//     too (none of them starts). Idle, it does nothing and returns nil.
//   - Compact compacts the session's context. It needs an idle runtime
//     (ErrBusy otherwise), blocks until done, emits KindCompacted and no
//     TurnEnd: a compaction is not a turn, even where the tool runs it as
//     one.
//   - Stop ends the process gracefully: it waits up to ctx for the running
//     turn to end (call Interrupt first not to wait), closes the tool's
//     input or sends SIGTERM, then SIGKILL after StopGrace. It emits
//     KindExited and closes Events. The session stays saved: SessionID
//     before Stop is what a later Start resumes.
//   - If the process dies on its own, the running and waiting turns end
//     failed, then KindExited, then Events closes.
//   - After the process has exited, Send, Interrupt and Compact return
//     ErrExited.
type Runtime interface {
	Start(ctx context.Context, spec Spec) error
	Send(ctx context.Context, turn Turn) (Delivery, error)
	Interrupt(ctx context.Context) error
	// Events is valid before Start and closed after KindExited. The
	// consumer must keep reading it: adapters block on a full channel.
	Events() <-chan Event
	// Idle: no turn running and none waiting for the boundary.
	Idle() bool
	Compact(ctx context.Context) error
	Stop(ctx context.Context) error
	// SessionID is the tool's session (thread) id, to save for a resume.
	// Known after Start, or at the latest after the first turn's end.
	SessionID() string
	// Capabilities say which fallbacks apply. Fixed per adapter.
	Capabilities() Capabilities
}

// Factory makes an unstarted Runtime.
type Factory func() Runtime

// Spec is what is fixed for a process's life. Anything that changes per
// run travels in the Turn (its text, or per-turn rights where the tool
// supports them).
type Spec struct {
	// Runtime is the adapter's name (Claude, Codex, OpenCode); Bin the
	// tool's executable ("" lets the adapter find it on PATH).
	Runtime string
	Bin     string
	// Name labels the process in logs and kolo's state (agent and room).
	Name string

	// Home is the owner's home folder (step paths, CLI state).
	Home string
	// WorkDir is the working folder, StartDir where the CLI starts when
	// that differs (a checkout inside the workspace, 0098), Scratch the
	// agent's private folder, StateDir the process's private 0700 state
	// folder (config files with secrets, never the workspace).
	WorkDir, StartDir, Scratch, StateDir string
	// Deny are absolute globs the CLI's own file tools must refuse
	// (runner.DenyPatterns).
	Deny []string

	// Confine puts the process in kolo's outer sandbox and proxy
	// (*confine.Sandbox). nil runs it unconfined, as --outer-sandbox=false
	// does for one-shot runs.
	Confine Confiner
	// Outer says Confine applies an outer sandbox, so the CLI's own
	// sandbox is off (Seatbelt can't nest).
	Outer bool
	// NetHosts are the hosts the CLI's own sandbox may reach (Claude Code
	// without the outer sandbox); CodexNetwork gives Codex's sandbox the
	// network.
	NetHosts     []string
	CodexNetwork bool
	// Access is the agent's access level (runner.AccessChat, Workspace,
	// Full): the tool lists and permission rules come from it, as for
	// one-shot runs.
	Access string

	// System is kolo's system prompt for the session.
	System string
	// Model and Effort are the agent's ("" for the tool's default).
	Model, Effort string
	// Compact makes the tool compact on its own (0175): tokens, -1 for
	// the tool's choice, 0 for none.
	Compact int64
	// Skills is the owner's Claude Code skills folder.
	Skills string
	// OpenCodePlugins lets OpenCode load the owner's plugins (kolo runner
	// --opencode-plugins); without it the server starts with OPENCODE_PURE
	// (0186).
	OpenCodePlugins bool

	// MCPURL is kolo's local Agora MCP endpoint for this process, and
	// MCPSecret the bearer it wants. In one-shot runs that is the run
	// token; for a long-lived process it is a per-process secret that kolo
	// binds to each turn's run (0173). Adapters put it in a 0600 file in
	// StateDir or in runner.TokenEnv, never in argv.
	MCPURL, MCPSecret string

	// SessionID is the id kolo picks for a fresh session (Claude Code's
	// --session-id); adapters whose tool picks its own ignore it.
	// ResumeID resumes that saved session instead.
	SessionID, ResumeID string

	// Env is the process's environment, already scrubbed
	// (runner.CleanEnv) with kolo's additions. Adapters add only what the
	// tool needs after the scrub (OpenCode's password and config).
	Env []string
	// CodexHome is the user's CODEX_HOME, CodexEnvHome kolo's mirror the
	// process runs with (Codex only).
	CodexHome, CodexEnvHome string

	// Steps turns tool calls into the redacted steps one-shot runs show.
	// nil: Spec.Extractor builds one from the folders above.
	Steps *runner.StepExtractor
	// Stderr, when set, gets the process's stderr as well as the tail the
	// adapter keeps for errors.
	Stderr io.Writer
	// Logf logs kolo's side ("" prefix); nil logs nothing.
	Logf func(format string, args ...any)
	// Alert reports a problem with the process the owner should see,
	// such as its CLI found stopped (state T) and resumed (0189). nil
	// logs it with Logf.
	Alert func(msg string)
	// StopGrace is how long Stop waits after each step (close, TERM)
	// before the next; 0 means DefaultStopGrace.
	StopGrace time.Duration
}

// DefaultStopGrace is how long Stop waits for the process after closing
// its input, and again after SIGTERM, before escalating.
const DefaultStopGrace = 5 * time.Second

// Confiner wraps an invocation in kolo's outer sandbox. *confine.Sandbox
// is the real one; cleanup runs once the process has exited.
type Confiner interface {
	Confine(inv *confine.Command) (*confine.Command, func(), error)
}

// Dir is where the CLI starts.
func (s *Spec) Dir() string {
	if s.StartDir != "" {
		return s.StartDir
	}
	return s.WorkDir
}

// Extractor is the step extractor for the process: Spec.Steps, or one
// built from the spec's folders and deny list. Claude Code's long-lived
// stream is the one-shot stream-json, so its adapter can Feed lines; the
// others call ToolStep per tool call.
func (s *Spec) Extractor() *runner.StepExtractor {
	if s.Steps != nil {
		return s.Steps
	}
	scratch := s.Scratch
	if scratch == "" {
		scratch = s.WorkDir
	}
	s.Steps = &runner.StepExtractor{Runtime: s.Runtime, San: runner.NewStepSanitizer(s.Dir(), s.WorkDir, scratch, s.Home, s.Deny)}
	return s.Steps
}

// Job is the one-shot job with the same settings, so an adapter can take
// kolo's flags, settings, tool lists, MCP config and permission rules from
// runner.Build instead of copying them: Claude Code's arguments, OpenCode's
// OPENCODE_CONFIG_CONTENT, the Codex profile. The MCP bearer is
// MCPSecret; the prompt is empty (turns carry it).
func (s *Spec) Job() *runner.Job {
	name := s.Name
	if name == "" {
		name = "live"
	}
	return &runner.Job{
		Run: &runner.Run{ID: name, Token: s.MCPSecret,
			Agent: runner.Agent{Model: s.Model, Effort: s.Effort, Access: s.Access}},
		WorkDir: s.WorkDir, StartDir: s.StartDir, Scratch: s.Scratch, StateDir: s.StateDir,
		Prompt:    runner.Prompt{System: s.System},
		SessionID: s.ResumeID, MCPURL: s.MCPURL,
		CodexHome: s.CodexHome, CodexEnvHome: s.CodexEnvHome,
		Deny: s.Deny, Outer: s.Outer, CodexNetwork: s.CodexNetwork, NetHosts: s.NetHosts,
		Skills: s.Skills, Compact: s.Compact, OpenCodePlugins: s.OpenCodePlugins,
		// The owner's OpenCode configs are found from these, so their MCP
		// servers are turned off by name (0186).
		Home: s.Home, Env: s.Env,
	}
}

func (s *Spec) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

func (s *Spec) stopGrace() time.Duration {
	if s.StopGrace > 0 {
		return s.StopGrace
	}
	return DefaultStopGrace
}

// Turn is one user message: one run is one turn (0173).
type Turn struct {
	// ID is kolo's id for the turn (the run's); events carry it.
	ID string
	// Text is the user message.
	Text string
	// Per-turn rights, only where Capabilities.RightsPerTurn (OpenCode's
	// per-message system and tools): System is added to the session's
	// system prompt for this turn; Tools turns tools on or off by the
	// tool's own name. Elsewhere Send refuses them with ErrRightsPerTurn.
	System string
	Tools  map[string]bool
}

// HasRights reports whether the turn asks for per-turn rights.
func (t Turn) HasRights() bool { return t.System != "" || len(t.Tools) > 0 }

// Delivery says what Send did with a turn.
type Delivery int

const (
	// Started: the runtime was idle and the turn is running.
	Started Delivery = iota + 1
	// Queued: a turn was running; this one runs after it, as its own turn.
	Queued
	// Steered: a turn was running and this message joined it.
	Steered
)

func (d Delivery) String() string {
	switch d {
	case Started:
		return "started"
	case Queued:
		return "queued"
	case Steered:
		return "steered"
	}
	return "none"
}

// Capabilities say what a tool does natively, so callers know which
// fallback applies.
type Capabilities struct {
	// Steer: a message during a turn joins the running turn (Codex
	// turn/steer). Otherwise it waits for the turn boundary.
	Steer bool
	// NativeQueue: the tool itself queues a message sent during a turn
	// and runs it as its own next turn (Claude Code's stdin). Otherwise
	// the adapter holds it until the boundary (Turns.Hold).
	NativeQueue bool
	// RightsPerTurn: Turn.System and Turn.Tools apply to one turn
	// (OpenCode). Otherwise rights that change per turn need a restart
	// with the other session (Claude Code; NeedsRestart).
	RightsPerTurn bool
	// Subagents: the tool runs subagents in parallel inside the process
	// (Claude Code's Agent, OpenCode's task). Otherwise the agent is told
	// to work in order (Codex).
	Subagents bool
	// SharedProcess: one server process can hold many sessions (Codex's
	// app server, opencode serve), which 0173 may use to save memory; an
	// adapter here still runs one session per Runtime.
	SharedProcess bool
}

// DuringTurn is what Send does with a message while a turn is running.
func (c Capabilities) DuringTurn() Delivery {
	if c.Steer {
		return Steered
	}
	return Queued
}

// NeedsRestart reports whether a turn's rights can't be applied to the
// running process: the caller stops it and starts one with the other
// session (the fingerprint already gives each set of rights its own
// session, runner.go "fresh_reason").
func NeedsRestart(c Capabilities, t Turn) bool { return t.HasRights() && !c.RightsPerTurn }

// Errors adapters return.
var (
	ErrNotStarted    = errors.New("runtime: not started")
	ErrStarted       = errors.New("runtime: already started")
	ErrBusy          = errors.New("runtime: a turn is running")
	ErrExited        = errors.New("runtime: the process has exited")
	ErrRightsPerTurn = errors.New("runtime: this tool can't change rights per turn; restart with the other session")
)

// Kind is an event's kind.
type Kind string

const (
	// KindStep: a redacted one-line step (Event.Step), as one-shot runs
	// post to /steps.
	KindStep Kind = "step"
	// KindText: a whole assistant message's text (not deltas).
	KindText Kind = "text"
	// KindUsage: the turn's usage (Event.Usage), once, before its
	// TurnEnd.
	KindUsage Kind = "usage"
	// KindTurnEnd: the turn ended (Event.Status, Event.Text is its final
	// reply, Event.Err why it failed, Event.Usage as KindUsage).
	KindTurnEnd Kind = "turn_end"
	// KindCompacted: a compaction finished (Event.Usage when the tool
	// reports it).
	KindCompacted Kind = "compacted"
	// KindExited: the process exited (Event.ExitCode, Event.Err). Last.
	KindExited Kind = "exited"
)

// Status is how a turn ended.
type Status string

const (
	StatusCompleted   Status = "completed"
	StatusInterrupted Status = "interrupted"
	StatusFailed      Status = "failed"
)

// Event is one thing the runtime reports.
type Event struct {
	Kind   Kind
	TurnID string
	At     time.Time
	Step   runner.Step
	Text   string
	// Usage is per turn. Adapters fill runner.Usage's token fields,
	// CostUSD when the tool reports it, Model, Turns (model calls) and
	// ToolCalls; the runner adds the rest (cost kind, session, prompt).
	Usage     *usage.Usage
	Status    Status
	Err       string
	SessionID string
	ExitCode  int
}

// ToolInput decodes a tool call's JSON input for runner's ToolStep; a
// non-object input gives an empty map.
func ToolInput(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return map[string]json.RawMessage{}
	}
	return m
}
