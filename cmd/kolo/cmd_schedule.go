package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/daemon"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Klimax/schedjobs"
)

const helpSchedule = `usage: kolo schedule add <room> <@agent> --at HH:MM [--at HH:MM ...] [--days daily|weekdays|weekends|mon-fri|mon,wed,fri]
                         [--tz America/Los_Angeles] --name NAME (--prompt TEXT | --prompt-file FILE) [--paused]
       kolo schedule list [<#room>|<@agent>] [--json]
       kolo schedule show <id> [--json]
       kolo schedule history <id> [--days 7] [--limit 50] [--json]
       kolo schedule edit <id> [--at HH:MM ...] [--days D] [--tz TZ] [--name NAME] [--prompt TEXT | --prompt-file FILE]
       kolo schedule pause|resume|remove <id>
       kolo schedule run <id>
       kolo schedule sync [--dry-run]
       kolo schedule jobs [--json]
       kolo schedule fire <id>

Schedules (0126) run an agent in a room at set local times with a fixed
prompt: a daily report, a weekly digest. A scheduled run has no trigger
message: the prompt is the agent's request, from you, its owner. The
agent's reply is posted as its own message, labelled "scheduled · NAME",
and it may answer NO_REPLY when there is nothing to report. It runs with
the agent's current profile and counts against its runs per day.

The clock is on your runners. Every computer running kolo runner installs
each of your agents' schedules as a native OS job: a LaunchAgent on macOS
(~/Library/LaunchAgents/dev.kolonnade.kolo.schedule.<id>.plist, log in
~/Library/Logs/kolo/), a systemd user timer on Linux
(~/.config/systemd/user/kolo-schedule-<id>.timer). When a slot comes the
job runs kolo schedule fire, which asks Agora; the first runner to fire a
slot runs it and every other is told not to. So several runners make a
schedule redundant: one asleep or off doesn't miss the slot. A runner
fires only for agents it can run (the agent's runtime; an agent pinned to
a runner runs only there): pin an agent whose work needs one machine
(kolo agents update <agent> --runner NAME). Runners pick up added and
changed schedules from their heartbeat; kolo schedule sync does it now.

No catch-up: a slot no runner fired (every computer off) is listed as
missed in kolo schedule history, never run late. A Mac asleep at the slot
fires when it wakes; Agora refuses that fire when it comes more than a
few minutes late.

  add        <room> <@agent>: --at (repeatable, or 07:15,15:30), --days
             (default daily), --tz (default your browser's time zone in
             Agora, else UTC), --name, --prompt or --prompt-file (- for
             stdin). The agent must be in the room. --paused adds it paused.
  list       Your agents' schedules, with the next run and the last result.
  show       One schedule.
  history    Its slots over --days (default 7): success, no_reply, failed
             (with the error), error (the runner could not fire it), missed.
  edit       Change it; --at replaces all its times. The room can't change.
  pause, resume, remove
  run        Run it now, to try it (any of your runners may run it).
  sync       Install this computer's OS jobs now (what kolo runner does).
  jobs       The schedule jobs installed on this computer.
  fire       What the OS job runs: ask Agora whether this runner runs this
             slot. Needs the runner's key (--profile of kolo runner).

Ids: the first 8 characters of an id are enough.
`

type schedule struct {
	ID          string     `json:"id"`
	Agent       string     `json:"agent"`
	Room        string     `json:"room"`
	Name        string     `json:"name"`
	Prompt      string     `json:"prompt"`
	Times       []string   `json:"times"`
	Days        string     `json:"days"`
	TZ          string     `json:"tz"`
	Enabled     bool       `json:"enabled"`
	CreatedBy   string     `json:"created_by"`
	NextAt      *time.Time `json:"next_at"`
	LastFire    *fire      `json:"last_fire"`
	ActiveSince time.Time  `json:"active_since"`
}

type fire struct {
	SlotAt         time.Time  `json:"slot_at"`
	Status         string     `json:"status"`
	Error          string     `json:"error"`
	Runner         string     `json:"runner"`
	RunID          *string    `json:"run_id"`
	ReplyMessageID *string    `json:"reply_message_id"`
	StartedAt      *time.Time `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at"`
	CostUSD        *float64   `json:"cost_usd"`
}

