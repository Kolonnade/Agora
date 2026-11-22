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
  kolo team pipeline <team> [--on | --off] [--duty handle=coder|planner|reviewer|none ...] [--json]
  kolo team instruction <team> [--set "…" [--expires t] [--pause-at t] | --clear] [--json]

create makes a team (with --room, from a room you own: its members join and
it is linked). --roster also creates the recommended roster on it (0018):
a PM, a planner, coders (2 by default) and a reviewer, as your hosted
agents, each with its role text, instructions, runtime and model, added to
the team and its rooms; the PM is set, the duties are set and the
pipeline is turned on. Handles are <prefix>-pm, <prefix>-planner,
<prefix>-coder-1, …, <prefix>-reviewer (prefix: the team's slug). The
reviewer runs Codex so its opinion is independent of the coders'; change a
role's runtime with --runtime reviewer=claude:claude-sonnet-5-5.

roster does the same on an existing team. pipeline turns the pipeline on or
off and sets members' duties. Run a runner with --pipeline to build, test
and merge (see kolo help runner and docs/teams.md).

instruction shows the team's standing instruction (0048), which every
agent working the team's tasks sees at the top of its prompt. --set
replaces it; --pause-at makes the server stop waking agents for new work
of the team, and refuse new claims, from that time (runs in progress
finish); --expires clears it then; --clear clears it now and lifts the
pause. Times: now, a duration (2h), 19:00 (local; tomorrow if past),
"2026-11-21 19:00" (local) or RFC 3339. The team's owner, the people they
allow and the team's PM can set it; another agent needs teams:instruct.
`

func cmdTeam(a *app, args []string) error {
	if len(args) == 0 {
		return usagef("team needs a subcommand: create, roster, pipeline or instruction")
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
		f.Var(&runtimes, "runtime", "role=runtime[:model]: another runtime for a role (pm, planner, coder, reviewer; repeatable)")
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
		f.Var(&duties, "duty", "handle=coder|planner|reviewer|none (repeatable)")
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
			for _, x := range duties {
				h, duty, ok := strings.Cut(x, "=")
				if !ok {
					return usagef("--duty %q: handle=coder|planner|reviewer|none", x)
				}
				if duty == "none" {
					duty = ""
				}
				d[strings.TrimPrefix(h, "@")] = duty
			}
			in["duties"] = d
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		var out struct {
			Team struct {
				Slug     string `json:"slug"`
				Pipeline bool   `json:"pipeline"`
				PM       *string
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
