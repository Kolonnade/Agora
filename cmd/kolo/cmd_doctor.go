package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/gitstatus"
	"github.com/Kolonnade/Agora/internal/kolo/belfry"
	"github.com/Kolonnade/Agora/internal/kolo/channel"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/daemon"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/detect"
	agentrt "github.com/Kolonnade/Karyatid/runtime"
	"github.com/Kolonnade/Klimax/update"
)

const helpDoctor = `usage: kolo doctor [--profile name] [--json] [checkout ...]

doctor checks this computer's kolo setup and says, for each problem, what
is wrong and the exact command that fixes it. It is read-only: it changes
nothing, runs nothing but read-only queries (GET requests, launchctl print,
systemctl is-active, ps), and never prints a key.

It checks:
  - each profile (or the one --profile names): URL and key set, the server
    reachable, the key valid, its scopes and what they allow or not (a
    runner key has only agents:run, so kolo agents activity and kolo task
    issues need a personal profile);
  - this kolo's build against the server's, and other kolo binaries on
    PATH or in the runner and daemon services;
  - the runner and daemon services (launchd on macOS, systemd on Linux):
    installed, loaded, running, and which kolo they run;
  - the running runner: its workers, whether its saved settings are
    applied (kolo runner reload), whether it was started from inside a
    Claude Code (or Codex, OpenCode) session, whose session variables it
    would carry (0059), and the CLIs (claude, codex, opencode) on PATH;
  - each repository linked to your rooms that has a checkout here, and each
    checkout given: .agora/config.json present and valid, a verify script,
    and its approval (kolo broker list: approved, changed or missing); and
    whether a linked repository's checkout is on its default branch, clean
    and without stashes (agents work in worktrees and leave it alone, 0116);
  - .agora/actions.json there and in the current folder: whether you
    approved it as it is (kolo session allow), as sessions offer its
    actions only then;
  - the pipeline: your teams with it on, their coder and reviewer duties,
    and which of your runners take pipeline jobs (each task stays on the
    runner that holds its worktree, 0055);
  - your teams with no lead, or a lead that can't do the job (0063): their
    stalled tasks, finished runs and quiet rooms go to your inbox;
  - your full-access agents (0107): one that other agents or people can
    wake, or that runs on a model below Opus level, with the fix Agora
    offers; a warning you dismissed is shown as dismissed until its date;
  - the Agora skill, if kolo skill install put it here: current or not;
  - kolo mcp registered with Claude Code, Codex or OpenCode (read from
    their config files), and whether its profile can read rooms (kolo
    mcp setup fixes both).

Each finding is ok, warn or fail, with one line saying why and the fix.
Fixes marked "ask the owner first" widen what agents may do on this
computer (kolo broker allow, kolo session allow, flags that loosen the sandbox or take
pipeline jobs): an agent must not run them without the owner's go-ahead.
--json prints {findings: [{check, subject, status, message, fix,
needs_approval}], summary: {ok, warn, fail}}. Exit status: 0 when every
finding is ok or warn, 1 when one fails.
`

// finding is one result of kolo doctor.
type finding struct {
	Check   string `json:"check"`
	Subject string `json:"subject,omitempty"`
	Status  string `json:"status"` // ok, warn or fail
	Message string `json:"message"`
	Fix     string `json:"fix,omitempty"`
	// NeedsApproval: the fix widens what agents may do; ask the owner.
	NeedsApproval bool `json:"needs_approval,omitempty"`
}

const (
	statusOK   = "ok"
	statusWarn = "warn"
	statusFail = "fail"
)

// service is a kolo launchd job or systemd unit as doctor sees it.
type service struct {
	Name      string `json:"name"`
	File      string `json:"file"`
	Installed bool   `json:"installed"`
	Loaded    bool   `json:"loaded"`
	Running   bool   `json:"running"`
	Exe       string `json:"exe"`
	// SessionEnv are interactive agent session variables (Claude Code's
	// messaging socket and session ids) the service definition sets.
	SessionEnv []string `json:"session_env,omitempty"`
	// Profile is the --profile it runs kolo with ("" for the default).
	Profile string `json:"profile,omitempty"`
}

// doctorDeps is what doctor reads from the machine; tests replace it.
type doctorDeps struct {
	version func(bin string) (string, error) // a CLI's version
	// sandbox tries the agents' sandbox and says how to get it working.
	sandbox  func(ctx context.Context) (fix string, err error)
	exe      func() (string, error)
	pathEnv  func() string
	lookPath func(string) (string, error)
	services func(home string) []service
	parents  func() ([]runner.ParentStatus, error)
	// sessionEnv lists the session variables in a process's environment.
	sessionEnv func(pid int) ([]string, error)
	check      func(ctx context.Context, src *update.Source) (*update.Status, error)
	home       func() (string, error)
	// belfry finds this Mac's Belfry (socket "" for the usual places).
	belfry func(ctx context.Context, socket string) error
	// pgTrust: the local PostgreSQL is a way out of the sandbox.
	pgTrust func() bool
	timeout time.Duration
}

var doctorEnv = doctorDeps{
	pgTrust: func() bool {
		return runner.PostgresTrustsAnyone("", 300*time.Millisecond, os.Getenv("USER"), "postgres")
	},
	exe:      update.Executable,
	pathEnv:  func() string { return os.Getenv("PATH") },
	lookPath: exec.LookPath,
	services: liveKoloServices,
	parents: func() ([]runner.ParentStatus, error) {
		sdir, err := runner.StatusDir()
		if err != nil {
			return nil, err
		}
		return runner.PeekParents(sdir)
	},
	sessionEnv: procSessionEnv,
	check:      update.Check,
	home:       os.UserHomeDir,
	sandbox: func(ctx context.Context) (string, error) {
		if runtime.GOOS != "linux" {
			return "", nil // always there on macOS, and it doesn't nest
		}
		_, err := confine.OuterSandbox(ctx)
		return sandboxInstall(), err
	},
	version: func(bin string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "--version")
		cmd.Dir = "/" // not in a workspace, whose settings it could load
		out, err := cmd.Output()
		return detect.ParseVersion(string(out)), err
	},
	belfry: func(ctx context.Context, socket string) error {
		cands := belfry.Candidates()
		if socket != "" {
			cands = []string{socket}
		}
		_, _, err := belfry.Find(ctx, cands)
		return err
	},
	timeout: 15 * time.Second,
}

