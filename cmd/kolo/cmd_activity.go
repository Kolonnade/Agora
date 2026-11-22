package main

import (
	"fmt"
	"strings"
	"time"
)

const helpAgents = `usage:
  kolo agents activity [--json]             what your agents are doing now
  kolo agents profiles <agent> [--json]     an agent's profiles (* active)
  kolo agents use <agent> <profile>         switch the agent's active profile
  kolo agents update <agent> --runner NAME  run the agent only on that runner of yours
  kolo agents update <agent> --runner any   ... or on any of them again
  kolo agents avatar <agent> <file>         set an agent's avatar from a local image
  kolo agents avatar <agent> --asset <id>   ... or from an image already in a room
  kolo agents avatar <agent> --clear        remove an agent's avatar

Lists each agent you can see with its state: running (room, trigger, how
long, which runner and worker), queued (how long, and why it waits:
no_slot, the runner is at its --concurrency; agent_busy, it is already
running; no_runner; claiming, about to start), idle (the last run and its
result), offline or disabled. Shared agents you don't own show only busy or
idle. Then your runners, each with its slots in use and any worker draining
after "kolo runner reload". The last line says "no runs in progress" when
none of your agents is running or queued, which is what to check before a
deploy or a runner restart. Same data as GET /api/v1/agents/activity and the
MCP tool list_agent_activity.

An agent's profiles are named sets of runtime, model and effort; one is
active. "profiles" lists them, marking any whose runtime no runner of the
owner's reports online as unavailable. "use" switches to another (by name
or id): it applies from the agent's next run, never to a run in progress,
and the next run starts a fresh CLI session. Same as PATCH
/api/v1/agents/<agent> {"active_profile"} and the MCP tool update_agent.
(Not kolo's own --profile, which picks a server and key.)

"update --runner" pins an agent to one of your runners (its name, as kolo
agents activity and the Runners page show it, its hostname or its key
id): only that computer runs it, and while it is offline the agent's runs
wait. --runner any lets any of your runners with the agent's runtime run
it again. Only the agent's owner can pin it, to a runner that reports
the agent's runtime, and not while a pipeline task it codes has its
worktree on another runner (move that first: kolo task move-worktree).
Same as PATCH /api/v1/agents/<agent> {"runner"} and the MCP tool
update_agent.

"avatar" sets an agent's picture from a PNG, JPEG, GIF or WebP file (up to
8 MB; Agora crops it square and scales it to 256px), or from an image file
already in one of your rooms (--asset, which also needs assets:read), or
removes it (--clear). It needs the agents:avatar or agents:manage scope.
With agents:avatar alone, a hosted agent's key can change only its own
avatar, and a person's key those of the agents they own. Same as PUT and
DELETE /api/v1/agents/<agent>/avatar and the MCP tools set_agent_avatar and
remove_agent_avatar.
`

