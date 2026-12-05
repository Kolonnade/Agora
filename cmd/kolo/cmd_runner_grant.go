package main

import (
	"encoding/json"
	"strings"

	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

const helpRunnerGrant = `usage: kolo runner grant CAPABILITY --agent HANDLE [--agent HANDLE ...] [--room SLUG ...]
       kolo runner revoke CAPABILITY [--agent HANDLE ...]
       kolo runner grants [--json]

Capabilities (0140) open the outer sandbox for one local system, to the
agents you name, optionally only in some rooms. Each is a vetted rule set
in kolo, not a list of paths:

  tart   Tart VMs: clone the golden image, run, tart exec, stop and delete
         clones (UI tests in a VM). Opens ~/.tart (golden images stay read
         only), ~/.local/state/tart-lease and tart-golden, and reading ~/bin.
         A VM's own network is not limited by the agent's sandbox.

Grants are kept in grants.json in kolo's config folder, which agents'
sandboxes hide, and apply from each agent's next run: no reload needed.
Only you, on this computer, can grant one; a project or room cannot.
revoke without --agent takes the capability from everyone.`

func runnerGrant(a *app, args []string, revoke bool) error {
	name := "runner grant"
	if revoke {
		name = "runner revoke"
	}
	f := newFlags(name)
	var agents, rooms list
	f.Var(&agents, "agent", "an agent's handle (repeatable)")
	if !revoke {
		f.Var(&rooms, "room", "only in this room (slug, repeatable); default every room")
	}
	pos, err := f.parse(args)
	if err != nil {
		return subHelp(a, err, helpRunnerGrant)
	}
	if len(pos) != 1 {
		return usagef("kolo %s CAPABILITY: name one of %s", name, strings.Join(runner.CapabilityNames(), ", "))
	}
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	path := runner.GrantsPath(dir)
	g, err := runner.LoadGrants(path)
	if err != nil {
		return err
	}
	if revoke {
		if !g.Revoke(pos[0], agents) {
			a.printf("Nothing to revoke: %s was not granted to %s.\n", pos[0], orWords(agents, "anyone"))
			return nil
		}
	} else if err := g.Grant(pos[0], agents, rooms); err != nil {
		return usagef("%v", err)
	}
	if err := g.Save(path); err != nil {
		return err
	}
	if revoke {
		a.printf("Revoked %s from %s. Their next runs no longer have it.\n", pos[0], orWords(agents, "everyone"))
	} else {
		a.printf("Granted %s to %s in %s. It applies from their next run.\n", pos[0], strings.Join(agents, ", "), orWords(rooms, "every room"))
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
	if *asJSON {
		b, _ := json.MarshalIndent(g, "", "  ")
		a.printf("%s\n", b)
		return nil
	}
	if len(g.Grants) == 0 {
		a.printf("No capabilities granted. Have: %s (kolo runner grant --help).\n", strings.Join(runner.CapabilityNames(), ", "))
		return nil
	}
	for _, x := range g.Grants {
		a.printf("%s: %s, in %s\n  %s\n", x.Capability, strings.Join(x.Agents, ", "), orWords(x.Rooms, "every room"), runner.CapabilityAbout(x.Capability))
	}
	return nil
}

func orWords(xs []string, none string) string {
	if len(xs) == 0 {
		return none
	}
	return strings.Join(xs, ", ")
}