// errDoctorFailed makes kolo doctor exit 1.
var errDoctorFailed = errors.New("doctor: a check failed")

func cmdDoctor(a *app, args []string) error {
	f := newFlags("doctor")
	asJSON := f.Bool("json", false, "print JSON")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	fs := runDoctor(a, f, pos)
	sum := map[string]int{statusOK: 0, statusWarn: 0, statusFail: 0}
	for _, x := range fs {
		sum[x.Status]++
	}
	if *asJSON {
		b, _ := json.Marshal(map[string]any{"findings": fs, "summary": sum, "read_only": true})
		if err := a.printJSON(b); err != nil {
			return err
		}
	} else {
		a.printf("kolo doctor (read-only: nothing was changed)\n\n")
		for _, x := range fs {
			subj := x.Check
			if x.Subject != "" {
				subj += " " + x.Subject
			}
			a.printf("%-4s  %-22s %s\n", x.Status, subj, x.Message)
			if x.Fix != "" {
				label := "fix"
				if x.NeedsApproval {
					label = "fix (ask the owner first)"
				}
				a.printf("      %-22s %s: %s\n", "", label, x.Fix)
			}
		}
		a.printf("\n%d ok, %d warn, %d fail\n", sum[statusOK], sum[statusWarn], sum[statusFail])
	}
	if sum[statusFail] > 0 {
		return errDoctorFailed
	}
	return nil
}

// doctorRun holds what the checks share.
type doctorRun struct {
	a     *app
	ctx   context.Context
	out   []finding
	home  string
	file  *config.File
	store *config.Store
	// personal is a profile whose key can read rooms and teams.
	personal *client.Client
	persName string
	// scopes are each checked profile's key's scopes.
	scopes map[string][]string
	// runnerProfile is the profile the running runner uses.
	runnerProfile string
	// serviceProfile is the profile the installed runner service runs
	// ("" when there is no runner service).
	serviceProfile string
	// repos are the repositories linked to the member's rooms.
	repos map[string]*doctorRepo
}

func (d *doctorRun) add(check, subject, status, msg, fix string, approval bool) {
	msg, _ = runner.Redact(msg)
	d.out = append(d.out, finding{Check: check, Subject: subject, Status: status, Message: msg, Fix: fix, NeedsApproval: approval && fix != ""})
}

// runDoctor runs every check. It never changes anything.
func runDoctor(a *app, f *flags, checkouts []string) []finding {
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	d := &doctorRun{a: a, ctx: ctx}
	d.home, _ = doctorEnv.home()
	st, err := a.openStore()
	if err != nil {
		d.add("config", "", statusFail, "cannot open kolo's configuration: "+err.Error(), "", false)
		return d.out
	}
	d.store = st
	file, err := st.Load()
	if err != nil {
		d.add("config", "", statusFail, err.Error(), "fix or remove the file, then: kolo config show", false)
		return d.out
	}
	d.file = file
	d.checkBinaries()
	parents := d.checkRunner(f)
	if doctorEnv.pgTrust != nil && doctorEnv.pgTrust() {
		d.add("sandbox", "PostgreSQL", statusWarn, runner.PostgresTrustWarning, runner.PostgresTrustFix+". "+runner.PostgresClosedNote, true)
	}
	d.checkProfiles(f, parents)
	d.checkRepos(f, checkouts)
	d.checkSkill(f)
	d.checkMCP()
	return d.out
}

// checkMCP: kolo mcp registered with Claude Code, Codex or OpenCode here
// (0058), and whether the profile it uses can read rooms. It reads the
// harnesses' files and runs nothing.
func (d *doctorRun) checkMCP() {
	wd, _ := os.Getwd()
	top := gitTop(wd)
	if top == "" {
		top = wd
	}
	var regs []mcpRegistration
	for _, r := range findMCPRegistrations(d.home, wd, top) {
		if ok, _ := r.Kolo(); ok {
			regs = append(regs, r)
		}
	}
	if len(regs) == 0 {
		d.add("mcp", "", statusOK, "kolo mcp is not registered with Claude Code, Codex or OpenCode here, so your own sessions can't use Agora",
			"kolo mcp setup (or --harness codex, --harness opencode)", false)
		return
	}
	for _, r := range regs {
		_, prof := r.Kolo()
		name := config.ProfileName(prof, d.file)
		subj := r.Harness + " " + r.Scope
		where := fmt.Sprintf("registered as %q in %s", r.Name, r.File)
		scopes, known := d.scopes[name]
		if !known {
			if d.file.Profiles[name] == nil {
				d.add("mcp", subj, statusFail, where+" with profile "+strconv.Quote(name)+", which does not exist here", "kolo mcp setup", false)
				continue
			}
			res, err := d.store.ResolveStored(d.file, name)
			if res == nil || res.URL == "" || res.Key == "" {
				d.add("mcp", subj, statusWarn, where+" with profile "+strconv.Quote(name)+", which has no URL or key", "kolo mcp setup", false)
				continue
			}
			ctx, cancel := context.WithTimeout(d.ctx, doctorEnv.timeout)
			me, _, err := client.New(res.URL, res.Key).Whoami(ctx)
			cancel()
			if err != nil {
				d.add("mcp", subj, statusWarn, where+" with profile "+strconv.Quote(name)+"; cannot check its key: "+err.Error(), "", false)
				continue
			}
			if me.Key != nil {
				scopes = me.Key.Scopes
			}
		}
		if !slices.Contains(scopes, "rooms:read") {
			d.add("mcp", subj, statusWarn, where+" with profile "+strconv.Quote(name)+", whose key can't read rooms (scopes "+orNone(scopes)+"): sessions see nothing in Agora",
				"kolo mcp setup (signs in a personal key and registers it)", false)
			continue
		}
		d.add("mcp", subj, statusOK, where+" with profile "+strconv.Quote(name)+", which can read rooms", "", false)
	}
}

