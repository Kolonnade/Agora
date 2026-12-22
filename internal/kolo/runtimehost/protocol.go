// Package runtimehost is `kolo runtime-host` (0173): the process that owns
// one long-lived agent runtime (a Claude Code, Codex or OpenCode process
// behind an adapter of Karyatid's package runtime) and its session, and
// the runner's side of it (Manager, which implements runner.LiveHosts).
//
// The runner starts one host per agent, room and session scope and
// controls it over a Unix socket in kolo's state folder (folder 0700,
// socket 0600, the peer's uid checked on both ends). The protocol is JSON
// lines, versioned (Version): the runner sends requests, the host answers
// each with a result carrying the same id and streams the runtime's events
// as they come. The host writes a readable, redacted view of the session
// to its stdout (0179 puts that stdout in a Belfry terminal).
//
// The host holds no Agora token: the runtime calls the runner's stable
// MCP endpoint with a per-process secret, and the runner binds that
// endpoint to each turn's run (runner/livemcp.go).
package runtimehost

import (
	"encoding/json"

	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

// Version is the protocol version. A host and a runner that disagree
// don't talk: the runner stops the host and starts one of its own kolo.
const Version = 1

// Requests (Request.Op).
const (
	OpHello     = "hello"     // version check; the result has the host's pid
	OpStart     = "start"     // start the runtime (Spec, Adapter)
	OpSend      = "send"      // one turn (Turn)
	OpInterrupt = "interrupt" // stop the running turn, keep the session
	OpCompact   = "compact"   // compact the session (idle only)
	OpNarrow    = "narrow"    // narrow the network for good (0138)
	OpStop      = "stop"      // stop at the turn boundary (GraceMS per step)
	OpStatus    = "status"    // idle, session id
)

// Messages from the host (Message.Op).
const (
	OpResult = "result"
	OpEvent  = "event"
)

// Request is one line from the runner.
type Request struct {
	Op      string           `json:"op"`
	ID      int64            `json:"id"`
	Version int              `json:"version,omitempty"`
	Spec    *runner.LiveSpec `json:"spec,omitempty"`
	// Adapter is the runtime adapter's registered name ("" for
	// Spec.Runtime; tests use the fakes).
	Adapter string `json:"adapter,omitempty"`
	Turn    *Turn  `json:"turn,omitempty"`
	GraceMS int    `json:"grace_ms,omitempty"`
}

// Turn is one run's message.
type Turn struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// Message is one line from the host: a result or an event.
type Message struct {
	Op    string            `json:"op"`
	ID    int64             `json:"id,omitempty"`
	Error string            `json:"error,omitempty"`
	Event *runner.LiveEvent `json:"event,omitempty"`

	// Results.
	Version   int    `json:"version,omitempty"`
	Pid       int    `json:"pid,omitempty"`
	Delivery  string `json:"delivery,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Steers    bool   `json:"steers,omitempty"`
	Idle      bool   `json:"idle,omitempty"`
}

func encodeLine(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}
