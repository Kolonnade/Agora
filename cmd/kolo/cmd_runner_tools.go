package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Karyatid/confine"
)

const helpRunnerTools = `usage: kolo runner tools list [--json]
       kolo runner tools catalog [--json]
       kolo runner tools add NAME [NAME ...]          (ready-made tools from the catalog)
       kolo runner tools add NAME [--read PATH ...] [--write PATH ...] [--socket PATH ...]
                             [--host HOST ...] [--env NAME=VALUE ...] [--pass-env NAME ...]
                             [--probe "COMMAND ARGS"] [--about TEXT] [--note TEXT]
       kolo runner tools add --file tool.json
       kolo runner tools remove NAME
       kolo runner tools check NAME [-- COMMAND ARGS ...]

Your own tools (0150). The outer sandbox closes your home folder and the
network to agents, so a tool that keeps state in your home folder, talks
to a daemon's socket or reaches a server is refused. Describe what the
tool needs, and the sandbox opens exactly that for the agents you grant
it to:

  --read PATH     a folder or file the tool reads (absolute or ~/...)
  --write PATH    a folder or file it reads and writes
  --socket PATH   a folder (or file) of Unix sockets it connects to, such as
                  a daemon's control socket
  --host HOST     a network host it reaches (registry.example.com, or
                  *.example.com), through the run's allow-list proxy
  --env N=V       a variable set for the run (~/ in V is your home folder)
  --pass-env N    a variable copied from the runner's own environment
  --probe CMD     a command that shows the tool works, for check
  --about TEXT    one line for you; --note TEXT tells the agent how to use it

Paths outside your home folder are readable already; programs on the
runner's PATH run as they are. Nothing opens what kolo always hides
(~/.ssh, ~/.aws, ~/.gnupg, ~/.config/kolo, the Keychains and the like),
nor your whole home folder; the deny list still applies in workspaces.
add replaces a tool of the same name; --file reads one tool (the JSON
that list --json prints).

A tool does nothing until you grant it: kolo runner grant NAME --all, or
--agent HANDLE for some agents (kolo runner grant --help). Grants and
tools apply from each run's next start: no reload needed. Chat runs get
no tools. check runs the probe (or the command after --) once in the
sandbox with only that tool opened, and shows its output: use it to find
what the tool still needs.

Ready-made tools (0151). kolo runner tools catalog lists tools kolo
knows how to set up (Tart, Xcode and the Simulator, Playwright,
PlatformIO, LM Studio, Docker, Postgres, Android, Gradle, ...) and which
are installed here. kolo runner tools add xcode playwright adds them as
they are; add one again with flags to change it, or edit tools.json.

Tart is one of them, and kolo builds no tool in: kolo runner tools add
tart, then kolo runner grant tart --all. Its "gateway": "tart" means
kolo's VM gateway does the work outside the sandbox (a turn in the
tart-lease queue, the golden image only, the run's own clone only), and
the sandbox stays closed to ~/.tart. Adding it copies your tart-lease and
tart-golden into kolo's config folder; add it again after you change
them.

Example, your own tool: Docker through Colima:
  kolo runner tools add docker --socket ~/.colima/default \
      --env DOCKER_HOST=unix://~/.colima/default/docker.sock \
      --host registry-1.docker.io --host auth.docker.io \
      --host production.cloudflare.docker.com --probe "docker version"
  kolo runner tools check docker
  kolo runner grant docker --all

Each tool widens what agents can do on this computer: an agent setting up
kolo for you asks first.`

