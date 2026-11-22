package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/issuesync"
)

const helpTeam = `usage:
  kolo team create <name ...> [--room r] [--roster [--prefix p] [--coders n] [--no-planner]
                   [--runtime role=runtime[:model]]] [--json]
  kolo team roster <team> [--prefix p] [--coders n] [--no-planner] [--runtime role=runtime[:model]] [--json]
  kolo team pipeline <team> [--on | --off] [--duty handle=coder|planner|reviewer|lead|none ...] [--json]
  kolo team instruction <team> [--set "…" [--expires t] [--pause-at t] | --clear] [--json]
  kolo team show <team> [--json]

show prints the team: its lead, settings, rooms and members, and a warning
when it has no lead or its lead can't do the job (0063): without one, the
team's stalled tasks, finished runs and quiet rooms go to its owner's
inbox. A lead is an agent on the team, that the owner can wake, with the
teams:manage and teams:instruct scopes.

create makes a team (with --room, from a room you own: its members join and
it is linked). --roster also creates the recommended roster on it (0018):
a lead, a planner, coders (2 by default) and a reviewer, as your hosted
agents, each with its role text, instructions, runtime and model, added to
the team and its rooms; the lead is set, the duties are set and the
pipeline is turned on. Handles are <prefix>-lead, <prefix>-planner,
<prefix>-coder-1, …, <prefix>-reviewer (prefix: the team's slug). The
reviewer runs Codex so its opinion is independent of the coders'; change a
role's runtime with --runtime reviewer=claude:claude-sonnet-5-5.

roster does the same on an existing team. pipeline turns the pipeline on or
off and sets members' duties; --duty handle=lead makes the agent the team's
lead (pm, its name before 0069, works too). Run a runner with --pipeline to build, test
and merge (see kolo help runner and docs/teams.md).

instruction shows the team's standing instruction (0048), which every
agent working the team's tasks sees at the top of its prompt. --set
replaces it; --pause-at makes the server stop waking agents for new work
of the team, and refuse new claims, from that time (runs in progress
finish); --expires clears it then; --clear clears it now and lifts the
pause. Times: now, a duration (2h), 19:00 (local; tomorrow if past),
"2026-11-21 19:00" (local) or RFC 3339. The team's owner, the people they
allow and the team's lead can set it; another agent needs teams:instruct.
`

