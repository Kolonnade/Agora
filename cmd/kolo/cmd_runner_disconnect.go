package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Kolonnade/Agora/internal/gitstatus"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/daemon"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Klimax/update"
)

// kolo runner disconnect (0088): take this computer's runner out of
// Agora in one command, as kolo connect put it in: drain it, unload its
// service, revoke its own key, delete its profile. kolo stays installed.

const helpRunnerDisconnect = `usage: kolo runner disconnect [--profile name] [--yes] [--dry-run]
                               [--drain-timeout 10m | --now] [--purge]
       kolo disconnect ...   (the same)

Takes this computer's runner out of Agora, undoing kolo connect. It shows
what it will do and asks first (--yes skips the question; --dry-run only
shows it), then:

  1. lets runs in progress finish, as a reload does: the runner claims
     nothing more and its runs finish, for up to --drain-timeout (default
     10m); runs still going then are stopped, and kolo says which. --now
     stops them at once.
  2. stops and removes the runner service kolo connect installed: the
     LaunchAgent dev.kolonnade.kolo.runner on macOS
     (~/Library/LaunchAgents/dev.kolonnade.kolo.runner.plist), the systemd
     user unit kolo-runner.service on Linux. Only when it runs this
     profile; another profile's service is left alone. A runner started by
     hand is stopped too.
  3. revokes the runner's own key on Agora (DELETE /api/v1/runner/self):
     Agora forgets the runner, so it leaves Run your agents, and the agents
     pinned to it run on any of your runners. A key that is not a runner
     key (a person's own) is never revoked; kolo says so.
  4. deletes the profile and its key from the Keychain or key store.
  5. with --purge, deletes the runner's directory (--dir, default
     ~/.local/share/agora-runner): state, scratch folders, task files and
     agent worktrees, which it lists first if they have uncommitted work.
     Without --purge the directory is kept, and kolo says where it is.

It leaves kolo itself, other profiles, the kolo daemon service, broker
approvals, kolo mcp setup and the Agora skill alone. Offline, the local
steps still run, and kolo says how to revoke the key on the web. Running it
again reports what is already gone.

A runner removed on the web (Remove on Run your agents) or with kolo
runner remove runs this by itself at its next heartbeat.
`

const helpRunnerList = `usage: kolo runner list [--profile name] [--json]

Lists your runners (needs your own key, with rooms:read): name, hostname,
online, last seen, kolo version, key label and the agents pinned to each.
`

const helpRunnerRemove = `usage: kolo runner remove <name|hostname|key-id> [--profile name] [--yes]

Removes one of your runners from another computer, with your own key (it
needs agents:manage). An offline runner is forgotten and its runner key
revoked at once. An online one is told to remove itself at its next
heartbeat: it finishes its runs, unloads its service, revokes its own key
and deletes its profile (kolo runner disconnect). Either way it leaves
kolo runner list and Run your agents at once, and the agents pinned to it
run on any of your runners. It asks first unless --yes. On the computer
itself, kolo runner disconnect does it all directly.
`

// Seams for tests.
var (
	newServiceOps = realServiceOps
	// disconnectPoll is how often disconnect looks at the runners.
	disconnectPoll = time.Second
	// disconnectStopWait is how long runners have to exit once stopped.
	disconnectStopWait = 3 * time.Minute
	// gitDirty reports whether the git checkout at dir has uncommitted
	// changes. An agent worked in it, so none of its own commands run (0257).
	gitDirty = func(dir string) bool {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		dirty, err := gitstatus.Dirty(ctx, dir, "")
		return err == nil && dirty
	}
)

// serviceOps finds, stops and removes the runner's service: launchd on
// macOS, systemd on Linux. run runs launchctl or systemctl.
type serviceOps struct {
	goos string
	home string
	uid  int
	run  func(name string, args ...string) error
}

func realServiceOps() serviceOps {
	home, _ := os.UserHomeDir()
	return serviceOps{goos: runtime.GOOS, home: home, uid: os.Getuid(), run: func(name string, args ...string) error {
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%s %s: %v %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return nil
	}}
}

// runnerService is the runner's service on this computer.
type runnerService struct {
	Kind, Name, File string
	// Profile is the profile it runs ("" when it names none: the default
	// one), Dir its --dir ("" for the default).
	Profile, Dir string
	Loaded       bool
}

func (s *runnerService) describe() string {
	if s.Kind == "launchd" {
		return "the LaunchAgent " + s.Name + " (" + tildePath(s.File) + ")"
	}
	return "the systemd user unit " + s.Name + " (" + tildePath(s.File) + ")"
}