func cmdSchedule(a *app, args []string) error {
	if len(args) == 0 {
		return usagef("which schedule command? (add, list, show, history, edit, pause, resume, remove, run, sync, jobs, fire)")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "add":
		return scheduleAdd(a, rest)
	case "list", "ls":
		return scheduleList(a, rest)
	case "show":
		return scheduleShow(a, rest)
	case "history":
		return scheduleHistory(a, rest)
	case "edit":
		return scheduleEdit(a, "edit", rest)
	case "pause", "resume":
		return scheduleEdit(a, sub, rest)
	case "remove", "rm", "delete":
		return scheduleRemove(a, rest)
	case "run":
		return scheduleRun(a, rest)
	case "sync":
		return scheduleSync(a, rest)
	case "jobs":
		return scheduleJobs(a, rest)
	case "fire":
		return scheduleFire(a, rest)
	case "-h", "--help", "help":
		return flag.ErrHelp
	}
	return usagef("unknown schedule command %q", sub)
}

func readPrompt(a *app, text, file string) (*string, error) {
	switch {
	case text != "" && file != "":
		return nil, usagef("give --prompt or --prompt-file, not both")
	case text != "":
		return &text, nil
	case file == "-":
		b, err := io.ReadAll(io.LimitReader(a.stdin, 64<<10))
		if err != nil {
			return nil, err
		}
		s := string(b)
		return &s, nil
	case file != "":
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		s := string(b)
		return &s, nil
	}
	return nil, nil
}

func scheduleAdd(a *app, args []string) error {
	f := newFlags("schedule add")
	var at list
	f.Var(&at, "at", "a local time HH:MM (repeatable, or comma-separated)")
	days := f.String("days", "", "daily (default), weekdays, weekends, mon-fri, mon,wed,fri")
	tz := f.String("tz", "", "IANA time zone (default: your time zone in Agora, else UTC)")
	name := f.String("name", "", "the schedule's name, shown on its runs' replies")
	prompt := f.String("prompt", "", "what the agent does each time")
	promptFile := f.String("prompt-file", "", "read the prompt from a file (- for stdin)")
	paused := f.Bool("paused", false, "add it paused")
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return usagef("usage: kolo schedule add <room> <@agent> --at HH:MM --name NAME --prompt TEXT")
	}
	if len(at) == 0 || *name == "" {
		return usagef("give --at and --name")
	}
	p, err := readPrompt(a, *prompt, *promptFile)
	if err != nil {
		return err
	}
	if p == nil {
		return usagef("give --prompt or --prompt-file")
	}
	in := map[string]any{"room": strings.TrimPrefix(pos[0], "#"), "name": *name, "prompt": *p, "times": []string(at)}
	if *days != "" {
		in["days"] = *days
	}
	if *tz != "" {
		in["tz"] = *tz
	}
	if *paused {
		in["enabled"] = false
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	var out struct {
		Schedule schedule `json:"schedule"`
	}
	raw, err := c.JSON(a.ctx, "POST", "/api/v1/agents/"+url.PathEscape(strings.TrimPrefix(pos[1], "@"))+"/schedules", in, &out)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	a.printf("added %s\n", scheduleLine(out.Schedule))
	a.printf("Your runners install it at their next heartbeat (about 30 s); try it now with: kolo schedule run %s\n", short(out.Schedule.ID))
	return nil
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// scheduleLine is one schedule on one line.
func scheduleLine(s schedule) string {
	state := "next " + when(s.NextAt)
	if !s.Enabled {
		state = "paused"
	}
	line := fmt.Sprintf("%s  %q  @%s in #%s  %s %s %s  %s", short(s.ID), s.Name, s.Agent, s.Room, strings.Join(s.Times, ","), s.Days, s.TZ, state)
	if s.LastFire != nil {
		line += "  last: " + fireSummary(*s.LastFire)
	}
	return line
}

func when(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.Local().Format("Mon 2 Jan 15:04")
}

func fireSummary(f fire) string {
	s := f.SlotAt.Local().Format("Mon 2 Jan 15:04") + " " + f.Status
	if f.Runner != "" {
		s += " (" + f.Runner + ")"
	}
	if f.Error != "" {
		s += ": " + oneLineTrunc(f.Error, 160)
	}
	return s
}

func oneLineTrunc(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n] + "…"
	}
	return s
}

