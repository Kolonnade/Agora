// Package authz holds the caller of a request and the scopes an API key may
// carry. A key is authorized as its member first, then narrowed by its scopes
// and room allowlist; nothing here ever widens what the member could do.
package authz

import (
	"context"
	"slices"
)

// Scope names one feature an API key may use.
type Scope string

const (
	RoomsRead     Scope = "rooms:read"
	RoomsCreate   Scope = "rooms:create"
	RoomsManage   Scope = "rooms:manage"
	RoomsDelete   Scope = "rooms:delete"
	MessagesWrite Scope = "messages:write"
	TasksWrite    Scope = "tasks:write"
	TeamsManage   Scope = "teams:manage"
	AssetsRead    Scope = "assets:read"
	AssetsWrite   Scope = "assets:write"
	AgentsManage  Scope = "agents:manage"
	AgentsRun     Scope = "agents:run"
	// PrefsWrite changes the member's display and input preferences
	// (send_key and the like), or, for a hosted agent, its owner's, and
	// only in a run its owner started. Never part of a preset or the
	// default agent scopes: the owner grants it explicitly.
	PrefsWrite Scope = "prefs:write"
)

// AllScopes lists every scope, in the order the UI shows them.
var AllScopes = []Scope{RoomsRead, RoomsCreate, RoomsManage, RoomsDelete, MessagesWrite, TasksWrite, TeamsManage, AssetsRead, AssetsWrite, AgentsManage, AgentsRun, PrefsWrite}

// ScopeInfo describes a scope for people choosing them.
var ScopeInfo = map[Scope]string{
	RoomsRead:     "List and read rooms, teams, members, messages and tasks; search; receive the stream and inbox",
	RoomsCreate:   "Create rooms",
	RoomsManage:   "Rename rooms, change topics, add and remove members, in rooms the member owns",
	RoomsDelete:   "Delete rooms the member owns, with their files and storage bucket",
	MessagesWrite: "Post, reply, edit and delete the member's own messages; pin messages and notes; acknowledge inbox items",
	TasksWrite:    "Create, claim and update tasks",
	TeamsManage:   "Create teams; rename and delete teams the member owns; add and remove team members",
	AssetsRead:    "Download files",
	AssetsWrite:   "Upload and delete files",
	AgentsManage:  "Create agents, change their settings and avatars, and add them to rooms. A hosted agent can only narrow: it never gives itself or another agent more scopes, access or runs than it has",
	AgentsRun:     "Run the member's agents: claim their work and post as them (for kolo runner)",
	PrefsWrite:    "Read and change the member's display and input preferences, such as the send key; a hosted agent changes its owner's, only when its owner asked in that run. Never keys, scopes, sign-in or rooms",
}

// Presets are named scope sets offered when creating a key.
var Presets = map[string][]Scope{
	"read-only": {RoomsRead, AssetsRead},
	"agent":     {RoomsRead, MessagesWrite, TasksWrite, AssetsRead, AssetsWrite},
	"runner":    {AgentsRun},
}

// DefaultAgentScopes are what a new hosted agent's run tokens may do.
var DefaultAgentScopes = []Scope{RoomsRead, MessagesWrite, TasksWrite, AssetsRead, AssetsWrite}

// ValidAgentScope reports whether a hosted agent may hold s. Agents never run
// other agents.
func ValidAgentScope(s string) bool { return ValidScope(s) && Scope(s) != AgentsRun }

// ValidScope reports whether s names a scope.
func ValidScope(s string) bool { return slices.Contains(AllScopes, Scope(s)) }

// Principal is the caller of a request: a member, signed in through a browser
// session or acting through one of their API keys.
type Principal struct {
	MemberID string
	Handle   string
	Name     string
	IsAdmin  bool
	// OwnerID is set when the member is a hosted agent: the person who owns it.
	OwnerID string

	// Set only for requests made with an API key.
	KeyID    string
	KeyLabel string
	Scopes   []Scope
	// RoomIDs, when non-nil, limits the key to these rooms.
	RoomIDs []string
}

// IsAgent reports whether the caller is a hosted agent (through a run token).
func (p *Principal) IsAgent() bool { return p.OwnerID != "" }

// Person is the human behind the request: the member, or an agent's owner.
func (p *Principal) Person() string {
	if p.OwnerID != "" {
		return p.OwnerID
	}
	return p.MemberID
}

// IsKey reports whether the request was made with an API key.
func (p *Principal) IsKey() bool { return p.KeyID != "" }

// Has reports whether the caller may use scope s. A browser session has every
// scope: it is the member themselves.
func (p *Principal) Has(s Scope) bool {
	if !p.IsKey() {
		return true
	}
	return slices.Contains(p.Scopes, s)
}

// AllowsRoom reports whether the key's allowlist (if any) includes room.
// Membership is checked separately, against the database.
func (p *Principal) AllowsRoom(roomID string) bool {
	if !p.IsKey() || p.RoomIDs == nil {
		return true
	}
	return slices.Contains(p.RoomIDs, roomID)
}

type ctxKey struct{}

// With returns ctx carrying p.
func With(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// From returns the principal attached to ctx.
func From(ctx context.Context) (*Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(*Principal)
	return p, ok && p != nil
}
