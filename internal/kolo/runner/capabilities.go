package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Capabilities (0140) open the outer sandbox for one local system, such as
// Tart VMs, to the agents (and optionally rooms) the owner names. A
// capability is a vetted rule set written here, not a free-form path list:
// the owner grants it by name on their own computer, and nothing a
// project, a room or the server says can grant one. Grants live in kolo's
// config folder (grants.json), which the sandbox closes to every run, and
// are read again for each run, so a grant or revoke applies to the next
// run without a restart.

// capability is one local system's sandbox rules.
type capability struct {
	// About is one line for the owner and the agent.
	About string
	// RO and RW are paths relative to the home folder.
	RO, RW []string
	// Sockets are home-relative folders whose Unix sockets the run may
	// connect to (with the network proxy on, all others stay refused).
	Sockets []string
	// Frozen are home-relative globs never writable but for their times
	// (golden images).
	Frozen []string
	// Probe is a command that shows the capability works, for doctor and
	// task preflight (0141).
	Probe []string
	// Note is said to the agent in its environment section.
	Note string
	// Hosts, Env and PassEnv: network hosts, variables set (NAME=VALUE)
	// and variables passed from the runner's environment (0150).
	Hosts, Env, PassEnv []string
	// user marks an owner-defined tool (tools.json): its paths are absolute.
	user bool
}

var capabilities = map[string]capability{
	// Tart (0148): the sandbox stays closed to ~/.tart. A granted run gets
	// tart, tart-lease and tart-golden commands that go through kolo's VM
	// gateway (vmgate.go), which makes the run wait its turn for a lease
	// and touch only its own clones of the golden image.
	"tart": {
		About: "Tart VMs through kolo's gateway: wait in the tart-lease queue for a slot, clone the golden image, run, tart exec, stop and delete your own clone",
		Probe: []string{"tart", "list"},
		Note: "Tart VMs, through kolo, one VM at a time and only on your turn: " +
			"`LEASE=$(tart-lease acquire --label <project>)` waits in the host's queue (first come, first served) until a slot is yours; " +
			"then `tart clone \"$(tart-golden require)\" <project>-<run-id>`, `tart run <clone> --no-graphics --no-audio --dir=run:<folder>:ro &`, " +
			"`tart exec <clone> ...`, `tart stop`/`tart delete` your clone, and `tart-lease release --id \"$LEASE\"` as soon as you are done. " +
			"Do the build and the setup before you acquire, so you hold the slot only for the VM itself. Without a lease, clone and run are refused; " +
			"a lease lasts at most 30 minutes; your VMs are stopped and deleted when your run ends. Share a folder you made (an export under $TMPDIR or your scratch), " +
			"never the whole workspace: files the deny list hides are refused. A VM's own network is not limited by your sandbox.",
	},
}

// CapabilityNames are the capabilities kolo knows, sorted.
func CapabilityNames() []string {
	var out []string
	for n := range capabilities {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// CapabilityAbout describes a capability in one line ("" if unknown).
func CapabilityAbout(name string) string { return capabilities[name].About }

// AllAgents in a grant's agents gives the capability to every agent the
// runner serves (kolo runner grant --all).
const AllAgents = "*"

// Grant is one capability given to agents, and optionally only in rooms.
type Grant struct {
	Capability string   `json:"capability"`
	Agents     []string `json:"agents"`
	// Rooms limits the grant to these rooms (slugs); empty is every room.
	Rooms []string `json:"rooms,omitempty"`
}

// Grants is the grants file.
type Grants struct {
	Grants []Grant `json:"grants"`
}

// GrantsPath is the grants file in kolo's config folder.
func GrantsPath(configDir string) string { return filepath.Join(configDir, "grants.json") }

// LoadGrants reads the grants file; a missing file has no grants.
func LoadGrants(path string) (*Grants, error) {
	g := &Grants{}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return g, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, g); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return g, nil
}

// Save writes the grants file (0600).
func (g *Grants) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

func normHandle(h string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(h), "@"))
}