func fetchSchedules(a *app, c *client.Client, q url.Values) ([]schedule, json.RawMessage, error) {
	var out struct {
		Schedules []schedule `json:"schedules"`
	}
	path := "/api/v1/schedules"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	raw, err := c.JSON(a.ctx, "GET", path, nil, &out)
	return out.Schedules, raw, err
}

func scheduleList(a *app, args []string) error {
	f := newFlags("schedule list")
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	q := url.Values{}
	for _, p := range pos {
		switch {
		case strings.HasPrefix(p, "@"):
			q.Set("agent", strings.TrimPrefix(p, "@"))
		default:
			q.Set("room", strings.TrimPrefix(p, "#"))
		}
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	xs, raw, err := fetchSchedules(a, c, q)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	if len(xs) == 0 {
		a.printf("no schedules (add one with kolo schedule add <room> <@agent> --at 07:15 --name NAME --prompt TEXT)\n")
		return nil
	}
	for _, s := range xs {
		a.printf("%s\n", scheduleLine(s))
	}
	return nil
}

// resolveSchedule turns an id or its first characters into the full id.
func resolveSchedule(a *app, c *client.Client, ref string) (string, error) {
	ref = strings.ToLower(strings.TrimSpace(ref))
	if len(ref) == 36 {
		return ref, nil
	}
	if len(ref) < 4 {
		return "", usagef("give at least the first 4 characters of the schedule's id")
	}
	xs, _, err := fetchSchedules(a, c, nil)
	if err != nil {
		return "", err
	}
	var hit []string
	for _, s := range xs {
		if strings.HasPrefix(s.ID, ref) {
			hit = append(hit, s.ID)
		}
	}
	switch len(hit) {
	case 0:
		return "", fmt.Errorf("no schedule of yours starts with %s (kolo schedule list)", ref)
	case 1:
		return hit[0], nil
	}
	return "", fmt.Errorf("%d schedules start with %s: give more of the id", len(hit), ref)
}

func oneSchedule(a *app, name string, args []string) (*client.Client, string, *bool, error) {
	f := newFlags("schedule " + name)
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return nil, "", nil, err
	}
	if len(pos) != 1 {
		return nil, "", nil, usagef("usage: kolo schedule %s <id>", name)
	}
	c, _, err := a.client(f)
	if err != nil {
		return nil, "", nil, err
	}
	id, err := resolveSchedule(a, c, pos[0])
	return c, id, asJSON, err
}

func scheduleShow(a *app, args []string) error {
	c, id, asJSON, err := oneSchedule(a, "show", args)
	if err != nil {
		return err
	}
	var out struct {
		Schedule schedule `json:"schedule"`
	}
	raw, err := c.JSON(a.ctx, "GET", "/api/v1/schedules/"+id, nil, &out)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	s := out.Schedule
	state := "active, next " + when(s.NextAt)
	if !s.Enabled {
		state = "paused"
	}
	a.printf("%s\n  id      %s\n  agent   @%s in #%s\n  when    %s %s (%s)\n  state   %s\n", s.Name, s.ID, s.Agent, s.Room, strings.Join(s.Times, ", "), s.Days, s.TZ, state)
	if s.LastFire != nil {
		a.printf("  last    %s\n", fireSummary(*s.LastFire))
	}
	if s.CreatedBy != "" {
		a.printf("  by      @%s\n", s.CreatedBy)
	}
	a.printf("  prompt\n")
	for _, l := range strings.Split(strings.TrimSpace(s.Prompt), "\n") {
		a.printf("    %s\n", l)
	}
	return nil
}