// checkBinaries: this kolo, other kolos on PATH, and the services.
func (d *doctorRun) checkBinaries() {
	exe, err := doctorEnv.exe()
	if r, rerr := filepath.EvalSymlinks(exe); err == nil && rerr == nil {
		exe = r
	}
	if err != nil {
		d.add("kolo", "", statusWarn, "cannot find this kolo's executable: "+err.Error(), "", false)
	} else {
		d.add("kolo", "", statusOK, fmt.Sprintf("kolo %s at %s (%s/%s)", versionString(), exe, runtime.GOOS, runtime.GOARCH), "", false)
	}
	var found []string
	seen := map[string]bool{}
	for _, dir := range filepath.SplitList(doctorEnv.pathEnv()) {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, "kolo")
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || fi.Mode()&0o111 == 0 {
			continue
		}
		real := p
		if r, err := filepath.EvalSymlinks(p); err == nil {
			real = r
		}
		if seen[real] {
			continue
		}
		seen[real] = true
		found = append(found, real)
	}
	switch {
	case len(found) == 0:
		d.add("path", "", statusWarn, "no kolo on PATH; the services and your shell can't find it", "add the folder holding kolo (usually ~/.local/bin) to PATH", false)
	case len(found) > 1:
		d.add("path", "", statusWarn, fmt.Sprintf("%d kolo binaries on PATH: %s; kolo update replaces only the one you run", len(found), strings.Join(found, ", ")),
			"keep one: remove the others (with the owner's OK), e.g. rm "+found[len(found)-1], true)
	case exe != "" && found[0] != exe:
		d.add("path", "", statusWarn, "the kolo first on PATH is "+found[0]+", not this one ("+exe+")", "run that one, or remove it from PATH", false)
	default:
		d.add("path", "", statusOK, "one kolo on PATH: "+found[0], "", false)
	}
	for _, s := range doctorEnv.services(d.home) {
		name := s.Name
		if s.Installed && strings.Contains(name, "runner") {
			d.serviceProfile = s.Profile
			if d.serviceProfile == "" {
				d.serviceProfile = orDefault(d.file.Default, config.DefaultProfile)
			}
		}
		switch {
		case !s.Installed:
			if strings.Contains(name, "runner") {
				d.add("service", name, statusWarn, "the runner service is not installed: the runner does not start at login",
					"kolo connect <server URL> (installs it), or kolo runner --print-launchd / --print-systemd", false)
			}
			continue
		case !s.Loaded || !s.Running:
			state := "installed but not loaded"
			if s.Loaded {
				state = "loaded but not running"
			}
			d.add("service", name, statusFail, state+" ("+s.File+")", startCommand(s), false)
			continue
		}
		if len(s.SessionEnv) > 0 {
			d.add("service", name, statusWarn, s.File+" sets "+strings.Join(s.SessionEnv, ", ")+
				": an interactive agent session's variables; the runner never passes them to agents, but they do not belong in the service",
				"remove them from "+s.File+", then restart the service (ask the owner first)", true)
		}
		msg := "running " + s.Exe
		if r, err := filepath.EvalSymlinks(s.Exe); err == nil && s.Exe != "" {
			s.Exe = r
		}
		if exe != "" && s.Exe != "" && s.Exe != exe {
			d.add("service", name, statusWarn, "runs "+s.Exe+", not this kolo ("+exe+"): kolo update replaces only the one you run",
				"run kolo update with "+s.Exe+", or point "+s.File+" at one kolo (ask the owner first)", true)
			continue
		}
		d.add("service", name, statusOK, msg, "", false)
	}
}

func startCommand(s service) string {
	if strings.HasSuffix(s.File, ".plist") {
		return "launchctl bootstrap gui/$(id -u) " + s.File + "   (or: launchctl kickstart gui/$(id -u)/" + strings.TrimSuffix(filepath.Base(s.File), ".plist") + ")"
	}
	return "systemctl --user enable --now " + filepath.Base(s.File)
}

// checkRunner: the running runner's workers and settings, and the CLIs.
func (d *doctorRun) checkRunner(f *flags) []runner.ParentStatus {
	ps, err := doctorEnv.parents()
	if err != nil {
		d.add("runner", "", statusWarn, "cannot read the runner's status: "+err.Error(), "", false)
	}
	if len(ps) == 0 {
		d.add("runner", "", statusWarn, "no kolo runner is running on this computer: your hosted agents can't run here", "start the runner service (see the service finding), or kolo connect <server URL>", false)
	}
	for _, p := range ps {
		subj := "pid " + strconv.Itoa(p.Pid)
		if p.Name != "" {
			subj = p.Name + " (" + subj + ")"
		}
		d.runnerProfile = p.Profile
		d.checkSessionEnv(subj, p)
		var active *runner.WorkerStatus
		for i, w := range p.Workers {
			if w.State == runner.WorkerActive {
				active = &p.Workers[i]
			}
		}
		if active == nil {
			d.add("runner", subj, statusFail, fmt.Sprintf("no active worker (%d worker(s): %s)", len(p.Workers), workerStates(p.Workers)),
				"kolo runner reload; if it does not come up, read the runner's log", false)
			continue
		}
		msg := fmt.Sprintf("worker %d active, kolo %s, up to %d runs, %d running; %s", active.Pid, orDefault(active.Version, "?"), active.Concurrency, len(active.Runs), timesLine(active.WorkerInfo))
		if s := settingsLine(active.Flags); s != "" {
			msg += "; " + s
		}
		d.add("runner", subj, statusOK, msg, "", false)
		if active.Version != "" && strings.Fields(active.Version)[0] != strings.Fields(versionString())[0] {
			d.add("runner", subj, statusWarn, "the runner's worker runs kolo "+active.Version+", this is "+versionString(),
				"kolo runner reload (runs in progress keep going)", false)
		}
		d.checkSavedApplied(subj, p.Profile, active)
		d.checkBelfry(subj, active.Flags)
	}
	var clis []string
	for _, c := range cli.AllRuntimes {
		if p, err := doctorEnv.lookPath(c); err == nil {
			clis = append(clis, c+" ("+p+")")
			if c == cli.OpenCode {
				d.checkOpenCode(p)
			}
		}
	}
	if len(clis) == 0 {
		d.add("clis", "", statusFail, "none of claude, codex, opencode is on PATH: the runner can run no agent here",
			"install one and sign in to it as this user (e.g. npm install -g @anthropic-ai/claude-code, then claude)", false)
	} else {
		d.add("clis", "", statusOK, strings.Join(clis, ", ")+"; each must be signed in as this user", "", false)
	}
	// A runner that runs has its sandbox, or was started without one.
	if len(ps) == 0 && doctorEnv.sandbox != nil {
		if fix, err := doctorEnv.sandbox(d.ctx); err != nil {
			d.add("sandbox", "", statusFail, "the runner won't start, because agents have no sandbox here: "+err.Error(),
				orDefault(fix, "install bubblewrap, and allow it to use user namespaces")+"; then start the runner again: systemctl --user restart kolo-runner", false)
		}
	}
	return ps
}

