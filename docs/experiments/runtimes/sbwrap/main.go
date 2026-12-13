// Command sbwrap runs a command the way kolo's runner confines a run on
// macOS: inside kolo's Seatbelt profile (runner.Jail.Seatbelt), with the
// network limited to kolo's allow-list proxy (runner.Proxy) and kolo's
// environment scrub (runner.CleanEnv). It is an experiment helper (0168),
// not product code.
//
// It reuses kolo's exported pieces. The pieces the runner keeps private
// (cliState, toolchains, providerHosts, writeProtected, the Codex home
// mirror) are reproduced below from internal/kolo/runner at the time of
// writing; keep them in step if those change.
//
//	sbwrap -rt claude -work DIR -state DIR [-codex-home DIR] [-allow host] [-profile-out F] -- CMD ARGS...
//
// kolo scrubs the environment (runner.CleanEnv) and then adds the run's own
// variables; SBWRAP_PASS=NAME,NAME names those to pass through after the
// scrub. stdin, stdout and stderr pass through; SIGINT and SIGTERM are forwarded;
// the exit code is the command's. The proxy's refusals go to stderr as
// "[sbwrap] ...".
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

// Reproduced from runner/proxy.go providerHosts.
var providerHosts = map[string][]string{
	runner.Claude:   {"api.anthropic.com", "*.anthropic.com", "claude.ai", "*.claude.ai", "claude.com", "*.claude.com"},
	runner.Codex:    {"api.openai.com", "*.openai.com", "chatgpt.com", "*.chatgpt.com", "*.oaiusercontent.com"},
	runner.OpenCode: {"opencode.ai", "*.opencode.ai", "models.dev", "openrouter.ai", "*.openrouter.ai", "api.anthropic.com", "api.openai.com", "generativelanguage.googleapis.com", "api.groq.com", "api.mistral.ai", "api.deepseek.com", "api.x.ai"},
}

// Reproduced from runner/workspace.go writeProtected.
var writeProtected = []string{
	"**/.git/hooks/**", "**/.git/config", "**/.envrc", "**/.vscode/**", "**/.idea/**",
	"**/.claude/**", "**/.mcp.json", "**/.codex/**", "**/.opencode/**", "**/opencode.json",
	"**/.husky/**", "**/.pre-commit-config.yaml", "**/.gitmodules", "**/.agora", "**/.agora/**",
}

// Reproduced from runner/sandbox.go cliState.
func cliState(rt, home, codexHome string) (rw, ro, patterns []string) {
	h := func(p string) string { return filepath.Join(home, p) }
	switch rt {
	case runner.Claude:
		rw = []string{h(".claude"), h(".claude.json"), h(".local/share/claude"), h(".local/state/claude"), h(".cache/claude"),
			h("Library/Caches/claude-cli-nodejs"), h(".config/claude")}
		patterns = []string{"^" + regexp.QuoteMeta(h(".claude.json")) + `\..*$`}
	case runner.Codex:
		rw = []string{codexHome}
	case runner.OpenCode:
		rw = []string{h(".local/share/opencode"), h(".config/opencode"), h(".cache/opencode"), h(".local/state/opencode")}
		ro = []string{h(".opencode")}
	}
	return
}

// Reproduced from runner/sandbox.go toolchains.
func toolchains(home string) (ro, rw []string) {
	h := func(p string) string { return filepath.Join(home, p) }
	ro = []string{h(".gitconfig"), h(".config/git"), h(".gitignore_global"), h(".local/bin"), h("go"), h(".cargo"), h(".rustup"),
		h(".nvm"), h(".bun"), h(".deno"), h(".pyenv"), h(".rbenv"), h(".volta"), h(".local/share/mise"), h(".swiftpm")}
	rw = []string{h("Library/Caches/go-build"), h("go/pkg/mod"), h(".npm"), h(".cache/pip"), h(".cache/uv"), h(".cargo/registry"),
		h("Library/Caches/org.swift.swiftpm"), h("Library/Developer/Xcode/DerivedData")}
	return
}