// Grant gives a capability to agents, in rooms (none: every room). A
// grant for the same capability and rooms gains the agents.
// tools are the owner's own tools (tools.json), grantable too.
func (g *Grants) Grant(capName string, agents, rooms []string, tools ...string) error {
	if _, ok := capabilities[capName]; !ok && !slices.Contains(tools, capName) {
		return fmt.Errorf("unknown capability %q (have %s; define your own with kolo runner tools add)", capName, strings.Join(append(CapabilityNames(), tools...), ", "))
	}
	if len(agents) == 0 {
		return errors.New("name at least one agent (--agent), or --all")
	}
	for i := range agents {
		agents[i] = normHandle(agents[i])
	}
	if slices.Contains(agents, AllAgents) {
		agents = []string{AllAgents}
	}
	for i := range rooms {
		rooms[i] = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(rooms[i])), "#")
	}
	sort.Strings(rooms)
	for i := range g.Grants {
		x := &g.Grants[i]
		if x.Capability == capName && slices.Equal(x.Rooms, rooms) {
			x.Agents = append(x.Agents, agents...)
			sort.Strings(x.Agents)
			x.Agents = slices.Compact(x.Agents)
			return nil
		}
	}
	sort.Strings(agents)
	g.Grants = append(g.Grants, Grant{Capability: capName, Agents: slices.Compact(agents), Rooms: rooms})
	return nil
}

// Revoke takes a capability from agents (none: from everyone). It
// reports whether anything changed.
func (g *Grants) Revoke(capName string, agents []string) bool {
	changed := false
	var keep []Grant
	for _, x := range g.Grants {
		if x.Capability != capName {
			keep = append(keep, x)
			continue
		}
		if len(agents) == 0 {
			changed = true
			continue
		}
		n := len(x.Agents)
		x.Agents = slices.DeleteFunc(x.Agents, func(a string) bool {
			return slices.ContainsFunc(agents, func(b string) bool { return normHandle(b) == a })
		})
		changed = changed || len(x.Agents) != n
		if len(x.Agents) > 0 {
			keep = append(keep, x)
		}
	}
	g.Grants = keep
	return changed
}

