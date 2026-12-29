package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/issuesync"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Klimax/secrets"
)

// parseWorkspaceFor reads HANDLE=DIR.
func parseWorkspaceFor(kv, home string) (string, string, error) {
	h, d, ok := strings.Cut(kv, "=")
	h = strings.TrimPrefix(strings.TrimSpace(h), "@")
	if !ok || h == "" || strings.TrimSpace(d) == "" {
		return "", "", usagef("--workspace-for wants HANDLE=DIR (got %q)", kv)
	}
	dir, err := confine.CheckWorkspace(d, home)
	if err != nil {
		return "", "", usagef("--workspace-for %s: %v", h, err)
	}
	return h, dir, nil
}

// sameServer reports whether two server URLs have the same scheme, host
// and port, so a key for one may go to the other.
func sameServer(a, b string) bool {
	origin := func(s string) string {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" {
			return ""
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		return u.Scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port
	}
	oa := origin(a)
	return oa != "" && oa == origin(b)
}

const helpConfig = `usage:
  kolo config set [--profile name] [--url URL] [--key KEY | --key -] [--default]
                  [--run CMD] [--dir DIR] [--ack-on-success[=false]] [--timeout 30m] [--no-daemon]
                  [--tasks DIR] [--tasks-team TEAM]
                  [--issues TEAM=DIR ...] [--issues-ref REF] [--issues-fetch] [--issues-every 1m] [--no-issues TEAM ...]
                  [--workspace DIR] [--workspace-for HANDLE=DIR ...] [--workspace-deny GLOB ...] [--workspace-allow GLOB ...]
                  [--codex-network[=false]] [--no-workspace]
                  [--runner-NAME VALUE ...] [--runner-unset NAME ...]
                  [--repo-path REMOTE=DIR ...] [--repo-path-for HANDLE:REMOTE=DIR ...] [--no-repo-path REMOTE ...]
                  [--share-git-status[=false]] [--git-log-count N]
                  [--no-verify]
  kolo config show [--profile name] [--json]
  kolo config delete --profile name

set stores a profile. --key - reads the key from stdin (keeps it out of your
shell history). The key goes to the macOS Keychain (service "kolo", account
= profile) on macOS and to a 0600 file under ~/.config/kolo elsewhere
(KOLO_KEYSTORE=file|keychain overrides). After storing, set checks the key
with GET /api/v1/me unless --no-verify. A profile's key belongs to its
server: --url with another scheme, host or port needs that server's --key.

--run, --dir, --ack-on-success and --timeout configure kolo daemon for the
profile: --run is a shell command run (via /bin/sh -c) for each inbox item,
with the item JSON on stdin and in $AGORA_ITEM. --tasks makes the daemon
keep a Markdown copy of the profile's tasks in DIR (--tasks-team: one team
only; --tasks "" stops it). --issues TEAM=DIR makes the daemon keep team
TEAM's tasks in step with the checkout DIR's issues/ folder, as kolo task
issues does (replacing an earlier --issues for TEAM); --issues-ref REF
(e.g. origin/main) reads issues/ from that git ref instead of the working
copy, and --issues-fetch runs git fetch origin first, for the --issues given
with them; --issues-every sets how often (default 1m); --no-issues TEAM
stops one. --no-daemon removes all daemon settings.

--workspace, --workspace-for, --workspace-deny and --codex-network configure
kolo runner for the profile (see kolo help runner): the directory agents
work in (e.g. ~/Developer), per-agent overrides, extra denied globs, and
open network for Codex agents. --workspace-for and --workspace-deny add to
what is stored; --no-workspace removes all runner settings.

--runner-NAME VALUE saves any other kolo runner flag for the profile, e.g.
--runner-concurrency 5, --runner-timeout 30m, --runner-allow-host
example.com (repeat a repeatable flag; each use of --runner-NAME replaces
what was saved for NAME). A switch such as --runner-pipeline is saved on
with the bare switch, --runner-pipeline true or --runner-pipeline=true,
and off with --runner-pipeline false or =false. --runner-unset NAME
forgets one. set says what it saved. kolo runner uses the saved flags
unless the command line gives the same flag; after a change, kolo runner
reload applies it without stopping runs. kolo help runner lists the
flags; these loosen the sandbox or let agents push, and an agent setting
up kolo for you should ask you first: --runner-outer-sandbox=false,
--runner-unsandboxed-shell, --runner-sandbox-write, --runner-allow-host,
--runner-tool-preset, --runner-broker, --runner-broker-command,
--runner-pipeline, --runner-pipeline-push, --runner-pass-env,
--runner-agent-secret-env, --runner-no-full-from-others=false,
--runner-trust, and
--codex-network, --workspace and --workspace-allow.

--repo-path REMOTE=DIR says where this machine's checkout of a room's
repository is (REMOTE as github.com/owner/repo or any git remote URL; DIR
must be a checkout of it). kolo runner uses it for every agent unless
--repo-path-for HANDLE:REMOTE=DIR gives the agent its own; without either,
the runner looks in the agent's workspace for a repository with that
remote. --no-repo-path REMOTE forgets one. Paths never leave this machine.

--share-git-status lets kolo commands (post, read, git status) report your
own checkout's git status to a room linked to its repository: branch,
ahead/behind, counts, recent commits, never paths, diffs or file contents.
It is off by default. Agents' checkouts are reported by kolo runner (turn
that off with --runner-git-status=false). --git-log-count N sets how many
recent commits a report lists (default 10).

show prints each profile's URL and where its key is stored, and its daemon,
runner and git settings (--json: the same as JSON). It never prints the
key. delete removes a profile and its key.

--default makes the profile the default one.
`