// runnerServiceFile is where kolo connect puts the runner's service.
func runnerServiceFile(goos, home string) (kind, name, file string) {
	switch goos {
	case "darwin":
		label := daemon.LaunchdLabel + ".runner"
		return "launchd", label, filepath.Join(home, "Library", "LaunchAgents", label+".plist")
	case "linux":
		return "systemd", "kolo-runner.service", filepath.Join(home, ".config", "systemd", "user", "kolo-runner.service")
	}
	return "", "", ""
}

// find returns the runner's service, or nil when none is installed.
func (o serviceOps) find() *runnerService {
	kind, name, file := runnerServiceFile(o.goos, o.home)
	if kind == "" {
		return nil
	}
	s := runnerService{Kind: kind, Name: name, File: file}
	b, err := os.ReadFile(s.File)
	if err == nil {
		args := serviceArgs(s.Kind, string(b))
		s.Profile, s.Dir = argValue(args, "profile", true), argValue(args, "dir", false)
	}
	if s.Kind == "launchd" {
		s.Loaded = o.run("launchctl", "print", o.domain()+"/"+s.Name) == nil
	} else {
		s.Loaded = o.run("systemctl", "--user", "is-enabled", "--quiet", s.Name) == nil ||
			o.run("systemctl", "--user", "is-active", "--quiet", s.Name) == nil
	}
	if err != nil && !s.Loaded {
		return nil
	}
	return &s
}

func (o serviceOps) domain() string { return "gui/" + strconv.Itoa(o.uid) }

// remove takes the service out so it never starts again, then stops it.
// Its definition goes first, so a disconnect that is itself stopped with
// the service (one the runner started) leaves nothing to start at login.
func (o serviceOps) remove(s *runnerService) error {
	switch s.Kind {
	case "launchd":
		if err := os.Remove(s.File); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if s.Loaded {
			if err := o.run("launchctl", "bootout", o.domain()+"/"+s.Name); err != nil &&
				o.run("launchctl", "print", o.domain()+"/"+s.Name) == nil {
				return err
			}
		}
	case "systemd":
		if s.Loaded {
			_ = o.run("systemctl", "--user", "disable", s.Name)
		}
		if err := os.Remove(s.File); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		_ = o.run("systemctl", "--user", "daemon-reload")
		if s.Loaded {
			if err := o.run("systemctl", "--user", "stop", s.Name); err != nil {
				return err
			}
		}
		_ = o.run("systemctl", "--user", "reset-failed", s.Name)
	}
	return nil
}

var plistStringRE = regexp.MustCompile(`<string>([^<]*)</string>`)

// serviceArgs reads the arguments a service definition runs kolo with.
func serviceArgs(kind, def string) []string {
	var args []string
	if kind == "launchd" {
		_, rest, ok := strings.Cut(def, "<key>ProgramArguments</key>")
		if !ok {
			return nil
		}
		rest, _, _ = strings.Cut(rest, "</array>")
		for _, m := range plistStringRE.FindAllStringSubmatch(rest, -1) {
			args = append(args, htmlUnescape(m[1]))
		}
		return args
	}
	for _, l := range strings.Split(def, "\n") {
		if rest, ok := strings.CutPrefix(l, "ExecStart="); ok {
			for _, f := range strings.Fields(rest) {
				args = append(args, strings.Trim(f, `"`))
			}
		}
	}
	return args
}

// argValue is the value of --name in args: before the subcommand
// ("runner") for a global flag, after it otherwise.
func argValue(args []string, name string, global bool) string {
	seen := false
	for i, s := range args {
		if s == "runner" {
			if global {
				return ""
			}
			seen = true
			continue
		}
		if !global && !seen {
			continue
		}
		if (s == "--"+name || s == "-"+name) && i+1 < len(args) {
			return args[i+1]
		}
		if v, ok := strings.CutPrefix(s, "--"+name+"="); ok {
			return v
		}
	}
	return ""
}

func tildePath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home+string(filepath.Separator)) {
		return "~" + p[len(home):]
	}
	return p
}