// For are the capabilities an agent has in a room, sorted.
func (g *Grants) For(agent, room string) []string {
	agent, room = normHandle(agent), strings.ToLower(room)
	var out []string
	for _, x := range g.Grants {
		if !slices.Contains(x.Agents, agent) && !slices.Contains(x.Agents, AllAgents) {
			continue
		}
		if len(x.Rooms) > 0 && !slices.Contains(x.Rooms, room) {
			continue
		}
		out = append(out, x.Capability)
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// capabilitiesFor are the capabilities a run has: granted to its agent in
// its room, for runs with a shell, by the owner's grants file.
func (r *Runner) capabilitiesFor(run *Run) []string {
	if run.access() == AccessChat {
		return nil
	}
	var out []string
	if r.Tart {
		out = append(out, "tart")
	}
	if r.GrantsPath != "" {
		g, err := LoadGrants(r.GrantsPath)
		if err != nil {
			r.logf("grants: %v", err)
		} else {
			defs := r.capabilityDefs()
			for _, n := range g.For(run.Agent.Handle, run.Room.Slug) {
				if _, ok := defs[n]; ok {
					out = append(out, n)
				}
			}
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// capabilityJail opens the sandbox for the run's capabilities.
func (r *Runner) capabilityJail(run *Run, j *Jail) {
	defs := r.capabilityDefs()
	for _, n := range r.capabilitiesFor(run) {
		applyCapability(j, defs[n], r.Home)
	}
}

// applyCapability opens a jail for one capability. Built-in paths are
// home-relative, owner-defined ones absolute. A tool's socket folders are
// readable too (bubblewrap binds only what it may see).
func applyCapability(j *Jail, c capability, home string) {
	abs := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(home, p)
	}
	for _, p := range c.RO {
		j.RO = append(j.RO, abs(p))
	}
	for _, p := range c.RW {
		p = abs(p)
		if !c.user {
			_ = os.MkdirAll(p, 0o755)
		}
		j.RW = append(j.RW, p)
	}
	for _, p := range c.Sockets {
		j.UnixSockets = append(j.UnixSockets, abs(p))
		if within(abs(p), home) {
			j.RO = append(j.RO, abs(p))
		}
	}
	for _, p := range c.Frozen {
		j.Frozen = append(j.Frozen, abs(p))
	}
}

// capabilityNote is the environment line for the run's capabilities.
func (r *Runner) capabilityNote(run *Run) string {
	if r.GrantsPath == "" || run.access() == AccessChat {
		return ""
	}
	have := r.capabilitiesFor(run)
	defs := r.capabilityDefs()
	var b strings.Builder
	for _, n := range have {
		fmt.Fprintf(&b, "- Granted by your owner: %s\n", defs[n].Note)
	}
	var names []string
	for n := range defs {
		names = append(names, n)
	}
	sort.Strings(names)
	var lack []string
	for _, n := range names {
		if !slices.Contains(have, n) {
			lack = append(lack, n)
		}
	}
	if len(lack) > 0 {
		fmt.Fprintf(&b, "- Not granted to you here: %s. If a task needs one, don't try it: set the task blocked with needs_human and the reason, "+
			"and say your owner can run `kolo runner grant <name> --agent %s`.\n", strings.Join(lack, ", "), run.Agent.Handle)
	}
	return b.String()
}

// missingCapabilities are what the run's task requires that its agent is
// not granted here.
func (r *Runner) missingCapabilities(run *Run) []string {
	if run.Task == nil || len(run.Task.Requires) == 0 {
		return nil
	}
	have := r.capabilitiesFor(run)
	var out []string
	for _, c := range run.Task.Requires {
		if !slices.Contains(have, c) {
			out = append(out, c)
		}
	}
	return out
}

// preflight ends a task run before the model is called when the agent
// lacks a capability the task requires (0141): the task goes blocked with
// the command that grants it, which notifies the owner at once (0139), and
// no tokens are spent. nil lets the run go on.
func (r *Runner) preflight(ctx context.Context, run *Run) *Output {
	miss := r.missingCapabilities(run)
	if len(miss) == 0 {
		return nil
	}
	h := run.Agent.Handle
	var grants []string
	for _, c := range miss {
		grants = append(grants, fmt.Sprintf("`kolo runner grant %s --agent %s`", c, h))
	}
	why := fmt.Sprintf("needs %s, which @%s is not granted on runner %s. The owner can run %s on that computer, or give the task to an agent that has it.",
		strings.Join(miss, ", "), h, orStr(r.Name, r.Hostname), strings.Join(grants, " or "))
	r.logf("run %s: task %s needs %s; not granted to %s here: ended before the model was called", short(run.ID), shortTask(run.Task.ID), strings.Join(miss, ", "), h)
	if run.Token != "" && run.Task.Status != "blocked" {
		c := client.New(r.Client.BaseURL, run.Token)
		st, note := "blocked", "Blocked: "+why
		if len([]rune(note)) > 500 {
			note = string([]rune(note)[:499]) + "…"
		}
		if _, err := c.JSON(ctx, "PATCH", "/api/v1/tasks/"+client.Esc(run.Task.ID), map[string]any{"status": st, "status_note": note}, nil); err != nil {
			r.logf("run %s: blocking task %s: %v", short(run.ID), shortTask(run.Task.ID), err)
		}
	}
	return &Output{Text: "I can't start this task here: it " + why + "\n\nNext: blocked: missing " + strings.Join(miss, ", ")}
}