func scheduleHistory(a *app, args []string) error {
	f := newFlags("schedule history")
	asJSON := f.Bool("json", false, "print the JSON answer")
	days := f.Int("days", 7, "how many days back (max 90)")
	limit := f.Int("limit", 50, "most slots")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: kolo schedule history <id>")
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	id, err := resolveSchedule(a, c, pos[0])
	if err != nil {
		return err
	}
	var out struct {
		Schedule schedule `json:"schedule"`
		History  []fire   `json:"history"`
	}
	raw, err := c.JSON(a.ctx, "GET", fmt.Sprintf("/api/v1/schedules/%s/history?days=%d&limit=%d", id, *days, *limit), nil, &out)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	a.printf("%s (@%s in #%s), last %d days:\n", out.Schedule.Name, out.Schedule.Agent, out.Schedule.Room, *days)
	if len(out.History) == 0 {
		a.printf("  nothing yet\n")
	}
	for _, h := range out.History {
		line := "  " + fireSummary(h)
		if h.StartedAt != nil && h.FinishedAt != nil {
			line += fmt.Sprintf("  took %s", h.FinishedAt.Sub(*h.StartedAt).Round(time.Second))
		}
		if h.CostUSD != nil {
			line += fmt.Sprintf("  $%.4f", *h.CostUSD)
		}
		if h.RunID != nil {
			line += "  run " + short(*h.RunID)
		}
		a.printf("%s\n", line)
	}
	return nil
}

func scheduleEdit(a *app, sub string, args []string) error {
	f := newFlags("schedule " + sub)
	var at list
	var days, tz, name, prompt, promptFile *string
	if sub == "edit" {
		f.Var(&at, "at", "new local times HH:MM, replacing all of them (repeatable)")
		days = f.String("days", "", "daily, weekdays, weekends, mon-fri, mon,wed,fri")
		tz = f.String("tz", "", "IANA time zone")
		name = f.String("name", "", "a new name")
		prompt = f.String("prompt", "", "a new prompt")
		promptFile = f.String("prompt-file", "", "read the new prompt from a file (- for stdin)")
	}
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("usage: kolo schedule %s <id>", sub)
	}
	in := map[string]any{}
	switch sub {
	case "pause":
		in["enabled"] = false
	case "resume":
		in["enabled"] = true
	default:
		if len(at) > 0 {
			in["times"] = []string(at)
		}
		if *days != "" {
			in["days"] = *days
		}
		if *tz != "" {
			in["tz"] = *tz
		}
		if *name != "" {
			in["name"] = *name
		}
		p, err := readPrompt(a, *prompt, *promptFile)
		if err != nil {
			return err
		}
		if p != nil {
			in["prompt"] = *p
		}
		if len(in) == 0 {
			return usagef("nothing to change: give --at, --days, --tz, --name or --prompt")
		}
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	id, err := resolveSchedule(a, c, pos[0])
	if err != nil {
		return err
	}
	var out struct {
		Schedule schedule `json:"schedule"`
	}
	raw, err := c.JSON(a.ctx, "PATCH", "/api/v1/schedules/"+id, in, &out)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	verb := map[string]string{"edit": "changed", "pause": "paused", "resume": "resumed"}[sub]
	a.printf("%s %s\n", verb, scheduleLine(out.Schedule))
	return nil
}

func scheduleRemove(a *app, args []string) error {
	c, id, _, err := oneSchedule(a, "remove", args)
	if err != nil {
		return err
	}
	if _, err := c.JSON(a.ctx, "DELETE", "/api/v1/schedules/"+id, nil, nil); err != nil {
		return err
	}
	a.printf("removed schedule %s; your runners remove its job at their next heartbeat\n", short(id))
	return nil
}

func scheduleRun(a *app, args []string) error {
	c, id, asJSON, err := oneSchedule(a, "run", args)
	if err != nil {
		return err
	}
	var out struct {
		RunID string `json:"run_id"`
	}
	raw, err := c.JSON(a.ctx, "POST", "/api/v1/schedules/"+id+"/run", map[string]any{}, &out)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	a.printf("queued run %s; follow it with kolo schedule history %s\n", short(out.RunID), short(id))
	return nil
}

