package main

import (
	"context"
	"fmt"
	"html"
	"log"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/daemon"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Agora/internal/kolo/update"
)

const helpRunner = `usage: kolo runner [--profile name] [--name NAME] [--concurrency 3] [--timeout 20m]
                   [--runtime claude,codex,opencode] [--dir DIR] [--env NAME ...]
                   [--pass-env NAME ...] [--no-full-from-others=false] [--unsandboxed-shell]
                   [--workspace DIR] [--workspace-for HANDLE=DIR ...] [--workspace-deny GLOB ...] [--workspace-allow GLOB ...]
                   [--codex-network] [--allow-host HOST ...] [--outer-sandbox=false]
                   [--sandbox-read PATH ...] [--sandbox-write PATH ...]
                   [--print-launchd | --print-systemd]

Runs hosted Agora agents on this machine. The profile's key needs the
agents:run scope; the runner serves the agents owned by the key's member.

It reports itself and the CLIs it finds (claude, codex, opencode: version
and models) every 30s, long-polls for runs, and for each run:

  1. prepares ~/.local/share/agora-runner/<agent>/<room>/ with an outbox/,
     and copies the tasks of the room's team into its tasks/<team>/ folder,
     one Markdown file per task (a read-only copy, refreshed every run);
  2. runs the agent's CLI with its instructions, the room's recent messages
     and the triggering message, and the run token wired into Agora's MCP
     server, at the agent's access level (chat, workspace or full);
  3. uploads what the agent left in outbox/ (and images Codex generated),
     posts the final answer as the agent and finishes the run. An answer of
     NO_REPLY posts nothing.

An agent runs one run at a time; --concurrency bounds all runs. A run is
stopped after --timeout, or when it is cancelled in Agora. CLI sessions are
kept per agent and room (state.json in --dir), so agents remember earlier
turns.

Safety. Room messages are untrusted input: the prompt tells agents so,
tells them never to share secrets or files from this machine, and says so
explicitly when the person who woke the agent is not its owner. Before
posting, the runner redacts obvious secrets (AWS, GitHub, OpenAI,
Anthropic and Agora keys, private keys, NAME=secret lines) from the reply
and from text files in outbox/, and never uploads files named like .env,
*.pem, *.key, id_rsa or credentials*.

The CLIs run with a reduced environment: HOME, PATH, locale and proxies,
plus only their own provider variables (claude: ANTHROPIC_*, CLAUDE_CODE_*;
codex: OPENAI_*; opencode: OPENCODE_*, OPENROUTER_API_KEY). Cloud, Git and
SSH credentials (AWS_*, GITHUB_TOKEN, SSH_AUTH_SOCK, *_API_KEY, ...) are
dropped. --env NAME passes another non-secret variable to every run;
--pass-env NAME passes a secret one, and only to agents with full access.
Sign in to each CLI first as the user that runs kolo runner.

Workspace. By default each agent works in a private, empty directory under
--dir. --workspace ~/Developer makes the CLI start in that directory instead
(your repositories); --workspace-for elliot=~/Developer/app sets one
agent's. Agents keep their notes and outbox in their private directory and
are told to work on a git branch per task. Store the setting with
kolo config set --workspace. Inside a workspace these stay unreadable,
unwritable and are never uploaded: .env*, *.pem, *.key, *.p12, SSH keys,
.aws/, .ssh/, credentials and secrets data files, Secrets*.md, plus each
--workspace-deny glob (relative to the workspace, or ~/...). In the outer
sandbox, each --workspace-allow glob (relative to the workspace, e.g.
**/.venv/** or **/node_modules/**) is exempt from that list, so pip and npm
can write the CA bundles and test keys they ship; such files are still
never uploaded. Git hooks and
config, .envrc and editor/agent settings are write-protected. At start the
runner lists secret-looking files it finds and which ones the list misses.

Outer sandbox (on by default). Every CLI runs inside the runner's own
sandbox: Seatbelt (sandbox-exec) on macOS, bubblewrap on Linux. The home
folder is closed except the workspace, the agent's directory, the CLI's
own state (~/.claude, ~/.codex, ~/.local/share/opencode, ...), Git settings
and toolchains (read only) and build caches; secrets in the workspace stay
denied. On macOS the network is limited to a per-run proxy that allows the
CLI's provider, Agora, GitHub/GitLab for agents with a shell, and
--allow-host; full access and --codex-network open it. Seatbelt does not
nest, so the CLIs' own sandboxes are turned off under it. If the sandbox
cannot start, the runner refuses to start; --outer-sandbox=false falls back
to the CLIs' own sandboxes (Codex can then read your home folder). Linux
has no network filtering. --sandbox-read and --sandbox-write open more home
paths.

--no-full-from-others (on by default) runs an agent with full access at
workspace access when someone other than its owner, or the owner's own
agents, woke it; --no-full-from-others=false keeps full access and logs a
warning each such run. Without the outer sandbox, OpenCode (which has none
of its own) runs workspace agents as chat unless --unsandboxed-shell.

It talks to the profile's URL only (HTTPS, through HTTPS_PROXY if set),
long-polls for at most 25 s at a time, and when the server is unreachable
it retries with backoff up to a minute apart, so it rides out restarts.

Each agent keeps one CLI session per room, so it remembers earlier turns.
A session is replaced by a fresh one after --session-turns turns (default
20) or once its prompts and replies reach --session-chars characters
(default 200000); the fresh session starts with the room's pinned notes
and the messages System 1 chose, so nothing lasting is lost.

--name defaults to the host name. --runtime limits which CLIs are offered.
--print-launchd and --print-systemd print a service definition that keeps
the runner running.
`