// checkOpenCode fails when the installed OpenCode is a version agents can't
// run on.
func (d *doctorRun) checkOpenCode(bin string) {
	v, err := doctorEnv.version(bin)
	if err == nil {
		err = agentrt.CheckOpenCodeVersion(v)
	}
	if err != nil {
		d.add("clis", "opencode", statusFail, err.Error()+": agents on OpenCode can't run here", "opencode upgrade, then kolo runner reload", false)
	}
}

// checkBelfry warns when the runner has live runtimes on, with Belfry
// terminals (--belfry auto, the default), and Belfry isn't
// running (0196): its live processes then run as the runner's children,
// without watch links, until Belfry is back.
func (d *doctorRun) checkBelfry(subj string, flags map[string][]string) {
	on := func(n string) string {
		if v := flags[n]; len(v) > 0 {
			return v[len(v)-1]
		}
		return ""
	}
	if on("live-runtimes") != "true" || on("belfry") == "off" {
		return
	}
	ctx, cancel := context.WithTimeout(d.ctx, doctorEnv.timeout)
	defer cancel()
	if err := doctorEnv.belfry(ctx, on("belfry-socket")); err != nil {
		if runtime.GOOS != "darwin" && on("belfry-socket") == "" {
			return // most Linux computers have no Belfry
		}
		d.add("belfry", subj, statusWarn, "Belfry not running ("+err.Error()+"): live runtimes run as the runner's children, without Belfry terminals or watch links",
			"open Belfry; the next live process uses it again", false)
		return
	}
	d.add("belfry", subj, statusOK, "Belfry is running: live runtimes run in Belfry terminals", "", false)
}

// checkSessionEnv warns when a runner (its parent or a worker) was started
// from inside a Claude Code, Codex or OpenCode session and so carries that
// session's messaging socket and ids (0059). The runner never passes them
// to agents and its sandbox closes the sockets, but such a runner belongs
// in its service, not in an agent session.
func (d *doctorRun) checkSessionEnv(subj string, p runner.ParentStatus) {
	if doctorEnv.sessionEnv == nil {
		return
	}
	var names []string
	pids := []int{p.Pid}
	for _, w := range p.Workers {
		if w.State == runner.WorkerActive {
			pids = append(pids, w.Pid)
		}
	}
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		if ns, err := doctorEnv.sessionEnv(pid); err == nil {
			names = mergeNames(names, ns...)
		}
	}
	if len(names) == 0 {
		return
	}
	d.add("runner", subj, statusWarn, "the runner was started from inside an agent session (its environment has "+strings.Join(names, ", ")+
		"); kolo never passes these to agents, but the runner should run as a service, not inside a Claude Code session",
		"stop it and start the runner service instead (kolo runner --print-launchd / --print-systemd), from a plain terminal if you run it by hand", false)
}

func workerStates(ws []runner.WorkerStatus) string {
	var out []string
	for _, w := range ws {
		out = append(out, strconv.Itoa(w.Pid)+" "+w.State)
	}
	return orNone(out)
}

// checkSavedApplied compares the profile's saved runner settings with what
// the active worker runs with.
func (d *doctorRun) checkSavedApplied(subj, profile string, w *runner.WorkerStatus) {
	name := config.ProfileName(profile, d.file)
	p := d.file.Profiles[name]
	if p == nil || p.Runner == nil || len(p.Runner.Flags) == 0 || w.Flags == nil {
		return
	}
	rf, _ := newRunnerFlags()
	var stale []string
	for _, n := range slices.Sorted(maps.Keys(p.Runner.Flags)) {
		want := p.Runner.Flags[n]
		got := w.Flags[n]
		if len(got) == 0 {
			if fl := rf.Lookup(n); fl != nil && len(want) == 1 && want[0] == fl.DefValue {
				continue
			}
		}
		if !slices.Equal(want, got) {
			stale = append(stale, "--"+n)
		}
	}
	if len(stale) > 0 {
		d.add("runner", subj, statusWarn, "saved settings not applied yet: "+strings.Join(stale, " "),
			"kolo runner reload (a new worker takes them; runs in progress finish on the old one)", false)
	}
}