// --- this computer's jobs ---

// installer is this computer's schedule job installer, for the profile
// in use.
func (a *app) installer() (*schedjobs.Installer, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return scheduleInstaller(home, stableExe(), a.profile), nil
}

// scheduleIDRE: schedule ids are UUIDs; anything else never becomes a file
// name.
var scheduleIDRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// scheduleInstaller installs schedules (0126) as launchd or systemd jobs
// that run exe. The prefixes and paths are those of the jobs already on
// people's computers: with others, their schedules would fire twice. With
// no exe it can list and remove jobs but not install them.
func scheduleInstaller(home, exe, profile string) *schedjobs.Installer {
	in := &schedjobs.Installer{
		LabelPrefix: "dev.kolonnade.kolo.schedule.",
		UnitPrefix:  "kolo-schedule-",
		LogPrefix:   filepath.Join(home, "Library", "Logs", "kolo", "schedule-"),
		Notice:      "Written by kolo runner from Agora; edit the schedule with kolo schedule, not this file.",
		ValidID:     scheduleIDRE.MatchString,
		Home:        home,
	}
	if exe == "" {
		return in
	}
	in.Command = []string{exe}
	if profile != "" {
		in.Command = append(in.Command, "--profile", profile)
	}
	in.Path = daemon.ServicePath(home, filepath.Dir(exe))
	return in
}

// stableExe is the path the OS jobs run kolo by: the kolo on PATH when it
// is this binary (Homebrew's bin symlink survives upgrades; its Cellar
// path does not), else this binary. It is absolute, or "" when kolo can't
// tell where it is.
func stableExe() string {
	self, _ := os.Executable()
	selfReal, _ := filepath.EvalSymlinks(self)
	for _, cand := range []string{"kolo"} {
		p, err := exec.LookPath(cand)
		if err != nil {
			continue
		}
		if abs, err := filepath.Abs(p); err == nil {
			if real, err := filepath.EvalSymlinks(abs); err == nil && (real == selfReal || selfReal == "") {
				return abs
			}
		}
	}
	if !filepath.IsAbs(self) {
		return ""
	}
	return self
}

type runnerJobs struct {
	Schedules []runnerSchedule `json:"schedules"`
	Version   string           `json:"version"`
}

// runnerSchedule is one schedule as Agora hands it to the runner.
type runnerSchedule struct {
	ID    string   `json:"id"`
	Agent string   `json:"agent"`
	Room  string   `json:"room"`
	Name  string   `json:"name"`
	Times []string `json:"times"` // "HH:MM", local to TZ
	Days  string   `json:"days"`  // daily, weekdays, weekends, mon-fri, mon,wed,fri…
	TZ    string   `json:"tz"`
}

// job is the OS job that fires the schedule. Agora decides whether this
// runner runs the slot, and refuses a fire that lands off it.
func (s runnerSchedule) job() schedjobs.Job {
	return schedjobs.Job{
		ID:          s.ID,
		Name:        s.Name,
		Description: `Agora schedule "` + s.Name + `" (@` + s.Agent + ` in #` + s.Room + `)`,
		Args:        []string{"schedule", "fire", s.ID},
		Times:       s.Times,
		Days:        s.Days,
		TZ:          s.TZ,
	}
}

// syncJobs fetches the runner's schedules and installs them.
func syncJobs(ctx context.Context, c *client.Client, in *schedjobs.Installer) ([]schedjobs.Change, string, error) {
	if len(in.Command) == 0 {
		return nil, "", errors.New("can't tell where kolo is installed, so schedule jobs could not run it; put kolo's folder on the PATH")
	}
	var out runnerJobs
	if _, err := c.JSON(ctx, "GET", "/api/v1/runner/schedules", nil, &out); err != nil {
		return nil, "", err
	}
	var jobs []schedjobs.Job
	for _, s := range out.Schedules {
		jobs = append(jobs, s.job())
	}
	ch, err := in.Sync(ctx, jobs)
	return ch, out.Version, err
}