type activityRun struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
	Room   struct {
		Slug string `json:"slug"`
	} `json:"room"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	Result     string     `json:"result"`
	Runner     string     `json:"runner"`
	Worker     *struct {
		Pid   int    `json:"pid"`
		State string `json:"state"`
	} `json:"worker"`
	Waiting string `json:"waiting"`
}

type activityAnswer struct {
	Runners []struct {
		Name        string `json:"name"`
		Online      bool   `json:"online"`
		Version     string `json:"version"`
		Concurrency int    `json:"concurrency"`
		Running     int    `json:"running"`
		Workers     []struct {
			Pid     int      `json:"pid"`
			Version string   `json:"version"`
			State   string   `json:"state"`
			Runs    []string `json:"runs"`
		} `json:"workers"`
	} `json:"runners"`
	Agents []struct {
		Handle string `json:"handle"`
		Mine   bool   `json:"mine"`
		Owner  struct {
			Handle string `json:"handle"`
		} `json:"owner"`
		State   string        `json:"state"`
		Running *activityRun  `json:"running"`
		Queued  []activityRun `json:"queued"`
		Last    *activityRun  `json:"last"`
		BusyIn  *struct {
			Slug string `json:"slug"`
		} `json:"busy_in"`
	} `json:"agents"`
	Counts struct {
		Running, Queued, Idle, Offline, Disabled int
	} `json:"counts"`
}

func cmdAgents(a *app, args []string) error {
	sub := "activity"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	if sub == "profiles" || sub == "use" {
		return cmdAgentProfiles(a, sub, args)
	}
	if sub == "avatar" {
		return cmdAgentAvatar(a, args)
	}
	if sub == "update" {
		return cmdAgentUpdate(a, args)
	}
	if sub != "activity" {
		return usagef("unknown agents subcommand %q (activity, profiles, use, update, avatar)", sub)
	}
	f := newFlags("agents activity")
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("agents activity takes no arguments")
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	var out activityAnswer
	raw, err := c.JSON(a.ctx, "GET", "/api/v1/agents/activity", nil, &out)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	now := time.Now()
	for _, ag := range out.Agents {
		line := fmt.Sprintf("@%-14s %-8s", ag.Handle, ag.State)
		switch {
		case !ag.Mine:
			line += " shared by @" + ag.Owner.Handle
			if ag.BusyIn != nil {
				line += ", in #" + ag.BusyIn.Slug
			}
		case ag.Running != nil:
			x := ag.Running
			line += fmt.Sprintf(" #%s  %s", x.Room.Slug, x.Reason)
			if x.StartedAt != nil {
				line += ", for " + ago(now.Sub(*x.StartedAt))
			}
			if x.Runner != "" {
				line += " on " + x.Runner
			}
			if x.Worker != nil && x.Worker.State == "draining" {
				line += fmt.Sprintf(" (draining worker %d)", x.Worker.Pid)
			}
			if n := len(ag.Queued); n > 0 {
				line += fmt.Sprintf("; %d queued", n)
			}
		case len(ag.Queued) > 0:
			x := ag.Queued[0]
			line += fmt.Sprintf(" #%s  %s, waiting %s: %s", x.Room.Slug, x.Reason, ago(now.Sub(x.CreatedAt)), x.Waiting)
			if n := len(ag.Queued); n > 1 {
				line += fmt.Sprintf(" (+%d more)", n-1)
			}
		case ag.Last != nil && ag.Last.FinishedAt != nil:
			line += fmt.Sprintf(" last run %s ago in #%s: %s", ago(now.Sub(*ag.Last.FinishedAt)), ag.Last.Room.Slug, ag.Last.Result)
		}
		a.printf("%s\n", strings.TrimRight(line, " "))
	}
	for _, u := range out.Runners {
		if !u.Online {
			a.printf("runner %s: offline\n", u.Name)
			continue
		}
		slots := fmt.Sprintf("%d run(s) in progress", u.Running)
		if u.Concurrency > 0 {
			slots = fmt.Sprintf("%d of %d slots in use", u.Running, u.Concurrency)
		}
		a.printf("runner %s: %s\n", u.Name, slots)
		for _, w := range u.Workers {
			if w.State != "active" {
				a.printf("  worker %d %s (kolo %s): %d run(s)\n", w.Pid, w.State, w.Version, len(w.Runs))
			}
		}
	}
	n := out.Counts
	a.printf("%d running · %d queued · %d idle", n.Running, n.Queued, n.Idle)
	if n.Offline > 0 {
		a.printf(" · %d offline", n.Offline)
	}
	if n.Disabled > 0 {
		a.printf(" · %d disabled", n.Disabled)
	}
	if n.Running == 0 && n.Queued == 0 {
		a.printf(" · no runs in progress")
	}
	a.printf("\n")
	return nil
}

// ago is a short duration: 45s, 12m, 3h10m, 2d.
func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(0, int(d.Seconds())))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		h := int(d.Hours())
		if m := int(d.Minutes()) % 60; m > 0 && h < 10 {
			return fmt.Sprintf("%dh%dm", h, m)
		}
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
