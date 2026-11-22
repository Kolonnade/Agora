package main

import (
	"net/url"
	"strings"
)

// kolo agents update <agent> --runner NAME|any (0067): pin an agent to one
// of its owner's runners, so only that computer runs it, or let any runner
// with its runtime run it again. Same as PATCH /api/v1/agents/<agent>
// {"runner"} and the MCP tool update_agent.

type agentUpdated struct {
	Agent struct {
		Handle  string `json:"handle"`
		Runtime string `json:"runtime"`
		Runner  struct {
			Online         bool   `json:"online"`
			Name           string `json:"name"`
			Pinned         bool   `json:"pinned"`
			MissingRuntime bool   `json:"missing_runtime"`
		} `json:"runner"`
	} `json:"agent"`
}

func cmdAgentUpdate(a *app, args []string) error {
	f := newFlags("agents update")
	runnerRef := f.String("runner", "", "the runner to pin the agent to (its name, hostname or key id), or any")
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: kolo agents update <agent> --runner NAME|any")
	}
	set := false
	f.Visit(func(fl *flagSetFlag) {
		if fl.Name == "runner" {
			set = true
		}
	})
	if !set {
		return usagef("kolo agents update: nothing to change; give --runner NAME (pin it to that runner) or --runner any")
	}
	ref := strings.TrimSpace(*runnerRef)
	if strings.EqualFold(ref, "any") {
		ref = ""
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	var out agentUpdated
	raw, err := c.JSON(a.ctx, "PATCH", "/api/v1/agents/"+url.PathEscape(strings.TrimLeft(pos[0], "@")), map[string]string{"runner": ref}, &out)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	ag := out.Agent
	if !ag.Runner.Pinned {
		a.printf("@%s runs on any of your runners with %s\n", ag.Handle, ag.Runtime)
		return nil
	}
	state := "offline: its runs wait for it"
	switch {
	case ag.Runner.MissingRuntime:
		state = "which doesn't report " + ag.Runtime + ": its runs wait until it does"
	case ag.Runner.Online:
		state = "online"
	}
	a.printf("@%s runs only on %s (%s)\n", ag.Handle, ag.Runner.Name, state)
	return nil
}