func scheduleSync(a *app, args []string) error {
	f := newFlags("schedule sync")
	dry := f.Bool("dry-run", false, "list what would be installed, change nothing")
	if _, err := f.parse(args); err != nil {
		return err
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	in, err := a.installer()
	if err != nil {
		return err
	}
	if *dry {
		var out runnerJobs
		if _, err := c.JSON(a.ctx, "GET", "/api/v1/runner/schedules", nil, &out); err != nil {
			return err
		}
		for _, j := range out.Schedules {
			a.printf("%s  %q @%s in #%s  %s %s %s\n", short(j.ID), j.Name, j.Agent, j.Room, strings.Join(j.Times, ","), j.Days, j.TZ)
		}
		a.printf("%d schedules (version %s); jobs go in %s\n", len(out.Schedules), out.Version, in.Dir())
		return nil
	}
	ch, _, err := syncJobs(a.ctx, c, in)
	if err != nil {
		return err
	}
	if len(ch) == 0 {
		a.printf("schedule jobs are up to date\n")
	}
	var failed error
	for _, x := range ch {
		if x.Err != nil {
			a.printf("%s %s %q: failed: %v\n", x.Action, short(x.ID), x.Name, x.Err)
			failed = errors.New("some schedule jobs could not be installed")
			continue
		}
		a.printf("%s %s %q\n", x.Action, short(x.ID), x.Name)
	}
	return failed
}

func scheduleJobs(a *app, args []string) error {
	f := newFlags("schedule jobs")
	asJSON := f.Bool("json", false, "print the jobs as JSON")
	if _, err := f.parse(args); err != nil {
		return err
	}
	in, err := a.installer()
	if err != nil {
		return err
	}
	ids, err := in.Installed()
	if err != nil {
		return err
	}
	if *asJSON {
		b, _ := json.Marshal(map[string]any{"dir": in.Dir(), "jobs": append([]string{}, ids...)})
		return a.printJSON(b)
	}
	if len(ids) == 0 {
		a.printf("no schedule jobs on this computer (%s)\n", in.Dir())
		return nil
	}
	for _, id := range ids {
		a.printf("%s\n", id)
	}
	a.printf("%d jobs in %s\n", len(ids), in.Dir())
	return nil
}

// --- firing ---

// failuresPath is where a fire that never reached Agora is kept, for the
// runner to report later.
func failuresPath() string {
	d, err := runner.DefaultDir()
	if err != nil {
		home, _ := os.UserHomeDir()
		d = filepath.Join(home, ".local", "share", "agora-runner")
	}
	return filepath.Join(d, "schedule-failures.jsonl")
}

type pendingFailure struct {
	ID    string    `json:"id"`
	At    time.Time `json:"at"`
	Error string    `json:"error"`
}

func scheduleFire(a *app, args []string) error {
	f := newFlags("schedule fire")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || len(pos[0]) != 36 {
		return usagef("usage: kolo schedule fire <id> (the full id; the OS job runs this)")
	}
	id := pos[0]
	at := time.Now()
	logf := func(format string, args ...any) {
		fmt.Fprintf(a.stderr, "%s schedule %s: %s\n", time.Now().Format(time.RFC3339), id, fmt.Sprintf(format, args...))
	}
	c, _, err := a.client(f)
	if err != nil {
		logf("can't fire: %v", err)
		keepFailure(id, at, "kolo could not load its key: "+err.Error())
		return err
	}
	var d struct {
		Run    bool   `json:"run"`
		RunID  string `json:"run_id"`
		Reason string `json:"reason"`
		Remove bool   `json:"remove"`
		Sync   bool   `json:"sync"`
	}
	// The network may still be coming up (a Mac just woke): try for about
	// a minute. A fire is safe to send again: a second one for the same
	// slot is told it already ran.
	ctx, cancel := context.WithTimeout(a.ctx, 90*time.Second)
	defer cancel()
	backoff := 2 * time.Second
	for {
		_, err = c.JSONHeader(ctx, "POST", "/api/v1/runner/schedules/"+id+"/fire", map[string]any{}, &d, client.Retryable(nil))
		if err == nil || client.IsStatus(err, 400) || client.IsStatus(err, 401) || client.IsStatus(err, 403) || client.IsStatus(err, 404) {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
			backoff = min(backoff*2, 20*time.Second)
			continue
		}
		break
	}
	if err != nil {
		logf("could not reach Agora: %v", err)
		keepFailure(id, at, "the runner could not reach Agora to fire it: "+err.Error())
		return err
	}
	switch {
	case d.Run:
		logf("this runner runs it (run %s)", d.RunID)
	default:
		logf("not running it here: %s", d.Reason)
	}
	if d.Remove || d.Sync {
		if in, err := a.installer(); err == nil {
			if d.Remove {
				if err := in.Remove(a.ctx, id); err != nil {
					logf("removing its job: %v", err)
				} else {
					logf("removed its job")
				}
			} else if _, _, err := syncJobs(a.ctx, c, in); err != nil {
				logf("syncing schedule jobs: %v", err)
			}
		}
	}
	return nil
}

// keepFailure saves a fire that failed before reaching Agora, for the
// runner to report (ReportPendingFailures).
func keepFailure(id string, at time.Time, msg string) {
	p := failuresPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	fh, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer fh.Close()
	b, _ := json.Marshal(pendingFailure{ID: id, At: at, Error: msg})
	fh.Write(append(b, '\n'))
}

// reportPendingFailures sends the fires that failed before reaching
// Agora, and forgets those Agora took (or refused as unknown).
func reportPendingFailures(ctx context.Context, c *client.Client) error {
	p := failuresPath()
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) || len(b) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	var keep []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var pf pendingFailure
		if json.Unmarshal([]byte(line), &pf) != nil || len(pf.ID) != 36 {
			continue
		}
		if time.Since(pf.At) > 7*24*time.Hour {
			continue
		}
		_, err := c.JSON(ctx, "POST", "/api/v1/runner/schedules/"+pf.ID+"/failed", map[string]any{"at": pf.At, "error": pf.Error}, nil)
		if err != nil && !client.IsStatus(err, 404) && !client.IsStatus(err, 400) {
			keep = append(keep, line)
		}
	}
	if len(keep) == 0 {
		return os.Remove(p)
	}
	return os.WriteFile(p, []byte(strings.Join(keep, "\n")+"\n"), 0o600)
}