func main() {
	rt := flag.String("rt", runner.Claude, "runtime: claude, codex or opencode")
	work := flag.String("work", "", "the run's working folder (read and write)")
	state := flag.String("state", "", "the run's private state folder (read and write)")
	codexHome := flag.String("codex-home", "", "Codex: the user's CODEX_HOME (default ~/.codex)")
	codexEnvHome := flag.String("codex-env-home", "", "Codex: the CODEX_HOME the run gets (kolo's mirror); also read and write")
	profileOut := flag.String("profile-out", "", "write the Seatbelt profile here too")
	noProxy := flag.Bool("no-proxy", false, "leave the network open (no proxy)")
	keepEnv := flag.Bool("keep-env", false, "skip kolo's environment scrub")
	var allow, rw, unixSock, env list
	flag.Var(&allow, "allow", "another host the proxy lets through (repeatable)")
	flag.Var(&rw, "rw", "another path the run may read and write (repeatable)")
	flag.Var(&unixSock, "unix", "a folder whose Unix sockets the run may connect to (repeatable)")
	flag.Var(&env, "env", "NAME=VALUE to add to the run's environment (repeatable)")
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 || *work == "" || *state == "" {
		fmt.Fprintln(os.Stderr, "usage: sbwrap -rt RT -work DIR -state DIR -- CMD ARGS...")
		os.Exit(2)
	}
	home, _ := os.UserHomeDir()
	if *codexHome == "" {
		*codexHome = filepath.Join(home, ".codex")
	}
	os.MkdirAll(*state, 0o700)

	cRW, cRO, patterns := cliState(*rt, home, *codexHome)
	tro, trw := toolchains(home)
	j := &runner.Jail{Home: home, RWPatterns: patterns,
		Deny:           runner.DenyPatterns(*work, home, runner.DefaultWorkspaceDeny),
		NoWrite:        runner.DenyPatterns(*work, home, writeProtected),
		SessionSockets: runner.SessionSocketPaths(os.Environ())}
	j.RO = append(append(j.RO, cRO...), tro...)
	j.RW = append(append(append(append(j.RW, trw...), cRW...), rw...), *work, *state)
	if *rt == runner.Codex && *codexEnvHome != "" && *codexEnvHome != *codexHome {
		j.RW = append(j.RW, *codexEnvHome)
	}
	if *rt == runner.Claude {
		// keychainFor: Claude Code signs in from the login Keychain.
		j.ROFiles = append(j.ROFiles, filepath.Join(home, "Library/Keychains/login.keychain-db"))
	}
	j.UnixSockets = unixSock

	var cenv []string
	if *keepEnv {
		cenv = os.Environ()
	} else {
		cenv = runner.CleanEnv(os.Environ(), runner.EnvOptions{Runtime: *rt})
	}
	// What kolo adds to a run's environment after the scrub (a runtime's
	// config, a server password, the MCP token): names listed in
	// SBWRAP_PASS pass through from sbwrap's own environment.
	for _, name := range strings.Split(os.Getenv("SBWRAP_PASS"), ",") {
		if v, ok := os.LookupEnv(name); ok && name != "" {
			cenv = append(cenv, name+"="+v)
		}
	}
	cenv = append(cenv, env...)
	if *rt == runner.Codex && *codexEnvHome != "" {
		cenv = append(cenv, "CODEX_HOME="+*codexEnvHome)
	}
	var proxy *runner.Proxy
	if !*noProxy {
		proxy = &runner.Proxy{Allow: append(append([]string{}, providerHosts[*rt]...), allow...),
			Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, "[sbwrap] proxy: "+f+"\n", a...) }}
		if err := proxy.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "sbwrap: proxy:", err)
			os.Exit(1)
		}
		defer proxy.Close()
		j.ProxyPort = proxy.Port()
		u := proxy.URL()
		cenv = append(cenv, "HTTPS_PROXY="+u, "HTTP_PROXY="+u, "https_proxy="+u, "http_proxy="+u, "ALL_PROXY="+u, "all_proxy="+u,
			"NO_PROXY=localhost,127.0.0.1,::1", "no_proxy=localhost,127.0.0.1,::1")
	}
	profile := j.Seatbelt()
	if *profileOut != "" {
		os.WriteFile(*profileOut, []byte(profile), 0o600)
	}
	cmd := exec.Command(runner.SandboxExec, append([]string{"-p", profile}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = cenv
	cmd.Dir = *work
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "sbwrap:", err)
		os.Exit(1)
	}
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for s := range sig {
			cmd.Process.Signal(s)
		}
	}()
	err := cmd.Wait()
	if proxy != nil {
		if b := proxy.Blocked(); len(b) > 0 {
			fmt.Fprintf(os.Stderr, "[sbwrap] proxy refused: %s\n", strings.Join(b, ", "))
		}
		proxy.Close()
	}
	if ee, ok := err.(*exec.ExitError); ok {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			os.Exit(128 + int(ws.Signal()))
		}
		os.Exit(ee.ExitCode())
	} else if err != nil {
		fmt.Fprintln(os.Stderr, "sbwrap:", err)
		os.Exit(1)
	}
}
