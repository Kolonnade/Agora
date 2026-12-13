package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// The pieces of a run's confinement that long-lived runtimes (0169,
// internal/kolo/runner/runtime) reuse: the same Seatbelt or bubblewrap
// profile, allow-list proxy and CLI state paths as a one-shot run, without
// a *Runner or a *Run. One-shot runs build theirs in Runner.confine; both
// share newJail and ProxyEnv, so they cannot drift apart.

// CLIState are the home paths a CLI needs for its login, settings,
// sessions and caches (read and write), the paths and single files it may
// only read, and regexes for files next to them (Claude Code's
// ~/.claude.json and its atomic-rename temp files).
func CLIState(rt, home, codexHome string) (rw, ro, roFiles, patterns []string) {
	return cliState(rt, home, codexHome)
}

// Toolchains are home paths shell commands commonly need: Git settings,
// language toolchains and installed tools (read only), and build caches
// (read and write).
func Toolchains(home string) (ro, rw []string) { return toolchains(home) }

// ProviderHosts are the hosts a runtime needs to reach its model and log
// in (a copy).
func ProviderHosts(rt string) []string { return slices.Clone(providerHosts[rt]) }

// GitHosts are the hosts agents with a shell may push to and pull from (a
// copy).
func GitHosts() []string { return slices.Clone(gitHosts) }

// WriteProtected are the globs never writable inside a shared workspace
// (a copy): hooks, editor and agent settings, the broker's scripts.
func WriteProtected() []string { return slices.Clone(writeProtected) }

// LoginKeychain is the login Keychain file Claude Code signs in from.
func LoginKeychain(home string) string { return loginKeychain(home) }

// ProxyEnv are the variables that send a CLI's traffic through the proxy
// at url, keeping localhost (kolo's MCP endpoint) off it.
func ProxyEnv(url string) []string {
	return []string{"HTTPS_PROXY=" + url, "HTTP_PROXY=" + url, "https_proxy=" + url, "http_proxy=" + url, "ALL_PROXY=" + url, "all_proxy=" + url,
		"NO_PROXY=localhost,127.0.0.1,::1", "no_proxy=localhost,127.0.0.1,::1"}
}

// newJail is the outer sandbox's file policy for a CLI: its state,
// toolchains, the working folder, scratch and state folder read and write,
// the workspace's deny and allow globs, and the write-protected globs.
func newJail(rt, home, codexHome, work, scratch, stateDir string, deny, allow, environ []string) *Jail {
	rw, ro, roFiles, patterns := cliState(rt, home, codexHome)
	tro, trw := toolchains(home)
	j := &Jail{Home: home, RWPatterns: patterns, ROFiles: roFiles, Deny: deny, Allow: allow,
		SessionSockets: SessionSocketPaths(environ)}
	j.RO = append(append(j.RO, ro...), tro...)
	j.RW = append(append(j.RW, trw...), rw...)
	for _, d := range []string{work, scratch, stateDir} {
		if d != "" {
			j.RW = append(j.RW, d)
		}
	}
	j.NoWrite = DenyPatterns(work, home, writeProtected)
	return j
}

// Sandbox confines one long-lived runtime process as a one-shot run of the
// same agent is confined: the outer sandbox (Seatbelt or bubblewrap) and,
// under Seatbelt, the allow-list proxy. Build it once per process; the
// paths and hosts are fixed for the process's life. The environment scrub
// (CleanEnv) is the caller's: Confine only adds the proxy's variables.
type Sandbox struct {
	// Mech is "seatbelt" or "bwrap" (from OuterSandbox). "" confines
	// nothing (--outer-sandbox=false), as for one-shot runs.
	Mech    string
	Runtime string
	Home    string
	// CodexHome is the user's CODEX_HOME; CodexEnvHome the one the
	// process runs with (kolo's mirror), when they differ.
	CodexHome, CodexEnvHome string
	// Work is the working folder, Scratch the agent's private folder (may
	// equal Work), State the process's private state folder.
	Work, Scratch, State string
	// Shared: Work is a shared workspace, so the write-protected globs
	// apply (not under full access).
	Shared bool
	// Deny and Allow are absolute workspace globs (DenyPatterns).
	Deny, Allow []string
	// RW and RO are more paths (--sandbox-write, --sandbox-read, presets).
	RW, RO []string
	// Keychain lets the process read the login Keychain file (Claude Code
	// signing in without a token; git over HTTPS).
	Keychain bool
	// Checkouts are the owner's checkouts the process must not change.
	Checkouts []string
	// Hosts are the hosts it may reach; containing "*" means any (no
	// proxy). Narrow, once true, cuts them to NarrowHosts (0138).
	Hosts       []string
	Narrow      func() bool `json:"-"`
	NarrowHosts []string
	// Environ is kolo's own environment, for the cross-session socket
	// paths to close (0059).
	Environ []string
	Logf    func(format string, args ...any) `json:"-"`
	// Prebuilt, when set, is the whole file policy, built by the runner
	// exactly as for a one-shot run of the same agent (a live process,
	// 0173); the path fields above are then not used.
	Prebuilt *Jail `json:"jail,omitempty"`
}