// runnerRemoval is Agora's answer to GET and DELETE /api/v1/runner/self
// and DELETE /api/v1/runners/{id}.
type runnerRemoval struct {
	KeyID      string   `json:"key_id"`
	KeyLabel   string   `json:"key_label"`
	Name       string   `json:"name"`
	Removed    bool     `json:"removed"`
	Pending    bool     `json:"pending"`
	RunnerKey  bool     `json:"runner_key"`
	KeyRevoked bool     `json:"key_revoked"`
	Unpinned   []string `json:"unpinned"`
	Tasks      []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"tasks"`
}

// disconnectPlan is what kolo runner disconnect found.
type disconnectPlan struct {
	profile string
	exists  bool // the profile is saved here
	parents []runner.ParentStatus
	svc     *runnerService // this profile's service, or nil
	other   *runnerService // another profile's service, left alone
	// The server side: res is what Agora would do; nil when there is
	// nothing to ask (serverNote) or it could not be asked (serverErr).
	cl         *client.Client
	resolved   *config.Resolved
	res        *runnerRemoval
	serverNote string
	serverErr  error
	// The runner directory, the agent worktrees in it with uncommitted
	// work, and why --purge would keep it ("" to delete it).
	dir      string
	dirty    []string
	keepDir  string
	purge    bool
	webURL   string
	keyStore string
}

func (p *disconnectPlan) runs() []runner.RunInfo {
	var out []runner.RunInfo
	for _, pa := range p.parents {
		for _, w := range pa.Workers {
			out = append(out, w.Runs...)
		}
	}
	return out
}

// serverWork reports whether Agora has anything to forget or revoke.
func (p *disconnectPlan) serverWork() bool {
	return p.res != nil && (p.res.Removed || p.res.RunnerKey)
}

func runnerDisconnect(a *app, args []string) error {
	f := newFlags("runner disconnect")
	yes := f.Bool("yes", false, "do not ask for confirmation")
	dry := f.Bool("dry-run", false, "only show what would be done")
	drain := f.String("drain-timeout", "10m", "how long runs in progress may take to finish before they are stopped")
	now := f.Bool("now", false, "stop runs in progress at once instead of letting them finish")
	purge := f.Bool("purge", false, "also delete the runner's directory (state, scratch folders, task files, agent worktrees)")
	if pos, err := f.parse(args); err != nil {
		return subHelp(a, err, helpRunnerDisconnect)
	} else if len(pos) > 0 {
		return usagef("unexpected argument %q (kolo runner remove NAME removes another computer's runner)", pos[0])
	}
	limit, err := parseTimeout(*drain)
	if err != nil {
		return usagef("--drain-timeout: %v", err)
	}
	if *now {
		limit = 0
	} else if limit == 0 {
		return usagef("--drain-timeout must be more than 0 (--now stops runs at once)")
	}
	p, err := planDisconnect(a, f, *purge)
	if err != nil {
		return err
	}
	if !printDisconnectPlan(a, p, limit) {
		return nil
	}
	if *dry {
		a.printf("\nDry run: nothing was changed.\n")
		return nil
	}
	if !*yes {
		a.printf("\nGo ahead? [y/N] ")
		line, _ := bufio.NewReader(a.stdin).ReadString('\n')
		if l := strings.ToLower(strings.TrimSpace(line)); l != "y" && l != "yes" {
			a.printf("\n")
			return errors.New("not confirmed; nothing was changed (--yes skips the question)")
		}
	}
	a.printf("\n")
	if err := doDisconnect(a, p, limit); err != nil {
		return err
	}
	removeScheduleJobs(a)
	return nil
}

// removeScheduleJobs removes this computer's schedule jobs (0126): with
// the runner gone they could only fire for nothing.
func removeScheduleJobs(a *app) {
	in, err := a.installer()
	if err != nil || !in.Supported() {
		return
	}
	ids, _ := in.Installed()
	for _, id := range ids {
		if err := in.Remove(a.ctx, id); err != nil {
			a.printf("could not remove schedule job %s: %v\n", id, err)
		}
	}
	if len(ids) > 0 {
		a.printf("removed %d schedule job(s) from this computer\n", len(ids))
	}
}

func planDisconnect(a *app, f *flags, purge bool) (*disconnectPlan, error) {
	st, err := a.openStore()
	if err != nil {
		return nil, err
	}
	file, err := st.Load()
	if err != nil {
		return nil, err
	}
	name := a.profileName(f, file)
	p := &disconnectPlan{profile: name, purge: purge, keyStore: keyStoreName(st.Keys.Kind())}
	prof := file.Profiles[name]
	p.exists = prof != nil
	if !p.exists {
		if _, err := st.Keys.Get(name); err == nil {
			p.exists = true
		}
	}
	def := file.Default
	if def == "" {
		def = config.DefaultProfile
	}
	mine := func(pr string) bool { return pr == name || (pr == "" && def == name) }

	all, err := runnerParents()
	if err != nil {
		return nil, err
	}
	var others []runner.ParentStatus
	for _, pa := range all {
		if mine(pa.Profile) {
			p.parents = append(p.parents, pa)
		} else {
			others = append(others, pa)
		}
	}
	if s := newServiceOps().find(); s != nil {
		if mine(s.Profile) {
			p.svc = s
		} else {
			p.other = s
		}
	}

	// The runner directory: the service's --dir, else the saved one, else
	// the default.
	switch {
	case p.svc != nil && p.svc.Dir != "":
		p.dir = p.svc.Dir
	case prof != nil && prof.Runner != nil && len(prof.Runner.Flags["dir"]) > 0:
		p.dir = prof.Runner.Flags["dir"][0]
	default:
		p.dir, _ = runner.DefaultDir()
	}
	if strings.HasPrefix(p.dir, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			p.dir = filepath.Join(h, p.dir[2:])
		}
	}
	if purge {
		p.keepDir = purgeRefusal(p.dir, others)
		if p.keepDir == "" {
			p.dirty = dirtyWorktrees(p.dir)
		}
	}

	if prof != nil {
		p.webURL = prof.URL
	}
	cl, r, err := a.client(&flags{profile: &name})
	switch {
	case errors.Is(err, config.ErrNotConfigured):
		p.serverNote = fmt.Sprintf("profile %q has no key here, so there is no runner key to revoke on Agora", name)
		return p, nil
	case err != nil:
		return nil, err
	}
	p.cl, p.resolved, p.webURL = cl, r, r.URL
	var res runnerRemoval
	_, err = cl.JSON(a.ctx, http.MethodGet, "/api/v1/runner/self", nil, &res)
	switch {
	case err == nil:
		p.res = &res
		if !p.serverWork() {
			p.serverNote = "Agora has no runner on this profile's key, and the key is not a runner key: nothing to revoke there"
		}
	case client.IsStatus(err, http.StatusUnauthorized):
		p.serverNote = "Agora no longer accepts this profile's key (revoked before?), so there is nothing to revoke there"
	case client.IsStatus(err, http.StatusForbidden):
		p.serverNote = "this profile's key is not a runner key, so it is not revoked; remove the runner on " + r.URL + "/agents/runners if it is listed"
	case client.IsStatus(err, http.StatusNotFound):
		p.serverNote = "Agora has no runner on this profile's key, which is not a runner key (or Agora is too old to disconnect one): nothing to revoke there; check " + r.URL + "/agents/runners"
	default:
		p.serverErr = err
	}
	return p, nil
}

// purgeRefusal says why --purge keeps dir, or "".
func purgeRefusal(dir string, others []runner.ParentStatus) string {
	home, _ := os.UserHomeDir()
	clean := filepath.Clean(dir)
	if dir == "" || !filepath.IsAbs(dir) || clean == "/" || clean == filepath.Clean(home) {
		return "it is not a runner directory kolo may delete"
	}
	if len(others) > 0 {
		var ps []string
		for _, o := range others {
			ps = append(ps, orDefault(o.Profile, "default"))
		}
		return "another runner on this computer (profile " + strings.Join(ps, ", ") + ") may use it"
	}
	return ""
}

// dirtyWorktrees lists the git checkouts under dir with uncommitted work.
func dirtyWorktrees(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && path != dir {
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			if rel, _ := filepath.Rel(dir, path); strings.Count(rel, string(filepath.Separator)) >= 5 {
				return filepath.SkipDir
			}
			if _, err := os.Lstat(filepath.Join(path, ".git")); err == nil {
				if gitDirty(path) {
					out = append(out, path)
				}
			}
		}
		return nil
	})
	return out
}

func keyStoreName(kind string) string {
	if kind == "keychain" {
		return "Keychain"
	}
	return "key store"
}

// printDisconnectPlan lists what will be done and what is already gone. It
// reports false when there is nothing to do.
func printDisconnectPlan(a *app, p *disconnectPlan, limit time.Duration) bool {
	var todo, server, gone []string
	if len(p.parents) == 0 {
		gone = append(gone, "no kolo runner is running here for this profile")
	}
	for _, pa := range p.parents {
		n := 0
		for _, w := range pa.Workers {
			n += len(w.Runs)
		}
		line := fmt.Sprintf("stop kolo runner %s(pid %d)", nameOf(pa), pa.Pid)
		switch {
		case n == 0:
			line += ": no runs in progress"
		case limit == 0:
			line += fmt.Sprintf(": its %d run(s) in progress are stopped at once (--now)", n)
		default:
			line += fmt.Sprintf(": it claims nothing more, and its %d run(s) in progress may finish for up to %s; any still going then are stopped", n, durText(limit.String()))
		}
		if !pa.Stoppable {
			line += " (a runner from an older kolo keeps claiming while kolo waits for its runs to end)"
		}
		todo = append(todo, line)
	}
	if p.svc != nil {
		todo = append(todo, "stop and remove the runner service, so it does not start again: "+p.svc.describe())
	} else {
		gone = append(gone, "no runner service for this profile is installed")
	}
	if p.other != nil {
		gone = append(gone, "the runner service here runs profile "+orDefault(p.other.Profile, "default")+"; it is left alone")
	}
	switch {
	case p.serverErr != nil:
		server = append(server, fmt.Sprintf("can't reach Agora (%v): the key can't be revoked from here; revoke it on the web (%s)", p.serverErr, webRevokeHint(p)))
	case p.serverWork():
		r := p.res
		if r.Removed {
			server = append(server, fmt.Sprintf("forget the runner %s: it leaves Run your agents", orDefault(r.Name, "of this computer")))
		}
		if r.RunnerKey {
			server = append(server, fmt.Sprintf("revoke its runner key %q", r.KeyLabel))
		} else {
			server = append(server, fmt.Sprintf("keep the key %q: it is not a runner key, so it is never revoked here; revoke it under Settings → API keys if you no longer use it", r.KeyLabel))
		}
		if len(r.Unpinned) > 0 {
			server = append(server, "unpin @"+strings.Join(r.Unpinned, ", @")+": they run on any of your runners")
		}
		if len(r.Tasks) > 0 {
			var ts []string
			for _, t := range r.Tasks {
				ts = append(ts, fmt.Sprintf("%s (%s)", t.Title, shortID(t.ID)))
			}
			server = append(server, fmt.Sprintf("%d pipeline task(s) had their worktree here and start again on another runner: %s", len(r.Tasks), strings.Join(ts, "; ")))
		}
	case p.serverNote != "":
		gone = append(gone, p.serverNote)
	}
	if p.exists {
		todo = append(todo, fmt.Sprintf("delete profile %s and its key from this computer's %s", p.profile, p.keyStore))
	} else {
		gone = append(gone, fmt.Sprintf("no profile %s is saved here", p.profile))
	}
	_, dirErr := os.Stat(p.dir)
	switch {
	case p.purge && dirErr != nil:
		gone = append(gone, "the runner directory "+tildePath(p.dir)+" is not there")
	case p.purge && p.keepDir != "":
		todo = append(todo, "keep the runner directory "+tildePath(p.dir)+": "+p.keepDir)
	case p.purge:
		line := "delete the runner directory " + tildePath(p.dir) + " (state, scratch folders, task files, agent worktrees)"
		if len(p.dirty) > 0 {
			line += "; these agent worktrees have uncommitted work, which is lost: " + strings.Join(tildePaths(p.dirty), ", ")
		}
		todo = append(todo, line)
	}

	if len(todo) == 0 && len(server) == 0 {
		a.printf("Nothing to do for profile %q:\n", p.profile)
		for _, g := range gone {
			a.printf("  - %s\n", g)
		}
		return false
	}
	where := ""
	if p.webURL != "" {
		where = ", " + p.webURL
	}
	a.printf("kolo runner disconnect (profile %s%s)\n", p.profile, where)
	if len(todo) > 0 {
		a.printf("\nOn this computer:\n")
		for _, t := range todo {
			a.printf("  - %s\n", t)
		}
	}
	if len(server) > 0 {
		a.printf("\nOn Agora:\n")
		for _, s := range server {
			a.printf("  - %s\n", s)
		}
	}
	if len(gone) > 0 {
		a.printf("\nAlready gone, or left alone:\n")
		for _, g := range gone {
			a.printf("  - %s\n", g)
		}
	}
	a.printf("\nLeft alone: kolo itself, other profiles, the kolo daemon service, broker approvals, kolo mcp setup and the Agora skill")
	if !p.purge {
		a.printf(", and the runner directory %s (--purge deletes it)", tildePath(p.dir))
	}
	a.printf(".\n")
	return true
}

func tildePaths(ps []string) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = tildePath(p)
	}
	return out
}

func webRevokeHint(p *disconnectPlan) string {
	if p.webURL == "" {
		return "Run your agents → Remove, or kolo runner remove from another computer"
	}
	return p.webURL + "/agents/runners → Remove, or kolo runner remove from another computer"
}

func doDisconnect(a *app, p *disconnectPlan, limit time.Duration) error {
	var errs []string
	fail := func(what string, err error) {
		errs = append(errs, what+": "+err.Error())
		a.errf("kolo: %s: %v\n", what, err)
	}
	// 1. Let the runs finish (or stop them), leaving the runner idle.
	if len(p.parents) > 0 {
		drainRunners(a, p, limit)
	}
	// 2. Remove the service, which stops the runner, and stop one started
	// by hand. Nothing uses the key after this.
	if p.svc != nil {
		if err := newServiceOps().remove(p.svc); err != nil {
			fail("removing the runner service", err)
		} else {
			a.printf("Removed %s.\n", p.svc.describe())
		}
	}
	if len(p.parents) > 0 {
		if err := stopLeftovers(a, p); err != nil {
			fail("stopping the runner", err)
		}
	}
	// 3. Revoke the runner's own key.
	if p.serverErr != nil || (p.cl != nil && p.serverWork()) {
		var res runnerRemoval
		_, err := p.cl.JSON(a.ctx, http.MethodDelete, "/api/v1/runner/self", nil, &res)
		switch {
		case err == nil:
			if res.Removed {
				a.printf("Agora forgot the runner %s.\n", orDefault(res.Name, "of this computer"))
			}
			if len(res.Unpinned) > 0 {
				a.printf("Unpinned @%s: they run on any of your runners.\n", strings.Join(res.Unpinned, ", @"))
			}
			if res.RunnerKey && res.KeyRevoked {
				a.printf("Revoked the runner key %q.\n", res.KeyLabel)
			} else if !res.RunnerKey {
				a.printf("Kept the key %q: it is not a runner key. Revoke it under Settings → API keys if you no longer use it.\n", res.KeyLabel)
			}
		case client.IsStatus(err, http.StatusUnauthorized):
			a.printf("Agora no longer accepts the key: nothing to revoke.\n")
		default:
			a.printf("Could not reach Agora (%v): the runner key is still valid there. Revoke it on the web: %s.\n", err, webRevokeHint(p))
		}
	}
	// 4. The profile and its key.
	if p.exists {
		if err := deleteProfile(a, p.profile); err != nil {
			fail("deleting profile "+p.profile, err)
		} else {
			a.printf("Deleted profile %s and its key from this computer's %s.\n", p.profile, p.keyStore)
		}
	}
	// 5. The runner directory.
	if p.purge && p.keepDir == "" {
		if _, err := os.Stat(p.dir); err == nil {
			if err := os.RemoveAll(p.dir); err != nil {
				fail("deleting "+tildePath(p.dir), err)
			} else {
				a.printf("Deleted %s.\n", tildePath(p.dir))
			}
		}
	} else if p.purge {
		a.printf("Kept %s: %s.\n", tildePath(p.dir), p.keepDir)
	} else if _, err := os.Stat(p.dir); err == nil {
		a.printf("Kept the runner directory %s (kolo runner disconnect --purge, or rm -rf, deletes it).\n", tildePath(p.dir))
	}
	if len(errs) > 0 {
		return fmt.Errorf("not everything was done (running this again retries the rest): %s", strings.Join(errs, "; "))
	}
	a.printf("Disconnected. kolo is still installed; to connect this computer again: kolo connect %s\n", orDefault(p.webURL, "URL"))
	return nil
}

// deleteProfile is kolo config delete --profile name.
func deleteProfile(a *app, name string) error {
	st, err := a.openStore()
	if err != nil {
		return err
	}
	file, err := st.Load()
	if err != nil {
		return err
	}
	delete(file.Profiles, name)
	if file.Default == name {
		file.Default = ""
	}
	if err := st.Keys.Delete(name); err != nil {
		return err
	}
	return st.Save(file)
}

// livePids returns the plan's runner parents that still run, as they are
// now.
func livePids(p *disconnectPlan) map[int]runner.ParentStatus {
	out := map[int]runner.ParentStatus{}
	all, err := runnerParents()
	if err != nil {
		return out
	}
	for _, pa := range all {
		for _, want := range p.parents {
			if pa.Pid == want.Pid {
				out[pa.Pid] = pa
			}
		}
	}
	return out
}

// drainRunners asks each runner to drain (SIGUSR2: it claims nothing more,
// and its workers exit once their runs end) and waits up to limit for
// that; then, or at once with limit 0, it stops the runs still going
// (SIGUSR2 again). A runner from before 0088 can't drain on request: kolo
// waits for it to have no runs, and the service stop ends it.
func drainRunners(a *app, p *disconnectPlan, limit time.Duration) {
	runs := p.runs()
	for _, pa := range p.parents {
		if pa.Stoppable {
			if err := signalPid(pa.Pid, syscall.SIGUSR2); err != nil {
				a.errf("kolo: asking runner %d to stop: %v\n", pa.Pid, err)
			}
		}
	}
	if len(runs) > 0 && limit > 0 {
		a.printf("Waiting up to %s for %d run(s) in progress to finish:\n", durText(limit.String()), len(runs))
		printRuns(a, runs)
	}
	idle := func() (bool, []runner.RunInfo) {
		var left []runner.RunInfo
		busy := false
		for _, pa := range livePids(p) {
			for _, w := range pa.Workers {
				left = append(left, w.Runs...)
			}
			if pa.Stoppable && len(pa.Workers) > 0 {
				busy = true
			}
		}
		return len(left) == 0 && !busy, left
	}
	if waitFor(a, limit, func() bool { ok, _ := idle(); return ok }) {
		if len(runs) > 0 {
			a.printf("Every run finished.\n")
		}
		return
	}
	_, left := idle()
	if len(left) > 0 {
		if limit > 0 {
			a.printf("Still going after %s; stopping these runs (Agora shows them as failed):\n", durText(limit.String()))
		} else {
			a.printf("Stopping these runs now (--now; Agora shows them as failed):\n")
		}
		printRuns(a, left)
	}
	// Stop the workers: a second SIGUSR2, once the parent took the first.
	for pid, pa := range livePids(p) {
		if !pa.Stoppable {
			continue
		}
		waitFor(a, 10*time.Second, func() bool { return livePids(p)[pid].Stopping })
		if err := signalPid(pid, syscall.SIGUSR2); err != nil {
			a.errf("kolo: stopping runner %d's runs: %v\n", pid, err)
		}
	}
	waitFor(a, disconnectStopWait, func() bool {
		for _, pa := range livePids(p) {
			if pa.Stoppable && len(pa.Workers) > 0 {
				return false
			}
		}
		return true
	})
}

// waitFor polls ok until it holds (true) or limit passes (false).
func waitFor(a *app, limit time.Duration, ok func() bool) bool {
	deadline := time.Now().Add(limit)
	for {
		if ok() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		select {
		case <-a.ctx.Done():
			return false
		case <-time.After(disconnectPoll):
		}
	}
}

func printRuns(a *app, runs []runner.RunInfo) {
	slices.SortFunc(runs, func(x, y runner.RunInfo) int { return strings.Compare(x.ID, y.ID) })
	for _, r := range runs {
		a.printf("  run %s  @%s in #%s\n", shortID(r.ID), r.Agent, r.Room)
	}
}

// stopLeftovers stops the runners still running (one started by hand, or
// one its service manager did not stop) with SIGTERM, and waits for them.
func stopLeftovers(a *app, p *disconnectPlan) error {
	live := livePids(p)
	for pid, pa := range live {
		if err := signalPid(pid, syscall.SIGTERM); err != nil {
			return fmt.Errorf("stopping runner %d: %w", pid, err)
		}
		a.printf("Stopping kolo runner %s(pid %d).\n", nameOf(pa), pid)
	}
	if !waitFor(a, disconnectStopWait, func() bool { return len(livePids(p)) == 0 }) {
		return fmt.Errorf("the runner is still running after %s; stop it by hand (kill %s)", disconnectStopWait, pidList(livePids(p)))
	}
	a.printf("The runner has stopped.\n")
	return nil
}

func pidList(m map[int]runner.ParentStatus) string {
	var out []string
	for pid := range m {
		out = append(out, strconv.Itoa(pid))
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// startDisconnect runs kolo runner disconnect for profile when Agora says
// the runner was removed (0088), in a process that outlives the worker and
// the service: on Linux in a transient systemd unit of its own when it can,
// since stopping kolo-runner.service stops every process in it.
var startDisconnect = func(logf func(string, ...any), profile string) {
	exe, err := update.Executable()
	if err != nil {
		logf("removed by Agora, but kolo can't find itself to disconnect: %v", err)
		return
	}
	args := []string{"--profile", profile, "runner", "disconnect", "--yes"}
	var cmd *exec.Cmd
	if sr, err := exec.LookPath("systemd-run"); err == nil && runtime.GOOS == "linux" {
		cmd = exec.Command(sr, append([]string{"--user", "--collect", "--quiet", "--unit", "kolo-runner-disconnect-" + strconv.Itoa(os.Getpid()), exe}, args...)...)
	} else {
		cmd = exec.Command(exe, args...)
		detach(cmd)
	}
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		logf("removed by Agora, but kolo runner disconnect did not start: %v", err)
		return
	}
	logf("started kolo runner disconnect (pid %d) for profile %s", cmd.Process.Pid, profile)
	go func() { _ = cmd.Wait() }()
}

// --- kolo runner list and kolo runner remove ---

// listedRunner is a runner in GET /api/v1/agents/runtimes.
type listedRunner struct {
	KeyID    string    `json:"key_id"`
	Name     string    `json:"name"`
	Hostname string    `json:"hostname"`
	Version  string    `json:"version"`
	KeyLabel string    `json:"key_label"`
	SeenAt   time.Time `json:"seen_at"`
	Online   bool      `json:"online"`
	Agents   []string  `json:"agents"`
}

func (r listedRunner) name() string { return orDefault(r.Name, r.Hostname) }

func listRunners(a *app, f *flags) ([]listedRunner, *config.Resolved, *client.Client, error) {
	cl, res, err := a.client(f)
	if err != nil {
		return nil, nil, nil, err
	}
	var out struct {
		Runners []listedRunner `json:"runners"`
	}
	if _, err := cl.JSON(a.ctx, http.MethodGet, "/api/v1/agents/runtimes", nil, &out); err != nil {
		return nil, nil, nil, err
	}
	return out.Runners, res, cl, nil
}

func runnerList(a *app, args []string) error {
	f := newFlags("runner list")
	asJSON := f.Bool("json", false, "print JSON")
	if pos, err := f.parse(args); err != nil {
		return subHelp(a, err, helpRunnerList)
	} else if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	rs, _, _, err := listRunners(a, f)
	if err != nil {
		return err
	}
	if *asJSON {
		if rs == nil {
			rs = []listedRunner{}
		}
		b, _ := json.Marshal(map[string]any{"runners": rs})
		return a.printJSON(b)
	}
	if len(rs) == 0 {
		a.printf("You have no runners. Connect a computer with kolo connect URL.\n")
		return nil
	}
	now := time.Now()
	for _, r := range rs {
		state := "online"
		if !r.Online {
			state = "offline, last seen " + now.Sub(r.SeenAt).Round(time.Minute).String() + " ago"
		}
		a.printf("%s  %s  %s  kolo %s  key %s  id %s\n", r.name(), orDefault(r.Hostname, "-"), state, orDefault(r.Version, "?"), r.KeyLabel, r.KeyID)
		if len(r.Agents) > 0 {
			a.printf("  pinned here: @%s\n", strings.Join(r.Agents, ", @"))
		}
	}
	return nil
}

func runnerRemove(a *app, args []string) error {
	f := newFlags("runner remove")
	yes := f.Bool("yes", false, "do not ask for confirmation")
	pos, err := f.parse(args)
	if err != nil {
		return subHelp(a, err, helpRunnerRemove)
	}
	if len(pos) != 1 {
		return usagef("name the runner to remove (kolo runner list shows them); on the runner's own computer, use kolo runner disconnect")
	}
	ref := strings.TrimSpace(pos[0])
	rs, _, cl, err := listRunners(a, f)
	if err != nil {
		return err
	}
	var match []listedRunner
	for _, r := range rs {
		if r.KeyID == ref || strings.EqualFold(r.Name, ref) || strings.EqualFold(r.Hostname, ref) {
			match = append(match, r)
		}
	}
	switch {
	case len(match) == 0:
		var names []string
		for _, r := range rs {
			names = append(names, r.name())
		}
		if len(names) == 0 {
			return fmt.Errorf("you have no runner called %s (you have no runners)", ref)
		}
		return fmt.Errorf("you have no runner called %s (yours: %s)", ref, strings.Join(names, ", "))
	case len(match) > 1:
		return fmt.Errorf("more than one of your runners is called %s; give its id (kolo runner list)", ref)
	}
	r := match[0]
	if !*yes {
		what := "it is offline, so Agora forgets it and revokes its runner key now"
		if r.Online {
			what = "it is online, so it is told to remove itself: it finishes its runs, unloads its service, revokes its own key and deletes its profile"
		}
		a.printf("Remove runner %s (%s, key %s)? %s. [y/N] ", r.name(), orDefault(r.Hostname, "-"), r.KeyLabel, what)
		line, _ := bufio.NewReader(a.stdin).ReadString('\n')
		if l := strings.ToLower(strings.TrimSpace(line)); l != "y" && l != "yes" {
			a.printf("\n")
			return errors.New("not confirmed; nothing was changed (--yes skips the question)")
		}
	}
	var res runnerRemoval
	if _, err := cl.JSON(a.ctx, http.MethodDelete, "/api/v1/runners/"+client.Esc(r.KeyID), nil, &res); err != nil {
		return err
	}
	switch {
	case res.Pending:
		a.printf("Runner %s is online: it was told to remove itself at its next heartbeat (within a minute). It claims nothing more meanwhile.\n", r.name())
	case res.RunnerKey:
		a.printf("Removed runner %s and revoked its runner key %q.\n", r.name(), res.KeyLabel)
	default:
		a.printf("Removed runner %s. Its key %q is not a runner key, so it still works: revoke it under Settings → API keys if you no longer use it.\n", r.name(), res.KeyLabel)
	}
	if len(res.Unpinned) > 0 {
		a.printf("Unpinned @%s: they run on any of your runners.\n", strings.Join(res.Unpinned, ", @"))
	}
	return nil
}