// checkProfiles: URL, key, reachability, scopes and build per profile;
// then the server-side checks with a personal key.
func (d *doctorRun) checkProfiles(f *flags, parents []runner.ParentStatus) {
	only := d.a.profile
	if *f.profile != "" {
		only = *f.profile
	}
	names := slices.Sorted(maps.Keys(d.file.Profiles))
	if only != "" {
		names = []string{only}
	}
	if len(names) == 0 {
		d.add("profile", "", statusFail, "no profile is configured", "kolo connect <server URL> (approve it in the browser)", false)
		return
	}
	if os.Getenv("AGORA_URL") != "" || os.Getenv("AGORA_KEY") != "" {
		d.add("profile", "", statusWarn, "AGORA_URL or AGORA_KEY is set in this shell and overrides the profile for every command", "unset AGORA_URL AGORA_KEY", false)
	}
	runnerProfile := config.ProfileName(d.runnerProfile, d.file)
	if sp := d.serviceProfile; sp != "" && (only == "" || only == sp) {
		if _, ok := d.file.Profiles[sp]; !ok {
			d.add("service", sp, statusFail, "the runner service runs profile "+sp+", which is not configured here: the runner fails and is restarted again and again",
				"kolo runner disconnect --profile "+sp+"   (removes the service)", false)
		}
	}
	builds := map[string]bool{}
	var serverURL string
	for _, n := range names {
		r, err := d.store.ResolveStored(d.file, n)
		if r == nil {
			d.add("profile", n, statusFail, err.Error(), "kolo config set --profile "+n+" --key -   (paste the key on stdin)", false)
			continue
		}
		if r.URL == "" {
			d.add("profile", n, statusFail, "no server URL", "kolo config set --profile "+n+" --url <server URL> --key -", false)
			continue
		}
		if r.Key == "" {
			msg := "no key stored"
			if err != nil {
				msg = err.Error()
			}
			d.add("profile", n, statusFail, msg+" for "+r.URL, "kolo config set --profile "+n+" --key -   (paste the key on stdin)", false)
			continue
		}
		c := client.New(r.URL, r.Key)
		ctx, cancel := context.WithTimeout(d.ctx, doctorEnv.timeout)
		me, _, err := c.Whoami(ctx)
		cancel()
		if err != nil {
			var ce *client.Error
			if errors.As(err, &ce) && ce.Status == http.StatusUnauthorized && n == d.serviceProfile {
				// The runner service runs on a refused key: launchd or
				// systemd restarts a runner that fails, again and again
				// (0088).
				d.add("service", n, statusFail, "the runner service runs profile "+n+", whose key the server refuses (revoked, perhaps by Remove on the web): the runner fails and is restarted again and again",
					"kolo runner disconnect --profile "+n+"   (removes the service and the profile; or a new key: kolo connect "+r.URL+")", false)
				continue
			}
			if errors.As(err, &ce) && ce.Status == http.StatusUnauthorized {
				d.add("key", n, statusFail, "the server refuses the key (revoked, expired or mistyped): "+err.Error(),
					"make a new key on "+r.URL+" (Settings → Keys), then kolo config set --profile "+n+" --key -", false)
			} else {
				d.add("server", n, statusFail, r.URL+" is not reachable: "+err.Error(), "check the URL (kolo config show) and the network; kolo config set --profile "+n+" --url <server URL> --key -", false)
			}
			continue
		}
		var scopes []string
		label := ""
		if me.Key != nil {
			scopes, label = me.Key.Scopes, me.Key.Label
		}
		d.add("key", n, statusOK, fmt.Sprintf("@%s, key %q at %s; scopes %s", me.Member.Handle, label, r.URL, orNone(scopes)), "", false)
		if d.scopes == nil {
			d.scopes = map[string][]string{}
		}
		d.scopes[n] = scopes
		d.checkScopes(n, scopes, n == runnerProfile && len(parents) > 0)
		if slices.Contains(scopes, "rooms:read") && d.personal == nil {
			d.personal, d.persName = c, n
		}
		if serverURL == "" {
			serverURL = r.URL
		}
		if !builds[r.URL] {
			builds[r.URL] = true
			d.checkBuild(n, r.URL, c)
		}
	}
	if d.personal == nil && serverURL != "" {
		d.add("scopes", "", statusWarn, "no profile has a key with rooms:read, so kolo agents activity, kolo task issues and the team, repository and pipeline checks here can't run",
			"make a personal key on "+serverURL+" (Settings → Keys), then kolo config set --profile me --url "+serverURL+" --key -", false)
		return
	}
	if d.personal != nil {
		d.checkServer()
	}
}

// scopeUses says what a scope is needed for.
var scopeUses = map[string]string{
	"agents:run":     "kolo runner",
	"rooms:read":     "kolo read, rooms, agents activity, task list and issues, doctor's team checks",
	"messages:write": "kolo post, ack, kolo mcp presence",
	"tasks:write":    "kolo task create/update/claim, task issues",
	"teams:manage":   "kolo team create/roster/pipeline",
}

func (d *doctorRun) checkScopes(profile string, scopes []string, runsRunner bool) {
	has := func(s string) bool { return slices.Contains(scopes, s) }
	if runsRunner && !has("agents:run") {
		d.add("scopes", profile, statusFail, "the runner uses this profile, but its key lacks agents:run: it can't take runs",
			"give the runner a runner key: kolo connect <server URL>, or add agents:run to the key on the web", false)
	}
	var missing []string
	for _, s := range slices.Sorted(maps.Keys(scopeUses)) {
		if !has(s) {
			missing = append(missing, s+" ("+scopeUses[s]+")")
		}
	}
	switch {
	case has("agents:run") && !has("rooms:read"):
		d.add("scopes", profile, statusOK, "a runner key: it runs agents; client commands that read rooms fail with 'lacks the rooms:read scope' (403), so use a personal profile for them: kolo --profile <personal> …", "", false)
	case len(missing) > 0:
		d.add("scopes", profile, statusOK, "lacks "+strings.Join(missing, ", "), "", false)
	}
}

// checkBuild compares this kolo with the server's build.
func (d *doctorRun) checkBuild(profile, url string, c *client.Client) {
	ctx, cancel := context.WithTimeout(d.ctx, doctorEnv.timeout)
	defer cancel()
	st, err := doctorEnv.check(ctx, updateSource(c.HTTP, url))
	switch {
	case err != nil:
		d.add("build", profile, statusWarn, "cannot compare with the server's build: "+err.Error(), "", false)
	case st.Current():
		d.add("build", profile, statusOK, "this kolo is the build "+url+" serves", "", false)
	default:
		d.add("build", profile, statusWarn, fmt.Sprintf("%s serves a different kolo build (sha256 %s, this one %s)", url, short12(st.Want), short12(st.Have)),
			"kolo update (then kolo runner status)", false)
	}
}

type doctorTeam struct {
	Slug     string `json:"slug"`
	Role     string `json:"role"`
	Pipeline bool   `json:"pipeline"`
	Rooms    []struct {
		Slug string `json:"slug"`
	} `json:"rooms"`
}

type doctorRoom struct {
	Slug string `json:"slug"`
	Repo *struct {
		Remote string `json:"remote"`
		Branch string `json:"branch"`
	} `json:"repo"`
}

// server-side state for the repository checks.
type doctorRepo struct {
	remote   string
	branch   string // the default branch, as the rooms link it
	rooms    []string
	pipeline bool // a room of a team with the pipeline on links it
}

