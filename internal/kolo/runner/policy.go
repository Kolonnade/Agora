package runner

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Kolonnade/Karyatid/cli"
)

// Policy is what the runner's owner allows beyond the agents' settings.
type Policy struct {
	// FullFromOthers lets an agent with full access keep it when someone
	// other than its owner (or the owner's agents) woke it. Off by default:
	// such runs get workspace access.
	FullFromOthers bool
	// UnsandboxedShell lets workspace agents on a runtime without a sandbox
	// (OpenCode) run shell commands. Off by default: they get chat access.
	UnsandboxedShell bool
	// Outer is set when the runner's outer sandbox confines every CLI, so
	// OpenCode's shell is sandboxed too.
	Outer bool
}

// FromOwner reports whether the run was asked for by the agent's owner, or
// by one of the owner's own agents. For an agent whose mention policy is
// owner_only (0107) the owner's agents don't count: only the owner. A run
// with an unknown requester counts as someone else's, and so does a run a
// task rule woke on a server that doesn't say whose change woke it: it
// names the team's owner whoever that was (0220).
func (r *Run) FromOwner() bool {
	a, o := r.Trigger.Author, r.Agent.Owner
	switch {
	case !r.ActorKnown && r.Trigger.Via != nil && r.Trigger.Via.Label == ruleWakeLabel:
		return false
	case a.ID != "" && o.ID != "":
		if r.Agent.MentionPolicy == PolicyOwnerOnly {
			return a.ID == o.ID
		}
		return a.ID == o.ID || r.ownAgents[a.ID]
	case a.Handle != "" && o.Handle != "":
		return a.Handle == o.Handle
	}
	return false
}

// FromTrusted reports whether a person the owner trusts (kolo runner
// --trust, 0273) asked for the run. Such a run is still someone else's
// (FromOwner is false: no full access, no MCP servers), but the agent is
// told it may do its ordinary work for them, such as making an image,
// instead of only giving a short answer.
func (r *Run) FromTrusted() bool {
	a := r.Trigger.Author
	switch {
	case r.FromOwner(), len(r.trustedPeople) == 0, a.Handle == "", a.Kind == "agent":
		return false
	case !r.ActorKnown && r.Trigger.Via != nil && r.Trigger.Via.Label == ruleWakeLabel:
		return false
	}
	return r.trustedPeople[normHandle(a.Handle)]
}

// trustedSet is the --trust handles as a set (nil for none).
func trustedSet(hs []string) map[string]bool {
	var m map[string]bool
	for _, h := range hs {
		for _, h := range strings.Split(h, ",") {
			if h = normHandle(h); h != "" {
				if m == nil {
					m = map[string]bool{}
				}
				m[h] = true
			}
		}
	}
	return m
}

// ruleWakeLabel is the via label of the request of a run a task rule woke
// (api.WakeLabel).
const ruleWakeLabel = "task status"

// PolicyOwnerOnly is the mention policy under which only the agent's owner
// wakes it, never another agent (0107).
const PolicyOwnerOnly = "owner_only"

// Requester names who woke the agent, for the prompt and the log.
func (r *Run) Requester() string {
	a := r.Trigger.Author
	switch {
	case a.Name != "" && a.Handle != "":
		return fmt.Sprintf("%s (@%s)", a.Name, a.Handle)
	case a.Handle != "":
		return "@" + a.Handle
	case a.Name != "":
		return a.Name
	}
	return "someone other than your owner"
}

// Decide sets the access the CLI really gets for this run and returns
// warnings for the runner log.
func (p Policy) Decide(r *Run) []string {
	access := r.Agent.accessLevel()
	var notes []string
	if r.Agent.MentionPolicy == PolicyOwnerOnly && !r.FromOwner() {
		// Agora never queues such a run; if one comes (an older server),
		// it runs as for anyone else: without full access.
		notes = append(notes, fmt.Sprintf("WARNING: @%s responds only to its owner, but %s woke it", r.Agent.Handle, r.Requester()))
	}
	if access == AccessFull && !r.FromOwner() {
		if p.FullFromOthers {
			notes = append(notes, fmt.Sprintf("WARNING: @%s runs with FULL access (no permission checks on this computer) for %s, who is not its owner", r.Agent.Handle, r.Requester()))
		} else {
			access = AccessWorkspace
			notes = append(notes, fmt.Sprintf("WARNING: @%s has full access but %s, not its owner, woke it: running with workspace access instead (--no-full-from-others=false allows full)", r.Agent.Handle, r.Requester()))
		}
	}
	if access == AccessWorkspace && r.Agent.Runtime == cli.OpenCode && !p.UnsandboxedShell && !p.Outer {
		access = AccessChat
		notes = append(notes, fmt.Sprintf("@%s: OpenCode has no sandbox, so workspace access runs as chat (no shell); start the runner with --unsandboxed-shell to allow shell commands", r.Agent.Handle))
	}
	r.effAccess = access
	return notes
}

// blockedNames are files never uploaded from the outbox: they usually hold
// secrets.
var blockedNames = []string{
	".env", ".env.*", "*.env", "*.pem", "*.key", "*.p12", "*.pfx", "*.jks", "*.keystore", "*.kdbx",
	"credentials*", "*credentials.json", ".netrc", ".npmrc", ".pypirc", ".git-credentials",
	"*.ovpn", "*.ppk", "known_hosts", "authorized_keys", "secrets.*", "*.secret", "*.secrets",
}

// BlockedFile reports whether a file's name marks it as likely secret.
func BlockedFile(name string) bool {
	n := strings.ToLower(filepath.Base(name))
	// SSH keys: id_rsa, id_ed25519, id_ecdsa.pub; not id_card.png.
	if strings.HasPrefix(n, "id_") && (!strings.Contains(n, ".") || strings.HasSuffix(n, ".pub")) {
		return true
	}
	for _, pat := range blockedNames {
		if ok, _ := filepath.Match(pat, n); ok {
			return true
		}
	}
	return false
}
