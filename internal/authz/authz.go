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
	// TeamsInstruct lets a hosted agent set and clear the instruction of
	// the teams it is on (0048). Never in a preset or the default agent
	// scopes: the owner grants it. A team's lead can without it, and people
	// need to be the team's owner or allowed by them.
	TeamsInstruct Scope = "teams:instruct"
	AssetsRead    Scope = "assets:read"
	AssetsWrite   Scope = "assets:write"
	AgentsManage  Scope = "agents:manage"
	// AgentsAvatar sets and removes agents' avatars and nothing else: a
	// person's key covers the agents that person owns, an agent's key or
	// run token that agent and its owner's other agents. agents:manage
	// implies it (Implies).
	AgentsAvatar Scope = "agents:avatar"
	AgentsRun    Scope = "agents:run"
	// PrefsWrite changes the member's display and input preferences
	// (send_key and the like), or, for a hosted agent, its owner's, and
	// only in a run its owner started. Never part of a preset or the
	// default agent scopes: the owner grants it explicitly.
	PrefsWrite Scope = "prefs:write"
	// ArtifactsRead and ArtifactsWrite reach artifacts (0075): web pages
	// the member, or for a hosted agent its owner, owns. An artifact an
	// agent makes belongs to its owner.
	ArtifactsRead  Scope = "artifacts:read"
	ArtifactsWrite Scope = "artifacts:write"
	// ArtifactsShare grants and revokes access to artifacts (0076): on a
	// person's key, artifacts that person owns; on a hosted agent's run
	// token, artifacts its owner owns, never anyone else's. Never in a
	// preset or the default agent scopes: the owner grants it.
	ArtifactsShare Scope = "artifacts:share"
	// PeopleInvite makes, lists and revokes the member's sign-up invites,
	// within the member's own limits (0211). Only a person's key can hold
	// it, never a hosted agent: a message in a room must not be able to let
	// someone in. No MCP tool uses it.
	PeopleInvite Scope = "people:invite"
)

// AllScopes lists every scope, in the order the UI shows them.
var AllScopes = []Scope{RoomsRead, RoomsCreate, RoomsManage, RoomsDelete, MessagesWrite, TasksWrite, TeamsManage, TeamsInstruct, AssetsRead, AssetsWrite, ArtifactsRead, ArtifactsWrite, ArtifactsShare, AgentsManage, AgentsAvatar, AgentsRun, PrefsWrite, PeopleInvite}

// ScopeInfo describes a scope for people choosing them.
var ScopeInfo = map[Scope]string{
	RoomsRead:     "List and read rooms, teams, members, messages and tasks; search; receive the stream and inbox",
	RoomsCreate:   "Create rooms",
	RoomsManage:   "Rename rooms, change topics, add and remove members, in rooms the member owns",
	RoomsDelete:   "Delete rooms the member owns, with their files and storage bucket",
	MessagesWrite: "Post, reply, edit and delete the member's own messages; pin messages and notes; acknowledge inbox items",
	TasksWrite:    "Create, claim and update tasks",
	TeamsManage:   "Create teams; rename and delete teams the member owns; add and remove team members",
	TeamsInstruct: "Set and clear the standing instruction of teams the member is on, which every agent working the team's tasks sees, and pause new work. A person also needs to be the team's owner or allowed by them; a hosted agent gets this only from its owner (a team's lead can without it)",
	AssetsRead:    "Download files",
	AssetsWrite:   "Upload and delete files",
	ArtifactsRead: "List and open the member's artifacts (web pages at /a/…) and read their files; a hosted agent reaches its owner's",
	ArtifactsWrite: "Publish artifacts and new versions of them. An artifact always belongs to a person: one a hosted agent makes is its owner's. " +
		"Its content runs sandboxed, never as the person viewing it",
	ArtifactsShare: "Share the member's artifacts with people, agents, rooms and teams, as viewers or editors, and revoke that. " +
		"A hosted agent shares only artifacts its owner owns, never anyone else's",
	AgentsManage: "Create agents, change their settings and avatars, and add them to rooms. A hosted agent can only narrow: it never gives itself or another agent more scopes, access or runs than it has",
	AgentsAvatar: "Set and remove the avatars of the agents the member owns (for a hosted agent: itself and its owner's other agents). Nothing else: no other agent settings, never another owner's agents, and never a person's avatar",
	AgentsRun:    "Run the member's agents: claim their work and post as them (for kolo runner)",
	PrefsWrite:   "Read and change the member's display and input preferences, such as the send key; a hosted agent changes its owner's, only when its owner asked in that run. Never keys, scopes, sign-in or rooms",
	PeopleInvite: "Create, list and revoke the member's invite links, each of which lets someone create an account here. For kolo invite; hosted agents can never have it",
}

// Presets are named scope sets offered when creating a key.
var Presets = map[string][]Scope{
	"read-only": {RoomsRead, AssetsRead},
	"agent":     {RoomsRead, MessagesWrite, TasksWrite, AssetsRead, AssetsWrite},
	"runner":    {AgentsRun},
	"invites":   {PeopleInvite},
}

// DefaultAgentScopes are what a new hosted agent's run tokens may do. They
// include agents:avatar (0047): with a run token it reaches only the agent's
// own picture, which the owner can see and change back. It is not in the
// "agent" key preset, because on a person's key it covers all their agents.
// They include artifacts:read and artifacts:write (0075): what an agent
// publishes belongs to its owner and is visible only to them.
var DefaultAgentScopes = []Scope{RoomsRead, MessagesWrite, TasksWrite, AssetsRead, AssetsWrite, ArtifactsRead, ArtifactsWrite, AgentsAvatar}

// implied maps a scope to the broader scopes that include it: agents:manage
// has always covered avatars, so it stays a superset of agents:avatar.
var implied = map[Scope][]Scope{AgentsAvatar: {AgentsManage}}

// Grants reports whether a key holding held may use s: s itself, or a
// broader scope that includes it.
func Grants[S ~string](held []S, s Scope) bool {
	if slices.Contains(held, S(s)) {
		return true
	}
	for _, b := range implied[s] {
		if slices.Contains(held, S(b)) {
			return true
		}
	}
	return false
}

// ValidAgentScope reports whether a hosted agent may hold s. Agents never run
// other agents, and never invite people.
func ValidAgentScope(s string) bool {
	return ValidScope(s) && Scope(s) != AgentsRun && Scope(s) != PeopleInvite
}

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

// Has reports whether the caller may use scope s, directly or through a
// broader scope (Grants). A browser session has every scope: it is the
// member themselves.
func (p *Principal) Has(s Scope) bool {
	if !p.IsKey() {
		return true
	}
	return Grants(p.Scopes, s)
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