// checkServer: teams, the pipeline, runners; and collects the linked
// repositories for checkRepos.
func (d *doctorRun) checkServer() {
	ctx, cancel := context.WithTimeout(d.ctx, doctorEnv.timeout)
	defer cancel()
	c := d.personal
	var teams struct {
		Teams []doctorTeam `json:"teams"`
	}
	if _, err := c.JSON(ctx, "GET", "/api/v1/teams", nil, &teams); err != nil {
		d.add("teams", d.persName, statusWarn, "cannot list teams: "+err.Error(), "", false)
	}
	var rooms struct {
		Rooms []doctorRoom `json:"rooms"`
	}
	if _, err := c.JSON(ctx, "GET", "/api/v1/rooms", nil, &rooms); err != nil {
		d.add("rooms", d.persName, statusWarn, "cannot list rooms: "+err.Error(), "", false)
	}
	var rt struct {
		Runners []struct {
			Name     string   `json:"name"`
			Hostname string   `json:"hostname"`
			Online   bool     `json:"online"`
			Version  string   `json:"version"`
			Kinds    []string `json:"kinds"`
		} `json:"runners"`
	}
	rtErr := error(nil)
	if _, err := c.JSON(ctx, "GET", "/api/v1/agents/runtimes", nil, &rt); err != nil {
		rtErr = err
	}
	var pipeRunners, online []string
	for _, r := range rt.Runners {
		if !r.Online {
			continue
		}
		online = append(online, r.Name)
		if slices.Contains(r.Kinds, "task_job") {
			pipeRunners = append(pipeRunners, r.Name)
		}
	}
	if rtErr == nil {
		if len(online) == 0 {
			d.add("runners", "", statusWarn, "the server sees none of your runners online", "start kolo runner on a computer (kolo runner status; kolo connect <server URL>)", false)
		} else {
			d.add("runners", "", statusOK, "online: "+strings.Join(online, ", "), "", false)
		}
	}
	d.checkAgentWarnings(ctx, c)
	teamOf := map[string]doctorTeam{}
	for _, t := range teams.Teams {
		for _, r := range t.Rooms {
			teamOf[r.Slug] = t
		}
		if !t.Pipeline && t.Role != "owner" {
			continue
		}
		var detail struct {
			Duties      map[string]string `json:"duties"`
			LeadWarning string            `json:"lead_warning"`
			PMWarning   string            `json:"pm_warning"` // lead_warning, from a server before 0069
		}
		if _, err := c.JSON(ctx, "GET", "/api/v1/teams/"+client.Esc(t.Slug), nil, &detail); err != nil {
			d.add("pipeline", t.Slug, statusWarn, "cannot read the team: "+err.Error(), "", false)
			continue
		}
		// A team the profile owns without a working lead (0063): stalled
		// tasks, finished runs and quiet rooms go to the owner's inbox.
		if warn := teamLeadWarning(detail.LeadWarning, detail.PMWarning); t.Role == "owner" && warn != "" {
			d.add("lead", t.Slug, statusWarn, leadWarningText(warn)+": stalled tasks, finished runs and quiet rooms go to your inbox instead of a lead",
				"choose a lead on the team page (/teams/"+t.Slug+"#s-team-lead): an agent on the team with teams:manage and teams:instruct; or kolo team roster "+t.Slug, false)
		}
		if !t.Pipeline {
			continue
		}
		var coders, reviewers []string
		for h, duty := range detail.Duties {
			switch duty {
			case "coder":
				coders = append(coders, "@"+h)
			case "reviewer":
				reviewers = append(reviewers, "@"+h)
			}
		}
		slices.Sort(coders)
		slices.Sort(reviewers)
		switch {
		case len(coders) == 0 || len(reviewers) == 0:
			d.add("pipeline", t.Slug, statusWarn, fmt.Sprintf("pipeline on, but coders %s, reviewers %s", orNone(coders), orNone(reviewers)),
				"kolo team pipeline "+t.Slug+" --duty <handle>=coder --duty <handle>=reviewer (or kolo team roster "+t.Slug+")", false)
		default:
			d.add("pipeline", t.Slug, statusOK, "pipeline on; coders "+strings.Join(coders, ", ")+"; reviewers "+strings.Join(reviewers, ", "), "", false)
		}
		if rtErr != nil {
			continue
		}
		switch len(pipeRunners) {
		case 0:
			d.add("pipeline", t.Slug, statusFail, "no runner of yours online takes pipeline jobs: builds and merges wait (\"No runner can take it\")",
				"on a computer with the checkouts: kolo config set --runner-pipeline && kolo runner reload", true)
		default:
			d.add("pipeline", t.Slug, statusOK, "pipeline jobs go to "+strings.Join(pipeRunners, ", ")+"; each task stays on the runner that holds its worktree (move one: kolo task move-worktree <task-id> --to <runner>)", "", false)
		}
	}
	d.repos = map[string]*doctorRepo{}
	for _, r := range rooms.Rooms {
		if r.Repo == nil || r.Repo.Remote == "" {
			continue
		}
		x := d.repos[r.Repo.Remote]
		if x == nil {
			x = &doctorRepo{remote: r.Repo.Remote, branch: r.Repo.Branch}
			d.repos[r.Repo.Remote] = x
		}
		x.rooms = append(x.rooms, "#"+r.Slug)
		if t, ok := teamOf[r.Slug]; ok && t.Pipeline {
			x.pipeline = true
		}
	}
}

