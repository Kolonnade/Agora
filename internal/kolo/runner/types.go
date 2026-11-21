// Package runner is `kolo runner`: it claims hosted-agent runs from Agora,
// runs the agent's coding CLI (Claude Code, Codex or OpenCode) with the room's
// context and the run token wired into Agora's MCP server, and posts the
// answer back as the agent. See docs/hosted-agents.md and docs/kolo.md.
package runner

import (
	"github.com/Kolonnade/Agora/internal/kolo/client"
)

// Runtime names.
const (
	Claude   = "claude"
	Codex    = "codex"
	OpenCode = "opencode"
)

// AllRuntimes is every runtime the runner knows, in a stable order.
var AllRuntimes = []string{Claude, Codex, OpenCode}

// Access levels.
const (
	AccessChat      = "chat"
	AccessWorkspace = "workspace"
	AccessFull      = "full"
)

// Person is an owner or author reference.
type Person struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
}

// Agent is the agent JSON in a claimed run.
type Agent struct {
	ID           string   `json:"id"`
	Handle       string   `json:"handle"`
	Name         string   `json:"name"`
	Owner        Person   `json:"owner"`
	Runtime      string   `json:"runtime"`
	Model        string   `json:"model"`
	Effort       string   `json:"effort"`
	Instructions string   `json:"instructions"`
	Scopes       []string `json:"scopes"`
	Access       string   `json:"access"`
}

// Room is the room a run belongs to.
type Room struct {
	ID    string `json:"id"`
	Slug  string `json:"slug"`
	Name  string `json:"name"`
	Topic string `json:"topic"`
}

// Run is a claimed run (POST /api/v1/runner/claim).
type Run struct {
	ID           string           `json:"id"`
	Attempt      int              `json:"attempt"`
	LeaseSeconds int              `json:"lease_seconds"`
	Agent        Agent            `json:"agent"`
	Room         Room             `json:"room"`
	Trigger      client.Message   `json:"trigger"`
	Reason       string           `json:"reason"`
	ThreadID     *string          `json:"thread_id"`
	Context      []client.Message `json:"context"`
	Token        string           `json:"token"`
	APIURL       string           `json:"api_url"`
	MCPURL       string           `json:"mcp_url"`

	// Set by the runner's policy (see policy.go), not by Agora.
	effAccess string          // the access the CLI really gets
	ownAgents map[string]bool // ids of the owner's agents (from the heartbeat)
	ws        *Workspace      // where the CLI works (nil: the private work directory)
	baseSeq   int64           // the room's last seq when the CLI started
	tasksDir  string          // where the room's team's tasks are mirrored ("" for none)
}

// roomRef is how the REST API names the run's room.
func (r *Run) roomRef() string {
	if r.Room.Slug != "" {
		return r.Room.Slug
	}
	return r.Room.ID
}

// access is the access the CLI runs with: the runner's decision when it
// made one, else the agent's setting (default workspace).
func (r *Run) access() string {
	if r.effAccess != "" {
		return r.effAccess
	}
	return r.Agent.accessLevel()
}

// accessLevel is the agent's access setting, defaulting to workspace.
func (a Agent) accessLevel() string {
	switch a.Access {
	case AccessChat, AccessFull:
		return a.Access
	}
	return AccessWorkspace
}