func runnerTools(a *app, args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		a.printf("%s\n", helpRunnerTools)
		return nil
	}
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	path := runner.UserToolsPath(dir)
	t, err := runner.LoadUserTools(path)
	if err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	switch args[0] {
	case "list":
		f := newFlags("runner tools list")
		asJSON := f.Bool("json", false, "print JSON")
		if _, err := f.parse(args[1:]); err != nil {
			return subHelp(a, err, helpRunnerTools)
		}
		if *asJSON {
			b, _ := json.MarshalIndent(t, "", "  ")
			a.printf("%s\n", b)
			return nil
		}
		if len(t.Tools) == 0 {
			a.printf("No tools defined. Add one with kolo runner tools add (kolo runner tools --help).\n")
			return nil
		}
		g, _ := runner.LoadGrants(runner.GrantsPath(dir))
		for _, x := range t.Tools {
			a.printf("%s%s\n", x.Name, strIf(x.About != "", ": "+x.About))
			for _, l := range [][2]any{{"read", x.Read}, {"write", x.Write}, {"sockets", x.Sockets}, {"hosts", x.Hosts}, {"env", x.Env}, {"pass env", x.PassEnv}} {
				if v := l[1].([]string); len(v) > 0 {
					a.printf("  %-8s %s\n", l[0], strings.Join(v, ", "))
				}
			}
			if len(x.Probe) > 0 {
				a.printf("  probe    %s\n", strings.Join(x.Probe, " "))
			}
			a.printf("  granted  %s\n", grantedWords(g, x.Name))
		}
		return nil
	case "add":
		f := newFlags("runner tools add")
		var read, write, sockets, hosts, env, pass list
		f.Var(&read, "read", "a path the tool reads (repeatable)")
		f.Var(&write, "write", "a path the tool reads and writes (repeatable)")
		f.Var(&sockets, "socket", "a folder or file of Unix sockets (repeatable)")
		f.Var(&hosts, "host", "a network host (repeatable)")
		f.Var(&env, "env", "NAME=VALUE set for the run (repeatable)")
		f.Var(&pass, "pass-env", "a variable passed from the runner's environment (repeatable)")
		probe := f.String("probe", "", "a command that shows the tool works")
		about := f.String("about", "", "one line for you")
		note := f.String("note", "", "how the agent should use it")
		file := f.String("file", "", "read the tool from this JSON file")
		pos, err := f.parse(args[1:])
		if err != nil {
			return subHelp(a, err, helpRunnerTools)
		}
		var adds []runner.UserTool
		custom := len(read)+len(write)+len(sockets)+len(hosts)+len(env)+len(pass) > 0 || *probe != "" || *about != "" || *note != ""
		switch {
		case *file != "":
			b, err := os.ReadFile(*file)
			if err != nil {
				return err
			}
			var x runner.UserTool
			if err := json.Unmarshal(b, &x); err != nil {
				return fmt.Errorf("%s: %v", *file, err)
			}
			if len(pos) == 1 {
				x.Name = pos[0]
			}
			adds = append(adds, x)
		case custom:
			if len(pos) != 1 {
				return fmt.Errorf("kolo runner tools add NAME --read ...: one tool at a time")
			}
			adds = append(adds, runner.UserTool{Name: pos[0], About: *about, Note: *note, Read: read, Write: write, Sockets: sockets,
				Hosts: hosts, Env: env, PassEnv: pass, Probe: strings.Fields(*probe)})
		default:
			if len(pos) == 0 {
				return fmt.Errorf("kolo runner tools add NAME: name a tool from kolo runner tools catalog, or describe your own (kolo runner tools --help)")
			}
			for _, n := range pos {
				e, ok := runner.CatalogTool(n)
				if !ok {
					return fmt.Errorf("%s is not in the catalog for this computer (kolo runner tools catalog): describe it with --read, --write, --socket, --host or --env", n)
				}
				if !e.Installed(home) {
					a.printf("Note: %s doesn't look installed here; adding it anyway.\n", n)
				}
				adds = append(adds, e.UserTool)
			}
		}
		g, _ := runner.LoadGrants(runner.GrantsPath(dir))
		for _, x := range adds {
			_, existed := t.Get(x.Name)
			if err := t.Put(x, home); err != nil {
				return err
			}
			if x.Gateway == "tart" {
				from, err := runner.CopyVMHelpers(dir, home, os.Getenv("PATH"))
				if err != nil {
					return fmt.Errorf("tart: %v (install the tart-lease and tart-golden helpers first)", err)
				}
				for _, f := range from {
					a.printf("Copied %s for the VM gateway.\n", f)
				}
			}
			verb := "Added"
			if existed {
				verb = "Replaced"
			}
			a.printf("%s %s. Granted to %s.\n", verb, x.Name, grantedWords(g, x.Name))
		}
		if err := t.Save(path); err != nil {
			return err
		}
		var names []string
		for _, x := range adds {
			names = append(names, x.Name)
		}
		a.printf("Check one in the sandbox: kolo runner tools check %s\n", names[0])
		a.printf("Give them to agents: kolo runner grant NAME --all (or --agent HANDLE), one tool at a time.\n")
		return nil
	case "catalog":
		f := newFlags("runner tools catalog")
		asJSON := f.Bool("json", false, "print JSON")
		if _, err := f.parse(args[1:]); err != nil {
			return subHelp(a, err, helpRunnerTools)
		}
		cat := runner.Catalog()
		if *asJSON {
			b, _ := json.MarshalIndent(cat, "", "  ")
			a.printf("%s\n", b)
			return nil
		}
		for _, e := range cat {
			state := "not installed"
			if e.Installed(home) {
				state = "installed"
			}
			if _, ok := t.Get(e.Name); ok {
				state = "added"
			}
			a.printf("%-15s %-13s %s\n", e.Name, state, e.About)
		}
		a.printf("\nAdd: kolo runner tools add NAME [NAME ...]; then kolo runner grant NAME --all.\n")
		return nil
	case "remove":
		if len(args) != 2 {
			return fmt.Errorf("kolo runner tools remove NAME")
		}
		if !t.Remove(args[1]) {
			a.printf("No tool %s.\n", args[1])
			return nil
		}
		if err := t.Save(path); err != nil {
			return err
		}
		gp := runner.GrantsPath(dir)
		if g, err := runner.LoadGrants(gp); err == nil && g.Revoke(args[1], nil) {
			if err := g.Save(gp); err != nil {
				return err
			}
		}
		a.printf("Removed %s and its grants. Runs from now on don't get it.\n", args[1])
		return nil
	case "check":
		rest := args[1:]
		var argv []string
		for i, s := range rest {
			if s == "--" {
				argv, rest = rest[i+1:], rest[:i]
				break
			}
		}
		if len(rest) != 1 {
			return fmt.Errorf("kolo runner tools check NAME [-- COMMAND ARGS ...]")
		}
		r := &runner.Runner{Home: home, ToolsPath: path, Logf: func(string, ...any) {}}
		mech, err := confine.OuterSandbox(a.ctx)
		if err != nil {
			a.printf("The outer sandbox is unavailable (%v); runs would not be sandboxed either. Running without it.\n", err)
		} else {
			r.Outer = mech
		}
		res, err := r.CheckTool(a.ctx, rest[0], argv)
		if err != nil {
			return err
		}
		a.printf("$ %s   (in %s, with only %s opened)\n%s\n", res.Command, orWords([]string{res.Sandbox}, "no sandbox"), res.Tool, strings.TrimRight(res.Output, "\n"))
		if res.Passed {
			a.printf("ok: %s works in the sandbox.\n", res.Tool)
			return nil
		}
		if res.Problem != "" {
			return fmt.Errorf("%s: %s", res.Tool, res.Problem)
		}
		return fmt.Errorf("%s failed in the sandbox: look above for a refused path (Operation not permitted), socket or host, add it with kolo runner tools add %s ..., and check again", res.Tool, res.Tool)
	}
	return fmt.Errorf("kolo runner tools: list, catalog, add, remove or check (kolo runner tools --help)")
}

func grantedWords(g *runner.Grants, name string) string {
	if g == nil {
		return "no one yet"
	}
	var out []string
	for _, x := range g.Grants {
		if x.Capability == name {
			out = append(out, agentWords(x.Agents)+" in "+orWords(x.Rooms, "every room"))
		}
	}
	return orWords(out, "no one yet")
}

func strIf(ok bool, s string) string {
	if ok {
		return s
	}
	return ""
}
