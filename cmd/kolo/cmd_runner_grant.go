package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

const helpRunnerGrant = `usage: kolo runner grant CAPABILITY (--agent HANDLE [--agent HANDLE ...] | --all) [--room SLUG ...]
       kolo runner revoke CAPABILITY [--agent HANDLE ...]
       kolo runner grants [--json]

Capabilities (0140) open the outer sandbox for one local system, to the
agents you name (--all: every agent this runner serves), optionally only
in some rooms. kolo has one built in, and you can define your own tools
(kolo runner tools --help):

  tart   Tart VMs through kolo's VM gateway. ~/.tart stays closed: the
         agent gets tart, tart-lease and tart-golden commands that the
         runner carries out. It must wait its turn in the tart-lease queue
         (one lease per run, 30 minutes at most), may clone only the golden
         image, one clone at a time, and may run, exec, stop and delete
         only its own clone, headless, with read-only shared folders. Its
         VMs are deleted and its lease released when the run ends. Granting
         copies your tart-lease and tart-golden into kolo's config folder;
         grant again after you change them. A VM's own network is not
         limited by the agent's sandbox.

Grants are kept in grants.json in kolo's config folder, which agents'
sandboxes hide, and apply from each agent's next run: no reload needed.
Only you, on this computer, can grant one; a project or room cannot.
revoke without --agent takes the capability from everyone.

Your own tools. Any tool you describe with kolo runner tools add (the
folders, sockets, hosts and environment it needs) is granted the same
way: kolo runner grant docker --all.`

func runnerGrant(a *app, args []string, revoke bool) error {
	name := "runner grant"
	if revoke {
		name = "runner revoke"
	}
	f := newFlags(name)
	var agents, rooms list
	f.Var(&agents, "agent", "an agent's handle (repeatable)")
	var all *bool
	if !revoke {
		all = f.Bool("all", false, "every agent this runner serves")
		f.Var(&rooms, "room", "only in this room (slug, repeatable); default every room")
	}
	pos, err := f.parse(args)
	if err != nil {
		return subHelp(a, err, helpRunnerGrant)
	}
	if len(pos) != 1 {
		return usagef("kolo %s CAPABILITY: name one of %s", name, strings.Join(runner.CapabilityNames(), ", "))
	}
	if all != nil && *all {
		if len(agents) > 0 {
			return usagef("kolo runner grant: --all or --agent, not both")
		}
		agents = list{runner.AllAgents}
	}
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	path := runner.GrantsPath(dir)
	tools, err := runner.LoadUserTools(runner.UserToolsPath(dir))
	if err != nil {
		return err
	}
	var toolNames []string
	for _, t := range tools.Tools {
		toolNames = append(toolNames, t.Name)
	}
	g, err := runner.LoadGrants(path)
	if err != nil {
		return err
	}
	if revoke {
		if !g.Revoke(pos[0], agents) {
			a.printf("Nothing to revoke: %s was not granted to %s.\n", pos[0], orWords(agents, "anyone"))
			return nil
		}
	} else if err := g.Grant(pos[0], agents, rooms, toolNames...); err != nil {
		return usagef("%v", err)
	}
	if !revoke && pos[0] == "tart" {
		home, _ := os.UserHomeDir()
		from, err := runner.CopyVMHelpers(dir, home, os.Getenv("PATH"))
		if err != nil {
			return fmt.Errorf("tart: %v (install the tart-lease and tart-golden helpers first)", err)
		}
		for _, f := range from {
			a.printf("Copied %s for the VM gateway.\n", f)
		}
	}
	if err := g.Save(path); err != nil {
		return err
	}
	if revoke {
		a.printf("Revoked %s from %s. Their next runs no longer have it.\n", pos[0], orWords(agents, "everyone"))
	} else {
		a.printf("Granted %s to %s in %s. It applies from their next run.\n", pos[0], agentWords(agents), orWords(rooms, "every room"))
	}
	return nil
}

func runnerGrants(a *app, args []string) error {
	f := newFlags("runner grants")
	asJSON := f.Bool("json", false, "print JSON")
	if _, err := f.parse(args); err != nil {
		return subHelp(a, err, helpRunnerGrant)
	}
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	g, err := runner.LoadGrants(runner.GrantsPath(dir))
	if err != nil {
		return err
	}
	tools, err := runner.LoadUserTools(runner.UserToolsPath(dir))
	if err != nil {
		return err
	}
	if *asJSON {
		b, _ := json.MarshalIndent(g, "", "  ")
		a.printf("%s\n", b)
		return nil
	}
	if len(g.Grants) == 0 {
		have := runner.CapabilityNames()
		for _, t := range tools.Tools {
			have = append(have, t.Name)
		}
		a.printf("No capabilities granted. Have: %s (kolo runner grant --help).\n", strings.Join(have, ", "))
		return nil
	}
	for _, x := range g.Grants {
		a.printf("%s: %s, in %s\n  %s\n", x.Capability, agentWords(x.Agents), orWords(x.Rooms, "every room"), firstNonEmpty(runner.CapabilityAbout(x.Capability), toolAbout(tools, x.Capability)))
	}
	return nil
}

func orWords(xs []string, none string) string {
	if len(xs) == 0 {
		return none
	}
	return strings.Join(xs, ", ")
}

func agentWords(agents []string) string {
	if len(agents) == 1 && agents[0] == runner.AllAgents {
		return "every agent"
	}
	return strings.Join(agents, ", ")
}

func toolAbout(t *runner.UserTools, name string) string {
	if x, ok := t.Get(name); ok {
		return firstNonEmpty(x.About, "your own tool (kolo runner tools list)")
	}
	return "not defined: kolo runner tools add " + name
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