// checkAgentWarnings: the full-access warnings Agora reports for the
// member's agents (0107): a full-access agent others can direct, or one on
// a model below Opus level. A dismissed warning is still reported, as
// dismissed until its date. Nothing is changed: the fixes are the owner's.
func (d *doctorRun) checkAgentWarnings(ctx context.Context, c *client.Client) {
	var list struct {
		Agents []struct {
			Handle   string `json:"handle"`
			Access   string `json:"access"`
			Warnings []struct {
				Kind           string     `json:"kind"`
				Title          string     `json:"title"`
				Message        string     `json:"message"`
				Dismissed      bool       `json:"dismissed"`
				DismissedUntil *time.Time `json:"dismissed_until"`
				Fixes          []struct {
					Label string         `json:"label"`
					Patch map[string]any `json:"patch"`
				} `json:"fixes"`
			} `json:"warnings"`
		} `json:"agents"`
	}
	if _, err := c.JSON(ctx, "GET", "/api/v1/agents", nil, &list); err != nil {
		d.add("full access", "", statusWarn, "cannot list your agents: "+err.Error(), "", false)
		return
	}
	full := 0
	for _, ag := range list.Agents {
		if ag.Access == "full" {
			full++
		}
		for _, w := range ag.Warnings {
			msg := w.Title + " " + w.Message
			if w.Dismissed && w.DismissedUntil != nil {
				msg += " (dismissed until " + w.DismissedUntil.Local().Format("Jan 2") + ")"
			}
			var fixes []string
			for _, f := range w.Fixes {
				var kv []string
				for k, v := range f.Patch {
					kv = append(kv, fmt.Sprintf("%s %v", k, v))
				}
				slices.Sort(kv)
				fixes = append(fixes, fmt.Sprintf("%q (%s)", f.Label, strings.Join(kv, ", ")))
			}
			fix := ""
			if len(fixes) > 0 {
				fix = "on the agent's page in Agora (Agents → @" + ag.Handle + "): " + strings.Join(fixes, " or ") + "; the owner decides, or dismisses it there for 7 days"
			}
			d.add("full access", "@"+ag.Handle, statusWarn, msg, fix, false)
		}
	}
	if full > 0 && !slices.ContainsFunc(d.out, func(f finding) bool { return f.Check == "full access" && f.Status == statusWarn }) {
		d.add("full access", "", statusOK, fmt.Sprintf("%d full-access agent(s): only you can wake them, on Opus-level models", full), "", false)
	}
}

// checkRepos: each linked repository with a checkout here, and each
// checkout given.
func (d *doctorRun) checkRepos(f *flags, given []string) {
	type repo struct {
		dir, remote string
		pipeline    bool
		rooms       []string
	}
	var repos []repo
	name := d.a.profileName(f, d.file)
	if d.persName != "" && d.runnerProfile != "" {
		name = config.ProfileName(d.runnerProfile, d.file)
	}
	var g config.Git
	var ws string
	for _, n := range []string{name, d.persName} {
		if p := d.file.Profiles[n]; p != nil {
			if p.Git != nil && g.RepoPaths == nil {
				g = *p.Git
			}
			if p.Runner != nil && ws == "" {
				ws = p.Runner.Workspace
			}
		}
	}
	for _, remote := range slices.Sorted(maps.Keys(d.repos)) {
		x := d.repos[remote]
		dir := ""
		if p, ok := g.RepoPaths[remote]; ok {
			dir = confine.ExpandHome(p, d.home)
		} else if ws != "" {
			if found := gitstatus.Find([]string{confine.ExpandHome(ws, d.home)}, remote, 3, time.Second); len(found) > 0 {
				dir = found[0]
			}
		}
		if dir == "" {
			st := statusOK
			msg := "linked to " + strings.Join(x.rooms, " ") + "; no checkout found on this computer"
			if x.pipeline {
				st, msg = statusWarn, msg+" (its team has the pipeline on)"
			}
			d.add("repo", remote, st, msg, "if it is here: kolo config set --repo-path "+remote+"=<checkout>", false)
			continue
		}
		d.checkCheckout(dir, remote, x.branch)
		repos = append(repos, repo{dir: dir, remote: remote, pipeline: x.pipeline, rooms: x.rooms})
	}
	for _, c := range given {
		abs, err := filepath.Abs(c)
		if err != nil {
			d.add("repo", c, statusFail, err.Error(), "", false)
			continue
		}
		repos = append(repos, repo{dir: abs, pipeline: true})
	}
	dirs := []string{"."}
	for _, r := range repos {
		dirs = append(dirs, r.dir)
	}
	d.checkActions(dirs)
	approvals, _ := brokerApprovalsPath(d.a)
	states, _ := approvalStates(approvals)
	for _, r := range repos {
		subj := r.dir
		bad := statusWarn
		if r.pipeline {
			bad = statusFail
		}
		root, err := runner.RepoRoot(r.dir)
		if err != nil {
			d.add("repo", subj, bad, "no .agora/config.json found: pipeline builds and broker scripts can't run here ("+err.Error()+")",
				"add .agora/config.json naming a \"verify\" script, and commit both (ask the owner first; see kolo help broker)", true)
			continue
		}
		subj = root
		snap, err := runner.ReadRepo(root)
		if err != nil {
			d.add("repo", subj, bad, runner.RepoConfigPath+" is not valid: "+err.Error(), "fix "+filepath.Join(root, runner.RepoConfigPath)+" (ask the owner first)", true)
			continue
		}
		if _, ok := snap.Config.Scripts["verify"]; !ok {
			d.add("repo", subj, bad, runner.RepoConfigPath+" lists no \"verify\" script, which pipeline builds run",
				"add {\"scripts\": {\"verify\": {\"run\": \"scripts/verify.sh\"}}} to it (ask the owner first)", true)
		} else {
			d.add("repo", subj, statusOK, runner.RepoConfigPath+" is valid, with a verify script", "", false)
		}
		idx := slices.IndexFunc(states, func(s approvalState) bool { return s.Repo == root })
		switch {
		case idx < 0:
			d.add("approval", subj, bad, "its scripts are not approved (kolo broker list doesn't list it): builds fail with \"not approved\"",
				"read "+runner.RepoConfigPath+" and its scripts with the owner, then: kolo broker allow "+root, true)
		case states[idx].State != "ok":
			d.add("approval", subj, bad, "approval is stale: "+states[idx].Detail,
				"show the owner what changed, then: kolo broker allow "+root, true)
		default:
			d.add("approval", subj, statusOK, "approved "+states[idx].ApprovedAt.Local().Format("2006-01-02 15:04")+" and unchanged (try it: kolo pipeline check "+root+")", "", false)
		}
	}
}