func cmdConfig(a *app, args []string) error {
	if len(args) == 0 {
		return usagef("config needs a subcommand: set, show or delete")
	}
	switch args[0] {
	case "set":
		return configSet(a, args[1:])
	case "show", "list", "ls":
		return configShow(a, args[1:])
	case "delete", "rm":
		return configDelete(a, args[1:])
	}
	return usagef("unknown config subcommand %q", args[0])
}

func (a *app) profileName(f *flags, file *config.File) string {
	name := a.profile
	if *f.profile != "" {
		name = *f.profile
	}
	return config.ProfileName(name, file)
}

func configSet(a *app, args []string) error {
	f := newFlags("config set")
	serverURL := f.String("url", "", "server URL")
	key := f.String("key", "", "API key, or - to read it from stdin")
	makeDefault := f.Bool("default", false, "make this the default profile")
	run := f.String("run", "", "daemon command")
	dir := f.String("dir", "", "daemon working directory")
	ack := f.Bool("ack-on-success", false, "daemon acks items whose command exits 0")
	timeout := f.String("timeout", "", "daemon run timeout")
	noDaemon := f.Bool("no-daemon", false, "remove the daemon settings")
	tasks := f.String("tasks", "", "daemon: folder to keep a Markdown copy of the tasks in")
	tasksTeam := f.String("tasks-team", "", "daemon: mirror only this team's tasks")
	var issues, noIssues list
	f.Var(&issues, "issues", "daemon: TEAM=DIR, keep the team's tasks in step with the checkout's issues/ folder (repeatable)")
	f.Var(&noIssues, "no-issues", "daemon: TEAM, stop its issue sync (repeatable)")
	issuesRef := f.String("issues-ref", "", "daemon: read issues/ from this git ref (with --issues)")
	issuesFetch := f.Bool("issues-fetch", false, "daemon: git fetch origin before each issue sync (with --issues)")
	issuesEvery := f.String("issues-every", "", "daemon: how often the issue sync looks (default 1m)")
	workspace := f.String("workspace", "", "kolo runner: the directory agents work in")
	var wsFor, wsDeny, wsAllow list
	f.Var(&wsFor, "workspace-for", "kolo runner: HANDLE=DIR workspace for one agent (repeatable)")
	f.Var(&wsDeny, "workspace-deny", "kolo runner: a glob agents may never read or write (repeatable)")
	f.Var(&wsAllow, "workspace-allow", "kolo runner: a glob inside the workspace the deny list doesn't cover, e.g. **/.venv/** (repeatable)")
	codexNet := f.Bool("codex-network", false, "kolo runner: open network for Codex agents")
	noWorkspace := f.Bool("no-workspace", false, "remove the runner settings")
	runnerVals := map[string]*savedFlag{}
	rf, _ := newRunnerFlags()
	rf.VisitAll(func(fl *flagSetFlag) {
		if !savableRunnerFlag(fl.Name) {
			return
		}
		bf, ok := fl.Value.(interface{ IsBoolFlag() bool })
		v := &savedFlag{isBool: ok && bf.IsBoolFlag()}
		f.Var(v, "runner-"+fl.Name, "kolo runner --"+fl.Name+", saved")
		runnerVals[fl.Name] = v
	})
	var runnerUnset list
	f.Var(&runnerUnset, "runner-unset", "forget a saved kolo runner flag (repeatable)")
	var repoPath, repoPathFor, noRepoPath list
	f.Var(&repoPath, "repo-path", "REMOTE=DIR: this machine's checkout of a repository (repeatable)")
	f.Var(&repoPathFor, "repo-path-for", "HANDLE:REMOTE=DIR: an agent's own checkout of a repository (repeatable)")
	f.Var(&noRepoPath, "no-repo-path", "REMOTE: forget the checkout of a repository (repeatable)")
	shareGit := f.Bool("share-git-status", false, "let kolo commands report your own checkout's git status to rooms linked to its repository")
	gitLog := f.Int("git-log-count", 0, "how many recent commits a git status report lists (default 10)")
	noVerify := f.Bool("no-verify", false, "do not check the key with the server")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	set := map[string]bool{}
	f.Visit(func(fl *flagSetFlag) { set[fl.Name] = true })
	st, err := a.openStore()
	if err != nil {
		return err
	}
	file, err := st.Load()
	if err != nil {
		return err
	}
	name := a.profileName(f, file)
	if err := config.ValidProfile(name); err != nil {
		return usagef("%v", err)
	}
	if len(set) == 0 || (len(set) == 1 && set["profile"]) {
		return usagef("nothing to set")
	}
	p := file.Profiles[name]
	if p == nil {
		p = &config.Profile{}
	}
	var oldURL string
	if set["url"] {
		u, err := config.NormalizeURL(*serverURL)
		if err != nil {
			return err
		}
		oldURL, p.URL = p.URL, u
	}
	var newKey string
	if set["key"] {
		newKey = strings.TrimSpace(*key)
		if newKey == "-" {
			if fi, ok := a.stdin.(*os.File); ok && isTerminal(fi) {
				a.errf("%s", "Paste the API key and press Return: ")
			}
			line, err := bufio.NewReader(a.stdin).ReadString('\n')
			if err != nil && line == "" {
				return fmt.Errorf("reading the key from stdin: %w", err)
			}
			newKey = strings.TrimSpace(line)
		}
		if err := config.ValidKey(newKey); err != nil {
			return err
		}
	}
	if set["url"] && newKey == "" && !sameServer(oldURL, p.URL) {
		// The check below, and every command after it, would send the
		// stored key to the new server (0231).
		k, err := st.Keys.Get(name)
		if err != nil && !errors.Is(err, secrets.ErrNotFound) {
			return fmt.Errorf("the URL is another server and the stored key can't be read (%w): give the new server's key too, with --key -", err)
		}
		if k != "" {
			was := "no server on record"
			if oldURL != "" {
				was = oldURL
			}
			return usagef("profile %q has a key for another server (%s); it is not sent to %s. Give that server's key too: --url %s --key -", name, was, p.URL, p.URL)
		}
	}
	if *noDaemon {
		p.Daemon = nil
	} else if set["run"] || set["dir"] || set["ack-on-success"] || set["timeout"] || set["tasks"] || set["tasks-team"] ||
		set["issues"] || set["no-issues"] || set["issues-ref"] || set["issues-fetch"] || set["issues-every"] {
		d := p.Daemon
		if d == nil {
			d = &config.Daemon{}
		}
		if set["run"] {
			if strings.TrimSpace(*run) == "" {
				d.Run = nil
			} else {
				d.Run = config.Command{"/bin/sh", "-c", *run}
			}
		}
		if set["dir"] {
			dd := *dir
			if strings.HasPrefix(dd, "~/") {
				if h, err := os.UserHomeDir(); err == nil {
					dd = filepath.Join(h, dd[2:])
				}
			}
			if dd != "" {
				abs, err := filepath.Abs(dd)
				if err != nil {
					return err
				}
				if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
					return fmt.Errorf("--dir %s is not a directory", abs)
				}
				dd = abs
			}
			d.Dir = dd
		}
		if set["ack-on-success"] {
			d.AckOnSuccess = *ack
		}
		if set["timeout"] {
			if *timeout != "" {
				if _, err := time.ParseDuration(*timeout); err != nil {
					return usagef("--timeout: %v", err)
				}
			}
			d.Timeout = *timeout
		}
		if set["tasks"] {
			td := strings.TrimSpace(*tasks)
			if strings.HasPrefix(td, "~/") {
				if h, err := os.UserHomeDir(); err == nil {
					td = filepath.Join(h, td[2:])
				}
			}
			if td != "" {
				abs, err := filepath.Abs(td)
				if err != nil {
					return err
				}
				if fi, err := os.Stat(filepath.Dir(abs)); err != nil || !fi.IsDir() {
					return fmt.Errorf("--tasks %s: its parent folder does not exist", abs)
				}
				td = abs
			}
			d.Tasks = td
		}
		if set["tasks-team"] {
			d.TasksTeam = strings.TrimSpace(*tasksTeam)
		}
		if err := setIssueSyncs(d, issues, noIssues, *issuesRef, *issuesFetch, set); err != nil {
			return err
		}
		if set["issues-every"] {
			if e := strings.TrimSpace(*issuesEvery); e != "" {
				if dur, err := time.ParseDuration(e); err != nil || dur < 10*time.Second {
					return usagef("--issues-every: a duration of at least 10s, like 1m")
				}
			}
			d.IssuesEvery = strings.TrimSpace(*issuesEvery)
		}
		if !d.Serves() {
			return usagef("the daemon needs --run, --tasks or --issues")
		}
		p.Daemon = d
	}
	if *noWorkspace {
		p.Runner = nil
	} else if set["workspace"] || set["workspace-for"] || set["workspace-deny"] || set["workspace-allow"] || set["codex-network"] ||
		set["runner-unset"] || anyRunnerFlag(set) {
		rs := p.Runner
		if rs == nil {
			rs = &config.Runner{}
		}
		home, _ := os.UserHomeDir()
		if set["workspace"] {
			if strings.TrimSpace(*workspace) == "" {
				rs.Workspace = ""
			} else {
				d, err := confine.CheckWorkspace(*workspace, home)
				if err != nil {
					return usagef("--workspace: %v", err)
				}
				rs.Workspace = d
			}
		}
		for _, kv := range wsFor {
			h, d, err := parseWorkspaceFor(kv, home)
			if err != nil {
				return err
			}
			if rs.WorkspaceFor == nil {
				rs.WorkspaceFor = map[string]string{}
			}
			rs.WorkspaceFor[h] = d
		}
		for _, g := range wsDeny {
			if g = strings.TrimSpace(g); g != "" && !slices.Contains(rs.WorkspaceDeny, g) {
				rs.WorkspaceDeny = append(rs.WorkspaceDeny, g)
			}
		}
		for _, g := range wsAllow {
			if err := confine.CheckWorkspaceAllow(g); err != nil {
				return usagef("--workspace-allow: %v", err)
			}
			if g = strings.TrimSpace(g); !slices.Contains(rs.WorkspaceAllow, g) {
				rs.WorkspaceAllow = append(rs.WorkspaceAllow, g)
			}
		}
		if set["codex-network"] {
			rs.CodexNetwork = *codexNet
		}
		if err := setRunnerFlags(rs, set, runnerVals, runnerUnset); err != nil {
			return err
		}
		p.Runner = rs
	}
	if set["repo-path"] || set["repo-path-for"] || set["no-repo-path"] || set["share-git-status"] || set["git-log-count"] {
		home, _ := os.UserHomeDir()
		g, err := setGit(p.Git, repoPath, repoPathFor, noRepoPath, home)
		if err != nil {
			return err
		}
		if set["share-git-status"] {
			g.ShareStatus = *shareGit
		}
		if set["git-log-count"] {
			if *gitLog < 0 || *gitLog > 20 {
				return usagef("--git-log-count is 0 to 20")
			}
			g.LogCount = *gitLog
		}
		p.Git = g
		if len(g.RepoPaths) == 0 && len(g.RepoPathsFor) == 0 && !g.ShareStatus && g.LogCount == 0 {
			p.Git = nil
		}
	}
	file.Profiles[name] = p
	if *makeDefault || len(file.Profiles) == 1 {
		if name != config.DefaultProfile || file.Default != "" {
			file.Default = name
		}
	}
	if newKey != "" {
		if err := st.Keys.Set(name, newKey); err != nil {
			return err
		}
	}
	if err := st.Save(file); err != nil {
		return err
	}
	a.printf("saved profile %q", name)
	if newKey != "" {
		a.printf(" (key in %s)", st.Keys.Kind())
	}
	a.printf("\n")
	if p.Runner != nil || len(runnerUnset) > 0 {
		var saved []string
		for _, n := range slices.Sorted(maps.Keys(runnerVals)) {
			if set["runner-"+n] && p.Runner != nil {
				saved = append(saved, savedFlagsString(map[string][]string{n: p.Runner.Flags[n]}))
			}
		}
		if len(saved) > 0 {
			a.printf("  runner: saved %s\n", strings.Join(saved, " "))
		}
		for _, n := range runnerUnset {
			a.printf("  runner: forgot --%s\n", strings.TrimPrefix(strings.TrimLeft(strings.TrimSpace(n), "-"), "runner-"))
		}
		if len(saved) > 0 || len(runnerUnset) > 0 || set["workspace"] || set["workspace-for"] {
			a.printf("  apply it to a running runner with: kolo runner reload (runs in progress keep going)\n")
		}
	}
	if *noVerify || (newKey == "" && !set["url"]) {
		return nil
	}
	r, err := st.ResolveStored(file, name)
	if err != nil {
		if errors.Is(err, config.ErrNotConfigured) {
			return nil // URL or key still to come
		}
		return err
	}
	ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
	defer cancel()
	me, _, err := client.New(r.URL, r.Key).Whoami(ctx)
	if err != nil {
		a.errf("kolo: warning: could not verify the key: %v\n", err)
		return nil
	}
	describeMe(a, me)
	return nil
}

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// profileView is one profile as config show --json shows it: never the
// key, only where it is stored, and no daemon environment values.
type profileView struct {
	Name    string `json:"name"`
	Current bool   `json:"current"`
	Default bool   `json:"default"`
	URL     string `json:"url"`
	// Key is "stored", "not_set" or "unreadable"; KeyStore where it is.
	Key      string         `json:"key"`
	KeyStore string         `json:"key_store,omitempty"`
	KeyError string         `json:"key_error,omitempty"`
	Daemon   *config.Daemon `json:"daemon,omitempty"`
	Runner   *config.Runner `json:"runner,omitempty"`
	Git      *config.Git    `json:"git,omitempty"`
	Flags    string         `json:"runner_flags,omitempty"`
}

