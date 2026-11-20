package main

import (
	"html"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/daemon"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

const helpRunner = `usage: kolo runner [--profile name] [--name NAME] [--concurrency 3] [--timeout 20m]
                   [--runtime claude,codex,opencode] [--dir DIR] [--env NAME ...]
                   [--print-launchd | --print-systemd]

Runs hosted Agora agents on this machine. The profile's key needs the
agents:run scope; the runner serves the agents owned by the key's member.

It reports itself and the CLIs it finds (claude, codex, opencode: version
and models) every 30s, long-polls for runs, and for each run:

  1. prepares ~/.local/share/agora-runner/<agent>/<room>/ with an outbox/;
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

The CLIs run with a reduced environment (HOME, PATH, locale, proxies and
provider variables such as ANTHROPIC_*, OPENAI_*, OPENCODE_*, AWS_*); --env
NAME passes another variable through. Sign in to each CLI first as the user
that runs kolo runner.

It talks to the profile's URL only (HTTPS, through HTTPS_PROXY if set),
long-polls for at most 25 s at a time, and when the server is unreachable
it retries with backoff up to a minute apart, so it rides out restarts.

--name defaults to the host name. --runtime limits which CLIs are offered.
--print-launchd and --print-systemd print a service definition that keeps
the runner running.
`

func cmdRunner(a *app, args []string) error {
	f := newFlags("runner")
	name := f.String("name", "", "runner name shown in Agora (default: host name)")
	concurrency := f.Int("concurrency", 3, "most runs at once")
	timeout := f.String("timeout", "20m", "stop a run after this long")
	dir := f.String("dir", "", "runner directory (default ~/.local/share/agora-runner)")
	var rts, envs list
	f.Var(&rts, "runtime", "offer only these runtimes (repeatable or comma-separated)")
	f.Var(&envs, "env", "pass this environment variable to the CLIs (repeatable)")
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
	r := &runner.Runner{
		Client:      c,
		Name:        n,
		Hostname:    host,
		Version:     versionString(),
		Concurrency: *concurrency,
		Timeout:     to,
		Dir:         d,
		Detector:    &runner.Detector{Only: only},
		ExtraEnv:    envs,
		Logf:        func(format string, args ...any) { logger.Printf(format, args...) },
	}
	if to == 0 {
		r.Timeout = 24 * time.Hour
	}
	logger.Printf("%s as profile %q at %s", n, res.Name, res.URL)
	if w := plainHTTPWarning(res.URL); w != "" {
		logger.Printf("%s", w)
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
