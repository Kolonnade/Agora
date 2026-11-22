package main

import (
	"fmt"
	"net/url"
	"strings"
)

// Agent profiles (0037): `kolo agents profiles <agent>` lists an agent's
// profiles and `kolo agents use <agent> <profile>` switches the active one.
// (Not to be confused with kolo's own --profile, which picks a server and
// key from kolo's configuration.)

type agentProfiles struct {
	Agent struct {
		Handle        string `json:"handle"`
		ActiveProfile string `json:"active_profile"`
		Runtime       string `json:"runtime"`
		Model         string `json:"model"`
		Effort        string `json:"effort"`
		Profiles      []struct {
			Name      string `json:"name"`
			Runtime   string `json:"runtime"`
			Model     string `json:"model"`
			Effort    string `json:"effort"`
			Active    bool   `json:"active"`
			Available bool   `json:"available"`
		} `json:"profiles"`
	} `json:"agent"`
}

func cmdAgentProfiles(a *app, sub string, args []string) error {
	f := newFlags("agents " + sub)
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	want := 1
	if sub == "use" {
		want = 2
	}
	if len(pos) != want {
		if sub == "use" {
			return usagef("usage: kolo agents use <agent> <profile>")
		}
		return usagef("usage: kolo agents profiles <agent>")
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	path := "/api/v1/agents/" + url.PathEscape(strings.TrimLeft(pos[0], "@"))
	var out agentProfiles
	var raw []byte
	before := ""
	if sub == "use" {
		var cur agentProfiles
		if _, err := c.JSON(a.ctx, "GET", path, nil, &cur); err != nil {
			return err
		}
		before = cur.Agent.ActiveProfile
		raw, err = c.JSON(a.ctx, "PATCH", path, map[string]string{"active_profile": pos[1]}, &out)
	} else {
		raw, err = c.JSON(a.ctx, "GET", path, nil, &out)
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	ag := out.Agent
	if sub == "use" {
		if before == ag.ActiveProfile {
			a.printf("@%s already uses profile %s (%s)\n", ag.Handle, ag.ActiveProfile, settings(ag.Runtime, ag.Model, ag.Effort))
			return nil
		}
		a.printf("@%s: profile %s → %s (%s), from its next run\n", ag.Handle, before, ag.ActiveProfile, settings(ag.Runtime, ag.Model, ag.Effort))
		return nil
	}
	w := 0
	for _, p := range ag.Profiles {
		w = max(w, len(p.Name))
	}
	for _, p := range ag.Profiles {
		mark := " "
		if p.Active {
			mark = "*"
		}
		line := fmt.Sprintf("%s %-*s  %s", mark, w, p.Name, settings(p.Runtime, p.Model, p.Effort))
		if !p.Available {
			line += "  (unavailable: no runner of the owner's is online for " + p.Runtime + ")"
		}
		a.printf("%s\n", line)
	}
	return nil
}

// settings is "codex, model gpt-5.5, effort high".
func settings(runtime, model, effort string) string {
	if model == "" {
		model = "default"
	}
	if effort == "" {
		effort = "default"
	}
	return runtime + ", model " + model + ", effort " + effort
}