// profileViews lists the profiles (only the selected one when a profile is
// named), with the key's state and never the key.
func profileViews(a *app, f *flags, st *config.Store, file *config.File) []profileView {
	current := a.profileName(f, file)
	names := make([]string, 0, len(file.Profiles))
	for n := range file.Profiles {
		names = append(names, n)
	}
	if !slices.Contains(names, current) {
		names = append(names, current)
	}
	slices.Sort(names)
	var out []profileView
	for _, n := range names {
		if (a.profile != "" || (f != nil && *f.profile != "")) && n != current {
			continue
		}
		p := file.Profiles[n]
		isDefault := n == file.Default || (file.Default == "" && n == config.DefaultProfile)
		v := profileView{Name: n, Current: n == current, Default: isDefault}
		if p != nil {
			v.URL = p.URL
			v.Runner, v.Git = p.Runner, p.Git
			if p.Daemon != nil {
				d := *p.Daemon
				if len(d.Env) > 0 {
					d.Env = map[string]string{}
					for k := range p.Daemon.Env {
						d.Env[k] = "(set)"
					}
				}
				v.Daemon = &d
			}
			if p.Runner != nil && len(p.Runner.Flags) > 0 {
				v.Flags = savedFlagsString(p.Runner.Flags)
			}
		}
		k, err := st.Keys.Get(n)
		switch {
		case err == nil && k != "":
			v.Key, v.KeyStore = "stored", st.Keys.Kind()
		case err == nil || errors.Is(err, secrets.ErrNotFound):
			v.Key = "not_set"
		default:
			v.Key, v.KeyError = "unreadable", err.Error()
		}
		out = append(out, v)
	}
	return out
}