// checkActions: actions files that sessions in these folders don't offer,
// because the owner hasn't approved them as they are (0230).
func (d *doctorRun) checkActions(dirs []string) {
	st, err := d.a.openStore()
	if err != nil {
		return
	}
	ap, err := channel.LoadActionApprovals(channel.ActionApprovalsPath(st.Dir))
	if err != nil {
		d.add("actions", "", statusFail, "the approvals of actions files can't be read, so no project's actions are offered: "+err.Error(), "", false)
		return
	}
	seen := map[string]bool{}
	for _, dir := range dirs {
		root, err := channel.ActionsRoot(dir)
		if err != nil || seen[root] {
			continue
		}
		seen[root] = true
		pa, err := channel.ReadProjectActions(root)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			d.add("actions", root, statusWarn, channel.ActionsFile+" is not valid, so sessions here don't offer its actions: "+err.Error(), "fix "+filepath.Join(root, channel.ActionsFile)+" (ask the owner first)", true)
			continue
		}
		if ap.Check(root, pa.SHA256) == nil {
			d.add("actions", root, statusOK, channel.ActionsFile+" is approved and unchanged", "", false)
			continue
		}
		msg := " is not approved, so sessions here don't offer its actions"
		if _, ok := ap.Checkouts[root]; ok {
			msg = " changed since it was approved, so sessions here don't offer its actions"
		}
		d.add("actions", root, statusWarn, channel.ActionsFile+msg, "read it with the owner, then: "+channel.AllowCommand(root), true)
	}
}

// checkCheckout warns when the owner's checkout of a linked repository is
// off its default branch, dirty or has stashes (0116): hosted agents work
// in worktrees of it and must leave it alone, so that is a sign a run (or
// someone) worked in it, and deploys and the owner's sessions trip on it.
func (d *doctorRun) checkCheckout(dir, remote, branch string) {
	if !gitstatus.ValidBranch(branch) {
		branch = "main"
	}
	s := runner.CollectGitHere(context.Background(), dir, gitstatus.Options{Remote: remote, DefaultBranch: branch, Commits: 1})
	if s.Unavailable != "" {
		d.add("checkout", dir, statusWarn, "git status unavailable: "+s.Unavailable, "", false)
		return
	}
	var bad []string
	if s.Detached {
		bad = append(bad, "detached HEAD, not on "+branch)
	} else if s.Branch != branch {
		bad = append(bad, "on branch "+s.Branch+", not "+branch)
	}
	if !s.Clean() {
		bad = append(bad, fmt.Sprintf("uncommitted changes (%d staged, %d modified, %d untracked, %d conflicted)", s.Staged, s.Modified, s.Untracked, s.Conflicted))
	}
	if s.Stashes > 0 {
		bad = append(bad, fmt.Sprintf("%d stash(es)", s.Stashes))
	}
	if len(bad) == 0 {
		d.add("checkout", dir, statusOK, "on "+branch+" and clean", "", false)
		return
	}
	d.add("checkout", dir, statusWarn, strings.Join(bad, "; ")+": agents work in worktrees and must not change this checkout (0116)",
		"move the work to a worktree (git worktree add <dir> -b <branch>), then: git -C "+dir+" switch "+branch, false)
}

// checkSkill: an installed Agora skill that differs from the server's.
func (d *doctorRun) checkSkill(f *flags) {
	base, err := d.a.serverURL(f)
	if err != nil {
		return
	}
	m, err := fetchSkillManifest(d.ctx, base)
	if err != nil {
		return
	}
	wd, _ := os.Getwd()
	ins := skillInstalls(d.home, gitTop(wd), m.SHA256)
	if len(ins) == 0 {
		d.add("skill", "", statusOK, "the Agora skill is not installed by kolo here", "kolo skill install (or --codex, --opencode, --project)", false)
		return
	}
	for _, in := range ins {
		switch in.State {
		case "out_of_date":
			d.add("skill", in.Dir, statusWarn, "the Agora skill differs from "+base+"'s", "kolo skill update", false)
		case "modified":
			d.add("skill", in.Dir, statusOK, "the Agora skill was changed by hand here", "", false)
		default:
			d.add("skill", in.Dir, statusOK, "the Agora skill: "+in.State, "", false)
		}
	}
}

var plistExeRE = regexp.MustCompile(`(?s)<key>ProgramArguments</key>\s*<array>\s*<string>([^<]*)</string>`)

// liveKoloServices reads the runner's and the daemon's service definitions
// and asks launchctl or systemctl, read-only, whether they run.
func liveKoloServices(home string) []service {
	var out []service
	switch runtime.GOOS {
	case "darwin":
		uid := strconv.Itoa(os.Getuid())
		for _, label := range []string{daemon.LaunchdLabel + ".runner", daemon.LaunchdLabel} {
			s := service{Name: label, File: filepath.Join(home, "Library", "LaunchAgents", label+".plist")}
			if b, err := os.ReadFile(s.File); err == nil {
				s.Installed = true
				if m := plistExeRE.FindSubmatch(b); m != nil {
					s.Exe = htmlUnescape(string(m[1]))
				}
				s.Profile = argValue(serviceArgs("launchd", string(b)), "profile", true)
				s.SessionEnv = serviceSessionEnv(s.File)
			}
			if out2, err := exec.Command("launchctl", "print", "gui/"+uid+"/"+label).Output(); err == nil {
				s.Loaded = true
				s.Running = strings.Contains(string(out2), "state = running")
			}
			if label == daemon.LaunchdLabel && !s.Installed {
				continue // the daemon service is optional
			}
			out = append(out, s)
		}
	case "linux":
		for _, unit := range []string{"kolo-runner.service", "kolo.service"} {
			s := service{Name: unit, File: filepath.Join(home, ".config", "systemd", "user", unit)}
			if b, err := os.ReadFile(s.File); err == nil {
				s.Installed = true
				for _, l := range strings.Split(string(b), "\n") {
					if rest, ok := strings.CutPrefix(l, "ExecStart="); ok {
						s.Exe = strings.Trim(strings.Fields(rest + " x")[0], `"`)
					}
				}
				s.Profile = argValue(serviceArgs("systemd", string(b)), "profile", true)
				s.SessionEnv = serviceSessionEnv(s.File)
			}
			if exec.Command("systemctl", "--user", "is-enabled", "--quiet", unit).Run() == nil {
				s.Loaded = true
			}
			if exec.Command("systemctl", "--user", "is-active", "--quiet", unit).Run() == nil {
				s.Loaded, s.Running = true, true
			}
			if unit == "kolo.service" && !s.Installed {
				continue
			}
			out = append(out, s)
		}
	}
	return out
}

func htmlUnescape(s string) string {
	return strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'").Replace(s)
}
