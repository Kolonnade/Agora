// Command sbwrap runs a command the way kolo's runner confines a run on
// macOS: inside kolo's Seatbelt profile (confine.Jail.Seatbelt, with kolo's
// own paths from runner.NewJail), with the
// network limited to kolo's allow-list proxy (confine.Proxy) and kolo's
// environment scrub (runner.CleanEnv). It is an experiment helper (0168),
// not product code.
//
// It uses the pieces kolo uses: Karyatid's confine (0200) with Agora's names
// from package runner. confine.Sandbox does all of this in one call; sbwrap
// keeps its flags so the 0168 scripts still run.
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
	"strings"
	"syscall"

	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
)

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	rt := flag.String("rt", cli.Claude, "runtime: claude, codex or opencode")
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

	cRW, cRO, _, patterns := confine.CLIState(*rt, home, *codexHome)
	tro, trw := confine.Toolchains(home)
	j := runner.NewJail(confine.Jail{Home: home, RWPatterns: patterns,
		Deny:           confine.DenyPatterns(*work, home, confine.DefaultWorkspaceDeny()),
		NoWrite:        confine.DenyPatterns(*work, home, runner.WriteProtected()),
		SessionSockets: confine.SessionSocketPaths(os.Environ())})
	j.RO = append(append(j.RO, cRO...), tro...)
	j.RW = append(append(append(append(j.RW, trw...), cRW...), rw...), *work, *state)
	if *rt == cli.Codex && *codexEnvHome != "" && *codexEnvHome != *codexHome {
		j.RW = append(j.RW, *codexEnvHome)
	}
	if *rt == cli.Claude {
		// keychainFor: Claude Code signs in from the login Keychain.
		j.ROFiles = append(j.ROFiles, confine.LoginKeychain(home))
	}
	j.UnixSockets = unixSock

	var cenv []string
	if *keepEnv {
		cenv = os.Environ()
	} else {
		cenv = runner.CleanEnv(os.Environ(), confine.EnvOptions{Runtime: *rt})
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
	if *rt == cli.Codex && *codexEnvHome != "" {
		cenv = append(cenv, "CODEX_HOME="+*codexEnvHome)
	}
	var proxy *confine.Proxy
	if !*noProxy {
		proxy = &confine.Proxy{Allow: append(confine.ProviderHosts(*rt), allow...),
			Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, "[sbwrap] proxy: "+f+"\n", a...) }}
		if err := proxy.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "sbwrap: proxy:", err)
			os.Exit(1)
		}
		defer proxy.Close()
		j.ProxyPort = proxy.Port()
		u := proxy.URL()
		cenv = append(cenv, confine.ProxyEnv(u)...)
	}
	profile := j.Seatbelt()
	if *profileOut != "" {
		os.WriteFile(*profileOut, []byte(profile), 0o600)
	}
	cmd := exec.Command(confine.SandboxExec, append([]string{"-p", profile}, args...)...)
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