func cmdRunner(a *app, args []string) error {
	f := newFlags("runner")
	name := f.String("name", "", "runner name shown in Agora (default: host name)")
	concurrency := f.Int("concurrency", 3, "most runs at once")
	timeout := f.String("timeout", "20m", "stop a run after this long")
	sessTurns := f.Int("session-turns", runner.DefaultSessionTurns, "start a fresh CLI session for an agent in a room after this many turns (0: never)")
	sessChars := f.Int("session-chars", runner.DefaultSessionChars, "start a fresh CLI session once the prompts and replies of one have reached this many characters (0: never)")
	dir := f.String("dir", "", "runner directory (default ~/.local/share/agora-runner)")
	var rts, envs list
	f.Var(&rts, "runtime", "offer only these runtimes (repeatable or comma-separated)")
	f.Var(&envs, "env", "pass this non-secret environment variable to the CLIs (repeatable)")
	var passEnv, agentEnv, agentSecretEnv list
	f.Var(&passEnv, "pass-env", "pass this secret environment variable to agents with full access (repeatable)")
	f.Var(&agentEnv, "agent-env", "HANDLE=NAME[=VALUE][,...]: pass these environment variables to this agent's runs (repeatable)")
	f.Var(&agentSecretEnv, "agent-secret-env", "HANDLE=NAME[,NAME...]: like --agent-env, for names that look secret; values come from the runner's environment (repeatable)")
	noFullFromOthers := f.Bool("no-full-from-others", true, "run full-access agents at workspace access when someone other than the owner woke them")
	unsandboxed := f.Bool("unsandboxed-shell", false, "without the outer sandbox, let OpenCode workspace agents run shell commands")
	workspace := f.String("workspace", "", "the directory agents work in, e.g. ~/Developer (default: a private directory per agent)")
	var wsFor, wsDeny, wsAllow, allowHosts, sbRead, sbWrite list
	f.Var(&wsFor, "workspace-for", "HANDLE=DIR: this agent's workspace (repeatable)")
	f.Var(&wsDeny, "workspace-deny", "a glob agents may never read, write or upload (repeatable)")
	f.Var(&wsAllow, "workspace-allow", "a glob inside the workspace the deny list doesn't cover in the outer sandbox, e.g. **/.venv/** (repeatable)")
	codexNet := f.Bool("codex-network", false, "give Codex agents open network access (git push, package installs)")
	outer := f.Bool("outer-sandbox", true, "confine every CLI in the runner's own sandbox (Seatbelt on macOS, bubblewrap on Linux)")
	f.Var(&allowHosts, "allow-host", "another host runs may reach through the outer sandbox (repeatable; *.example.com for subdomains)")
	f.Var(&sbRead, "sandbox-read", "another home path the outer sandbox lets CLIs read (repeatable)")
	f.Var(&sbWrite, "sandbox-write", "another home path the outer sandbox lets CLIs read and write (repeatable)")
	launchd := f.Bool("print-launchd", false, "print a launchd LaunchAgent plist")
	systemd := f.Bool("print-systemd", false, "print a systemd user unit")
	if pos, err := f.parse(args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	if *concurrency < 1 {
		return usagef("--concurrency must be at least 1")
	}
	if *sessTurns < 0 || *sessChars < 0 {
		return usagef("--session-turns and --session-chars can't be negative")
	}
	for _, n := range envs {
		if runner.SecretName(n) {
			return usagef("--env %s looks like a secret; use --pass-env %s, which passes it only to agents with full access", n, n)
		}
	}
	to, err := parseTimeout(*timeout)
	if err != nil {
		return usagef("--timeout: %v", err)
	}
	var only []string
	for _, v := range rts {
		for _, r := range strings.Split(v, ",") {
			r = strings.TrimSpace(r)
			if r == "" {
				continue
			}
			if !slices.Contains(runner.AllRuntimes, r) {
				return usagef("--runtime: unknown runtime %q (claude, codex or opencode)", r)
			}
			only = append(only, r)
		}
	}
	if *launchd || *systemd {
		return printRunnerService(a, *launchd, args)
	}
	c, res, err := a.client(f)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	host = strings.TrimSuffix(host, ".local")
	n := strings.TrimSpace(*name)
	if n == "" {
		n = host
		if i := strings.IndexByte(n, '.'); i > 0 {
			n = n[:i]
		}
	}
	d := *dir
	if strings.HasPrefix(d, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			d = filepath.Join(h, d[2:])
		}
	}
	logger := log.New(a.stderr, "kolo runner: ", log.LstdFlags)
	home, _ := os.UserHomeDir()
	ws, wsMap, deny, allow := "", map[string]string{}, []string{}, []string{}
	cnet := *codexNet
	if rs := res.Profile; rs != nil && rs.Runner != nil {
		ws, deny, cnet = rs.Runner.Workspace, append(deny, rs.Runner.WorkspaceDeny...), cnet || rs.Runner.CodexNetwork
		allow = append(allow, rs.Runner.WorkspaceAllow...)
		for h, dd := range rs.Runner.WorkspaceFor {
			wsMap[h] = dd
		}
	}
	if *workspace != "" {
		ws = *workspace
	}
	if ws != "" {
		if ws, err = runner.CheckWorkspace(ws, home); err != nil {
			return usagef("--workspace: %v", err)
		}
	}
	agentEnvMap := map[string][]string{}
	for _, set := range []struct {
		flag   string
		vals   list
		secret bool
	}{{"--agent-env", agentEnv, false}, {"--agent-secret-env", agentSecretEnv, true}} {
		for _, kv := range set.vals {
			h, names, ok := strings.Cut(kv, "=")
			h = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(h), "@"))
			if !ok || h == "" || strings.TrimSpace(names) == "" {
				return usagef("%s %q: want HANDLE=NAME[,NAME...]", set.flag, kv)
			}
			for _, e := range strings.Split(names, ",") {
				e = strings.TrimSpace(e)
				n, _, hasValue := strings.Cut(e, "=")
				if hasValue && set.secret {
					return usagef("%s @%s: give %s's value in the runner's environment, not on the command line", set.flag, h, n)
				}
				if err := runner.CheckAgentEnv(n, set.secret); err != nil {
					return usagef("%s @%s: %v", set.flag, h, err)
				}
				agentEnvMap[h] = slices.DeleteFunc(agentEnvMap[h], func(x string) bool { return x == n || strings.HasPrefix(x, n+"=") })
				agentEnvMap[h] = append(agentEnvMap[h], e)
			}
		}
	}
	for _, kv := range wsFor {
		h, dd, err := parseWorkspaceFor(kv, home)
		if err != nil {
			return err
		}
		wsMap[h] = dd
	}
	for h, dd := range wsMap {
		if wsMap[h], err = runner.CheckWorkspace(dd, home); err != nil {
			return usagef("workspace for @%s: %v", h, err)
		}
	}
	deny = append(deny, wsDeny...)
	for _, g := range wsAllow {
		if err := runner.CheckWorkspaceAllow(g); err != nil {
			return usagef("--workspace-allow: %v", err)
		}
		allow = append(allow, strings.TrimSpace(g))
	}
	expand := func(ps []string) []string {
		var out []string
		for _, p := range ps {
			out = append(out, runner.ExpandHome(p, home))
		}
		return out
	}
	mech := ""
	if *outer {
		m, err := runner.OuterSandbox(a.ctx)
		if err != nil {
			return fmt.Errorf("the outer sandbox is unavailable: %v. Runs would not be confined, so the runner will not start. Fix it, or start with --outer-sandbox=false to rely on each CLI's own sandbox (Codex can then read your home folder)", err)
		}
		mech = m
	}
	r := &runner.Runner{
		Client:         c,
		Name:           n,
		Hostname:       host,
		Version:        versionString(),
		Concurrency:    *concurrency,
		Timeout:        to,
		SessionTurns:   *sessTurns,
		SessionChars:   *sessChars,
		Dir:            d,
		Detector:       &runner.Detector{Only: only},
		ExtraEnv:       envs,
		PassEnv:        passEnv,
		AgentEnv:       agentEnvMap,
		Policy:         runner.Policy{FullFromOthers: !*noFullFromOthers, UnsandboxedShell: *unsandboxed},
		Workspace:      ws,
		WorkspaceFor:   wsMap,
		WorkspaceDeny:  deny,
		WorkspaceAllow: allow,
		CodexNetwork:   cnet,
		AllowHosts:     allowHosts,
		Outer:          mech,
		SandboxRead:    expand(sbRead),
		SandboxWrite:   expand(sbWrite),
		Home:           home,
		Logf:           func(format string, args ...any) { logger.Printf(format, args...) },
		UpdateAvailable: func(ctx context.Context) (bool, error) {
			st, err := update.Check(ctx, c.HTTP, res.URL)
			if err != nil {
				return false, err
			}
			return !st.Current(), nil
		},
	}
	if to == 0 {
		r.Timeout = 24 * time.Hour
	}
	logger.Printf("%s as profile %q at %s", n, res.Name, res.URL)
	if w := plainHTTPWarning(res.URL); w != "" {
		logger.Printf("%s", w)
	}
	if !*noFullFromOthers {
		logger.Printf("WARNING: --no-full-from-others=false: agents with full access keep it when other people or their agents wake them")
	}
	if *unsandboxed {
		logger.Printf("WARNING: --unsandboxed-shell: OpenCode agents with workspace access can run shell commands without a sandbox")
	}
	if len(passEnv) > 0 {
		logger.Printf("passing %s to agents with full access", strings.Join(passEnv, ", "))
	}
	for _, h := range slices.Sorted(maps.Keys(agentEnvMap)) {
		var names []string
		for _, e := range agentEnvMap[h] {
			n, _, _ := strings.Cut(e, "=")
			names = append(names, n)
		}
		logger.Printf("passing %s to @%s when its owner wakes it (workspace or full access)", strings.Join(names, ", "), h)
	}
	err = r.Run(a.ctx)
	if a.ctx.Err() != nil {
		logger.Printf("shutting down")
		return nil
	}
	return err
}