// scheduleSyncer returns the runner's OnSchedules: when the version of
// the owner's schedules changes, or every 12 hours (a launchd calendar in
// another time zone moves when DST does), it installs the jobs again,
// and it reports fires that failed before reaching Agora. One sync at a
// time, never blocking the heartbeat.
func (a *app) scheduleSyncer(c *client.Client) func(string) {
	in, err := a.installer()
	if err != nil || !in.Supported() {
		return nil
	}
	var mu sync.Mutex
	busy, last, lastAt := false, "-", time.Time{}
	return func(version string) {
		mu.Lock()
		if busy || (version == last && time.Since(lastAt) < 12*time.Hour) {
			mu.Unlock()
			return
		}
		busy = true
		mu.Unlock()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			ok := true
			have, _ := in.Installed()
			if version != "" || len(have) > 0 {
				ch, _, err := syncJobs(ctx, c, in)
				if err != nil {
					log.Printf("schedules: %v", err)
					ok = false
				}
				for _, x := range ch {
					if x.Err != nil {
						log.Printf("schedule %s %q: %s failed: %v", short(x.ID), x.Name, x.Action, x.Err)
						ok = false
						continue
					}
					log.Printf("schedule %s %q: %s", short(x.ID), x.Name, x.Action)
				}
			}
			if err := reportPendingFailures(ctx, c); err != nil {
				log.Printf("schedules: reporting failed fires: %v", err)
			}
			mu.Lock()
			busy = false
			if ok {
				last, lastAt = version, time.Now()
			}
			mu.Unlock()
		}()
	}
}