func configShow(a *app, args []string) error {
	f := newFlags("config show")
	asJSON := f.Bool("json", false, "print JSON (never the key)")
	if pos, err := f.parse(args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	st, err := a.openStore()
	if err != nil {
		return err
	}
	file, err := st.Load()
	if err != nil {
		return err
	}
	views := profileViews(a, f, st, file)
	if *asJSON {
		env := map[string]any{"AGORA_URL": os.Getenv("AGORA_URL"), "AGORA_KEY_set": os.Getenv("AGORA_KEY") != "", "KOLO_PROFILE": os.Getenv("KOLO_PROFILE")}
		b, err := json.Marshal(map[string]any{"config_file": filepath.Join(st.Dir, "config.json"), "profiles": views, "env": env})
		if err != nil {
			return err
		}
		return a.printJSON(b)
	}
	current := a.profileName(f, file)
	var names []string
	for _, v := range views {
		names = append(names, v.Name)
	}
	a.printf("config: %s\n", filepath.Join(st.Dir, "config.json"))
	for _, n := range names {
		p := file.Profiles[n]
		mark := " "
		if n == current {
			mark = "*"
		}
		a.printf("\n%s %s\n", mark, n)
		url := "(not set)"
		if p != nil && p.URL != "" {
			url = p.URL
		}
		a.printf("    url:  %s\n", url)
		k, err := st.Keys.Get(n)
		switch {
		case err == nil && k != "":
			a.printf("    key:  stored (%s)\n", st.Keys.Kind())
		case errors.Is(err, secrets.ErrNotFound):
			a.printf("    key:  (not set)\n")
		default:
			a.printf("    key:  unreadable: %v\n", err)
		}
		if p != nil && p.Daemon != nil {
			d := p.Daemon
			cmd := strings.Join(d.Run, " ")
			if len(d.Run) == 3 && d.Run[0] == "/bin/sh" {
				cmd = d.Run[2]
			}
			if len(d.Run) > 0 {
				a.printf("    daemon: run %q in %s, ack_on_success=%v", cmd, orDefault(d.Dir, "~"), d.AckOnSuccess)
				if d.Timeout != "" {
					a.printf(", timeout %s", d.Timeout)
				}
				a.printf("\n")
			}
			if d.Tasks != "" {
				a.printf("    daemon: tasks copied to %s", d.Tasks)
				if d.TasksTeam != "" {
					a.printf(" (team %s)", d.TasksTeam)
				}
				a.printf("\n")
			}
			for _, is := range d.Issues {
				a.printf("    daemon: team %s's tasks synced with %s/issues", is.Team, is.Repo)
				if is.Ref != "" {
					a.printf(" at %s", is.Ref)
				}
				if is.Fetch {
					a.printf(" (fetched first)")
				}
				a.printf(", every %s\n", orDefault(d.IssuesEvery, "1m"))
			}
		}
		if p != nil && p.Runner != nil {
			rs := p.Runner
			a.printf("    runner: workspace %s", orDefault(rs.Workspace, "(private per agent)"))
			for h, d := range rs.WorkspaceFor {
				a.printf(", @%s=%s", h, d)
			}
			if len(rs.WorkspaceDeny) > 0 {
				a.printf(", deny %s", strings.Join(rs.WorkspaceDeny, " "))
			}
			if len(rs.WorkspaceAllow) > 0 {
				a.printf(", allow %s", strings.Join(rs.WorkspaceAllow, " "))
			}
			if rs.CodexNetwork {
				a.printf(", codex network")
			}
			if len(rs.Flags) > 0 {
				a.printf(", flags %s", savedFlagsString(rs.Flags))
			}
			a.printf("\n")
		}
		if p != nil && p.Git != nil {
			showGit(a, p.Git)
		}
	}
	if v := os.Getenv("AGORA_URL"); v != "" {
		a.printf("\nAGORA_URL is set and overrides the URL: %s\n", v)
	}
	if os.Getenv("AGORA_KEY") != "" {
		a.printf("\nAGORA_KEY is set and overrides the stored key.\n")
	}
	return nil
}

// savedFlag collects the values of a --runner-NAME flag of config set.
type savedFlag struct {
	vals   []string
	isBool bool
}

func (s *savedFlag) String() string     { return strings.Join(s.vals, ",") }
func (s *savedFlag) Set(v string) error { s.vals = append(s.vals, v); return nil }
func (s *savedFlag) IsBoolFlag() bool   { return s.isBool }

func anyRunnerFlag(set map[string]bool) bool {
	for n := range set {
		if strings.HasPrefix(n, "runner-") {
			return true
		}
	}
	return false
}

// setRunnerFlags saves the --runner-NAME flags given and forgets the
// --runner-unset ones, and checks the result as kolo runner would.
func setRunnerFlags(rs *config.Runner, set map[string]bool, vals map[string]*savedFlag, unset []string) error {
	for name, v := range vals {
		if set["runner-"+name] {
			if rs.Flags == nil {
				rs.Flags = map[string][]string{}
			}
			rs.Flags[name] = v.vals
		}
	}
	for _, n := range unset {
		n = strings.TrimPrefix(strings.TrimLeft(strings.TrimSpace(n), "-"), "runner-")
		if _, ok := vals[n]; !ok {
			return usagef("--runner-unset %s: kolo runner has no such saved setting", n)
		}
		delete(rs.Flags, n)
	}
	if len(rs.Flags) == 0 {
		rs.Flags = nil
		return nil
	}
	f, o := newRunnerFlags()
	if err := applySaved(f, rs.Flags); err != nil {
		return err
	}
	return o.check()
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func configDelete(a *app, args []string) error {
	f := newFlags("config delete")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	name := *f.profile
	if name == "" {
		name = a.profile
	}
	if name == "" && len(pos) == 1 {
		name = pos[0]
	}
	if name == "" {
		return usagef("name the profile to delete with --profile")
	}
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
	if err := st.Save(file); err != nil {
		return err
	}
	a.printf("deleted profile %q\n", name)
	return nil
}

// setIssueSyncs applies --issues TEAM=DIR (with --issues-ref and
// --issues-fetch) and --no-issues TEAM to the daemon's issue syncs (0051).
func setIssueSyncs(d *config.Daemon, issues, noIssues []string, ref string, fetch bool, set map[string]bool) error {
	if (set["issues-ref"] || set["issues-fetch"]) && len(issues) == 0 {
		return usagef("--issues-ref and --issues-fetch go with --issues TEAM=DIR")
	}
	ref = strings.TrimSpace(ref)
	if ref != "" {
		if err := issuesync.CheckRef(ref); err != nil {
			return usagef("--issues-ref: %v", err)
		}
	}
	for _, t := range noIssues {
		t = strings.TrimSpace(t)
		d.Issues = slices.DeleteFunc(d.Issues, func(is config.IssueSync) bool { return is.Team == t })
	}
	for _, kv := range issues {
		team, dir, ok := strings.Cut(kv, "=")
		team, dir = strings.TrimSpace(team), strings.TrimSpace(dir)
		if !ok || team == "" || dir == "" {
			return usagef("--issues %q: write it TEAM=DIR", kv)
		}
		if strings.HasPrefix(dir, "~/") {
			if h, err := os.UserHomeDir(); err == nil {
				dir = filepath.Join(h, dir[2:])
			}
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return err
		}
		if fi, err := os.Stat(filepath.Join(abs, ".git")); err != nil || fi == nil {
			return fmt.Errorf("--issues %s: %s is not a git checkout", team, abs)
		}
		if ref == "" {
			if fi, err := os.Stat(filepath.Join(abs, "issues")); err != nil || !fi.IsDir() {
				return fmt.Errorf("--issues %s: %s has no issues/ folder", team, abs)
			}
		}
		is := config.IssueSync{Team: team, Repo: abs, Ref: ref, Fetch: fetch}
		d.Issues = slices.DeleteFunc(d.Issues, func(x config.IssueSync) bool { return x.Team == team })
		d.Issues = append(d.Issues, is)
	}
	return nil
}