// Jail is the file policy Confine applies.
func (s *Sandbox) Jail() *Jail {
	if s.Prebuilt != nil {
		j := *s.Prebuilt
		j.ProxyPort = 0
		return &j
	}
	j := newJail(s.Runtime, s.Home, s.CodexHome, s.Work, s.Scratch, s.State, s.Deny, s.Allow, s.Environ)
	if s.CodexEnvHome != "" && s.CodexEnvHome != s.CodexHome {
		j.RW = append(j.RW, s.CodexEnvHome)
	}
	j.RW = append(j.RW, s.RW...)
	j.RO = append(j.RO, s.RO...)
	if s.Keychain {
		j.ROFiles = append(j.ROFiles, loginKeychain(s.Home))
	}
	if !s.Shared {
		j.NoWrite = nil
	}
	j.Checkouts = s.Checkouts
	return j
}

// Confine wraps inv in the outer sandbox and starts the proxy. The
// returned cleanup stops the proxy; call it once the process has exited.
// inv itself is not changed.
func (s *Sandbox) Confine(inv *Invocation) (*Invocation, func(), error) {
	if s == nil || s.Mech == "" {
		return inv, func() {}, nil
	}
	if s.Home == "" {
		return nil, nil, errors.New("sandbox: no home folder")
	}
	j := s.Jail()
	in := *inv
	in.Env = slices.Clone(inv.Env)
	cleanup := func() {}
	if s.Mech == "seatbelt" && !slices.Contains(s.Hosts, "*") {
		logf := s.Logf
		if logf == nil {
			logf = func(string, ...any) {}
		}
		p := &Proxy{Allow: s.Hosts, Logf: logf, Narrow: s.Narrow, NarrowAllow: s.NarrowHosts}
		if err := p.Start(); err != nil {
			return nil, nil, fmt.Errorf("sandbox proxy: %w", err)
		}
		j.ProxyPort = p.Port()
		in.Env = append(in.Env, ProxyEnv(p.URL())...)
		cleanup = p.Close
	}
	out, err := j.wrap(s.Mech, &in)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return out, cleanup, nil
}

// ToolStep is the redacted one-line step for one tool call, as one-shot
// runs show it: id deduplicates (a call seen again returns false), parent
// is the id of the subagent call it runs under ("" for the main agent).
// Long-lived adapters whose stream differs from the one-shot format (the
// Codex app server, OpenCode's event stream) map each tool call to its
// name and input and call this.
func (e *StepExtractor) ToolStep(id, name string, input map[string]json.RawMessage, parent string) (Step, bool) {
	if id != "" && e.markSeen("tool:"+id) {
		return Step{}, false
	}
	var st Step
	var ok bool
	if isSubagentTool(name) {
		st, ok = e.subagentStep("Starting", id, input)
	} else {
		st, ok = formatToolStep(name, input, e.San, e.now())
	}
	if ok && parent != "" {
		st, ok = finalizeStep(fmt.Sprintf("Subagent %d: %s", e.subagentNum(parent), st.Text), st.Tool, st.At)
	}
	return st, ok
}

// CodexHome is the user's CODEX_HOME: from env, else (env nil) kolo's own
// environment, else ~/.codex.
func CodexHome(home string, env []string) string { return codexHome(home, env) }

// LinkCodexHome keeps dir as kolo's mirror of the user's CODEX_HOME
// (symlinks to everything but the user's global AGENTS.md) and returns
// it. A Codex process runs with CODEX_HOME set to the mirror; call
// RelinkCodexHome when it exits, as one-shot runs do, so a token Codex
// refreshed in the mirror reaches the user's own CODEX_HOME. The caller
// serializes calls for one mirror.
func LinkCodexHome(real, dir string) (string, error) { return linkCodexHome(real, dir) }

// RelinkCodexHome repairs the mirror after a Codex process.
func RelinkCodexHome(real, dir string) { relinkCodexHome(real, dir) }