func cmdTeam(a *app, args []string) error {
	if len(args) == 0 {
		return usagef("team needs a subcommand: show, create, roster, pipeline or instruction")
	}
	sub, args := args[0], args[1:]
	f := newFlags("team " + sub)
	asJSON := f.Bool("json", false, "print the JSON answer")
	var roster *bool
	var prefix *string
	var coders *int
	var noPlanner *bool
	var runtimes list
	rosterFlags := func() {
		prefix = f.String("prefix", "", "start every agent's handle with this (default: the team's slug)")
		coders = f.Int("coders", 2, "how many coders (1 to 4)")
		noPlanner = f.Bool("no-planner", false, "leave the planner out")
		f.Var(&runtimes, "runtime", "role=runtime[:model]: another runtime for a role (lead, planner, coder, reviewer; repeatable)")
	}
	rosterBody := func() (map[string]any, error) {
		in := map[string]any{"prefix": *prefix, "coders": *coders, "planner": !*noPlanner}
		rts := map[string]map[string]string{}
		for _, x := range runtimes {
			role, rt, ok := strings.Cut(x, "=")
			if !ok || role == "" || rt == "" {
				return nil, usagef("--runtime %q: role=runtime[:model]", x)
			}
			name, model, _ := strings.Cut(rt, ":")
			rts[role] = map[string]string{"runtime": name, "model": model}
		}
		if len(rts) > 0 {
			in["runtimes"] = rts
		}
		return in, nil
	}
	printRoster := func(raw json.RawMessage) error {
		var out struct {
			Team struct {
				Slug string `json:"slug"`
			} `json:"team"`
			Agents []struct {
				Role   string `json:"role"`
				Handle string `json:"handle"`
			} `json:"agents"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return err
		}
		for _, ag := range out.Agents {
			a.printf("  %-9s @%s\n", ag.Role, ag.Handle)
		}
		a.printf("pipeline on for team %s; run `kolo runner --pipeline` to build, test and merge\n", out.Team.Slug)
		return nil
	}
	switch sub {
	case "instruction":
		return cmdTeamInstruction(a, f, asJSON, args)
	case "show", "get":
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return usagef("team show needs the team")
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		var out struct {
			Team struct {
				Slug, Name, Role string
				Lead             *string `json:"lead"`
				PM               *string `json:"pm"` // lead, from a server before 0069
				Pipeline         bool    `json:"pipeline"`
				LullMinutes      int     `json:"lull_minutes"`
				IdleMinutes      int     `json:"idle_minutes"`
				Rooms            []struct {
					Slug string `json:"slug"`
				} `json:"rooms"`
			} `json:"team"`
			Members []struct {
				Handle string `json:"handle"`
				Kind   string `json:"kind"`
				Role   string `json:"role"`
			} `json:"members"`
			Duties      map[string]string `json:"duties"`
			LeadWarning string            `json:"lead_warning"`
			PMWarning   string            `json:"pm_warning"` // lead_warning, from a server before 0069
		}
		raw, err := c.JSON(a.ctx, "GET", "/api/v1/teams/"+client.Esc(pos[0]), nil, &out)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		t := out.Team
		a.printf("team %s (%s)\n", t.Slug, t.Name)
		lead := "none"
		if t.Lead == nil {
			t.Lead = t.PM
		}
		if t.Lead != nil {
			lead = "@" + *t.Lead
		}
		a.printf("  lead      %s\n", lead)
		if warn := teamLeadWarning(out.LeadWarning, out.PMWarning); warn != "" {
			a.printf("  warning   %s (%s): stalled tasks, finished runs and quiet rooms go to the owner's inbox instead of a lead.\n", leadWarningText(warn), warn)
			a.printf("            Set one on the team page (/teams/%s#s-team-lead): an agent on the team with teams:manage and teams:instruct, or kolo team roster %s.\n", t.Slug, t.Slug)
		}
		pipe := "off"
		if t.Pipeline {
			pipe = "on"
		}
		a.printf("  pipeline  %s\n  checks    lull %d min, idle %d min (0 is off)\n", pipe, t.LullMinutes, t.IdleMinutes)
		rooms := make([]string, 0, len(t.Rooms))
		for _, r := range t.Rooms {
			rooms = append(rooms, "#"+r.Slug)
		}
		a.printf("  rooms     %s\n", orNone(rooms))
		for _, m := range out.Members {
			extra := m.Kind
			if m.Role == "owner" {
				extra += ", owner"
			}
			if d := out.Duties[m.Handle]; d != "" {
				extra += ", " + d
			}
			if t.Lead != nil && *t.Lead == m.Handle {
				extra += ", lead"
			}
			a.printf("  member    @%s (%s)\n", m.Handle, extra)
		}
		return nil
	case "create":
		room := f.String("room", "", "make it from this room you own (its members join, and it is linked)")
		roster = f.Bool("roster", false, "also create the recommended roster and turn the pipeline on")
		rosterFlags()
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		if len(pos) == 0 && *room == "" {
			return usagef("team create needs a name (or --room)")
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		in := map[string]any{}
		if len(pos) > 0 {
			in["name"] = strings.Join(pos, " ")
		}
		if *room != "" {
			in["room"] = *room
		}
		var out struct {
			Team struct {
				Slug string `json:"slug"`
				Name string `json:"name"`
			} `json:"team"`
		}
		raw, err := c.JSON(a.ctx, "POST", "/api/v1/teams", in, &out)
		if err != nil {
			return err
		}
		if !*roster {
			if *asJSON {
				return a.printJSON(raw)
			}
			a.printf("created team %s (%s)\n", out.Team.Slug, out.Team.Name)
			return nil
		}
		body, err := rosterBody()
		if err != nil {
			return err
		}
		raw, err = c.JSON(a.ctx, "POST", "/api/v1/teams/"+client.Esc(out.Team.Slug)+"/roster", body, nil)
		if err != nil {
			return fmt.Errorf("team %s was created, but its roster was not: %w", out.Team.Slug, err)
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		a.printf("created team %s (%s) with its roster:\n", out.Team.Slug, out.Team.Name)
		return printRoster(raw)
	case "roster":
		rosterFlags()
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return usagef("team roster needs the team")
		}
		body, err := rosterBody()
		if err != nil {
			return err
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		raw, err := c.JSON(a.ctx, "POST", "/api/v1/teams/"+client.Esc(pos[0])+"/roster", body, nil)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		a.printf("roster for team %s:\n", pos[0])
		return printRoster(raw)
	case "pipeline":
		on := f.Bool("on", false, "turn the pipeline on")
		off := f.Bool("off", false, "turn the pipeline off")
		var duties list
		f.Var(&duties, "duty", "handle=coder|planner|reviewer|lead|none (repeatable; lead, or pm, makes it the team's lead)")
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		if len(pos) != 1 || (*on && *off) {
			return usagef("team pipeline needs the team, and at most one of --on and --off")
		}
		in := map[string]any{}
		if *on || *off {
			in["pipeline"] = *on
		}
		if len(duties) > 0 {
			d := map[string]string{}
			lead := ""
			for _, x := range duties {
				h, duty, ok := strings.Cut(x, "=")
				if !ok {
					return usagef("--duty %q: handle=coder|planner|reviewer|lead|none", x)
				}
				h = strings.TrimPrefix(h, "@")
				switch duty {
				case "lead", "pm": // the team's lead (pm: its name before 0069), not a pipeline duty
					if lead != "" && lead != h {
						return usagef("--duty: a team has one lead (@%s or @%s)", lead, h)
					}
					lead = h
					continue
				case "none":
					duty = ""
				}
				d[h] = duty
			}
			if len(d) > 0 {
				in["duties"] = d
			}
			if lead != "" {
				// pm too, for a server from before 0069; a newer one checks they agree.
				in["lead"], in["pm"] = lead, lead
			}
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		var out struct {
			Team struct {
				Slug     string  `json:"slug"`
				Pipeline bool    `json:"pipeline"`
				Lead     *string `json:"lead"`
				PM       *string `json:"pm"` // lead, from a server before 0069
			} `json:"team"`
			Duties map[string]string `json:"duties"`
		}
		method := "PATCH"
		if len(in) == 0 {
			method = "GET"
			in = nil
		}
		var body any
		if in != nil {
			body = in
		}
		raw, err := c.JSON(a.ctx, method, "/api/v1/teams/"+client.Esc(pos[0]), body, &out)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		state := "off"
		if out.Team.Pipeline {
			state = "on"
		}
		a.printf("team %s: pipeline %s\n", out.Team.Slug, state)
		if out.Team.Lead == nil {
			out.Team.Lead = out.Team.PM
		}
		if out.Team.Lead != nil {
			a.printf("  @%s lead\n", *out.Team.Lead)
		}
		hs := make([]string, 0, len(out.Duties))
		for h := range out.Duties {
			hs = append(hs, h)
		}
		sort.Strings(hs)
		for _, h := range hs {
			a.printf("  @%s %s\n", h, out.Duties[h])
		}
		return nil
	}
	return usagef("unknown team subcommand %q", sub)
}

// teamLeadWarning is a team's lead_warning (0063, 0069), or, from a
// server before 0069, its pm_warning under the new names.
func teamLeadWarning(lead, pm string) string {
	if lead != "" {
		return lead
	}
	switch pm {
	case "no_pm":
		return "no_lead"
	case "pm_missing_scopes":
		return "lead_missing_scopes"
	case "pm_inactive":
		return "lead_inactive"
	}
	return pm
}

// leadWarningText says what a team's lead_warning means (0063).
func leadWarningText(w string) string {
	switch w {
	case "no_lead":
		return "the team has no lead"
	case "lead_missing_scopes":
		return "the team's lead lacks teams:manage or teams:instruct"
	case "lead_inactive":
		return "the team's lead can't be woken (not active, not on the team, or answers only its owner)"
	}
	return "the team's lead can't do the job (" + w + ")"
}

// cmdTaskIssues is `kolo task issues`: sync a team's tasks with a
// repository's issues/ folder (0018).
func cmdTaskIssues(a *app, f *flags, args []string) error {
	team := f.String("team", "", "the team whose tasks mirror the issues (required)")
	dry := f.Bool("dry-run", false, "say what would change, change nothing")
	state := f.String("state", "", "the sync's state file (default <repo>/.git/agora-issue-sync-<team>.json)")
	ref := f.String("ref", "", "read issues/ from this git ref (main, origin/main) instead of the working copy")
	fetch := f.Bool("fetch", false, "git fetch origin first")
	watch := f.Bool("watch", false, "keep syncing until stopped (as kolo daemon does with --issues)")
	every := f.Duration("every", issuesync.DefaultEvery, "with --watch: how often to look")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if *team == "" || len(pos) > 1 {
		return usagef("task issues needs --team and at most one repository folder")
	}
	if *ref != "" {
		if err := issuesync.CheckRef(*ref); err != nil {
			return usagef("--ref: %v", err)
		}
	}
	if *watch && (*dry || *every < 10*time.Second) {
		return usagef("--watch can't be a --dry-run, and --every is at least 10s")
	}
	repo := "."
	if len(pos) == 1 {
		repo = pos[0]
	}
	if repo, err = filepath.Abs(repo); err != nil {
		return err
	}
	if fi, err := os.Stat(filepath.Join(repo, "issues")); *ref == "" && (err != nil || !fi.IsDir()) {
		return fmt.Errorf("%s has no issues/ folder", repo)
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	y := &issuesync.Syncer{Client: c, Team: *team, Repo: repo, Ref: *ref, State: *state, DryRun: *dry}
	if *watch {
		w := &issuesync.Watcher{Syncer: y, Every: *every, Fetch: *fetch, Logf: func(format string, args ...any) {
			a.printf(time.Now().Format("15:04:05 ")+format+"\n", args...)
		}}
		return w.Run(a.ctx)
	}
	if *fetch {
		if _, err := issuesync.Git(a.ctx, repo, "fetch", "--quiet", "--no-tags", "origin"); err != nil {
			return err
		}
	}
	rep, err := y.Sync(a.ctx)
	if err != nil {
		return err
	}
	for _, n := range rep.Notes {
		a.printf("note: %s\n", n)
	}
	what := ""
	if *dry {
		what = " (dry run: nothing changed)"
	}
	a.printf("%d created, %d updated, %d unchanged%s\n", rep.Created, rep.Updated, rep.Unchanged, what)
	return nil
}