// printRunnerService adapts the daemon's service definitions to run
// `kolo runner` with the same flags.
func printRunnerService(a *app, launchd bool, args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	home, _ := os.UserHomeDir()
	path := daemon.ServicePath(home, filepath.Dir(exe))
	var keep []string
	if a.profile != "" {
		keep = append(keep, "--profile", a.profile)
	}
	keep = append(keep, "runner")
	for _, s := range args {
		if s == "--print-launchd" || s == "-print-launchd" || s == "--print-systemd" || s == "-print-systemd" {
			continue
		}
		keep = append(keep, s)
	}
	if launchd {
		var b strings.Builder
		for _, s := range keep {
			b.WriteString("    <string>" + html.EscapeString(s) + "</string>\n")
		}
		out := daemon.Launchd(exe, home, path)
		out = strings.Replace(out, "    <string>daemon</string>\n", b.String(), 1)
		out = strings.ReplaceAll(out, daemon.LaunchdLabel, daemon.LaunchdLabel+".runner")
		out = strings.ReplaceAll(out, "kolo-daemon.log", "kolo-runner.log")
		a.printf("%s", out)
		return nil
	}
	sd := daemon.Systemd(exe, path)
	q := make([]string, len(keep))
	for i, s := range keep {
		q[i] = systemdQuote(s)
	}
	lines := strings.Split(sd, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "ExecStart=") {
			lines[i] = "ExecStart=" + systemdQuote(exe) + " " + strings.Join(q, " ")
		}
		if strings.HasPrefix(l, "Description=") {
			lines[i] = "Description=kolo runner (Agora hosted agents)"
		}
	}
	out := strings.Join(lines, "\n")
	out = strings.ReplaceAll(out, "kolo.service", "kolo-runner.service")
	out = strings.ReplaceAll(out, "-u kolo -f", "-u kolo-runner -f")
	a.printf("%s", out)
	return nil
}

// plainHTTPWarning warns when the runner key would cross a network in
// clear text: an http:// URL for a host other than this machine.
func plainHTTPWarning(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" {
		return ""
	}
	h := u.Hostname()
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return ""
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return ""
	}
	return "warning: " + raw + " is plain HTTP; the runner key and every run token cross the network unencrypted. Use https://"
}

func systemdQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"'\\$%") {
		return s
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", "$$", "%", "%%").Replace(s) + `"`
}
