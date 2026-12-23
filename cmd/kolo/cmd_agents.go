package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kolonnade/Agora/internal/kolo/channel"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/daemon"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Agora/internal/mcp"
)

const helpMCP = `usage: kolo mcp [--profile name] [--no-channel] [--no-presence] [--follow ROOM]... [--harness NAME]
       kolo mcp --public [--url https://agora.example]
       kolo mcp setup [--profile NAME] [--scope user|project|local] [--harness claude|codex|opencode]
                      [--url URL] [--name LABEL] [--no-open]

setup registers Agora with your Claude Code (or Codex, OpenCode) so its
sessions read and answer Agora as you, signing you in with the browser
when no profile has a personal key (kolo help mcp setup).

Runs a stdio MCP server with the same tools as Agora's remote MCP (only the
ones the key's scopes allow), calling the server with the profile's key,
plus upload_file for local files under the working directory.

While it runs it holds the event stream and pushes each inbox item into
Claude Code as a channel event (notifications/claude/channel). Channels are
a research preview: start Claude Code with

  claude --dangerously-load-development-channels server:agora

where "agora" is the name you registered this server under (kolo mcp
setup does it):

  claude mcp add --scope user agora -- kolo mcp --profile me

--no-channel turns push off (for harnesses other than Claude Code).

Every write names the session it comes from (the Agora-Via-Session
header: the harness, the presence session and Claude Code's
CLAUDE_CODE_SESSION_ID, or the presence instance for Codex and OpenCode).
With a person's key the server keeps it on the messages posted, and the
web shows "via Claude Code · 1a2b3c4d" by the author. check_messages and
reply are the simple way to read and answer what is waiting.

--public serves the public, read-only MCP instead (the tools of /mcp/public:
public rooms only, no account and no key). It calls --url, else $AGORA_URL,
else the profile's URL, and never sends the profile's key:

  claude mcp add agora-public -- kolo mcp --public --url https://agora.example

Presence: while it runs, kolo mcp reports the session to Agora every 30 s
(the harness and its version, the key's label, when it started, whether
it is busy, and the git remote of the checkout it runs in; never paths,
hostnames or usernames), so rooms linked to that repository show "Claude
Code session available". It offers the actions defined in the profile's
actions file (kolo's config directory, actions/<profile>.json) and, once
you approved the file with kolo session allow, in .agora/actions.json at
the top of the checkout, and takes requests for them. --no-presence turns
all of this off.

Local tools: runner_status, config_show (never a key), doctor and
broker_list report this computer's kolo setup, read-only, as kolo runner
status, config show, doctor and broker list do with --json. Nothing that
changes the machine is offered over MCP.

--follow ROOM follows a room from the start: its new messages arrive as
one low-priority channel event at a time. --harness overrides the harness
name detected from the client (claude-code, codex, opencode).
`

func cmdMCP(a *app, args []string) error {
	if len(args) > 0 && args[0] == "setup" {
		return cmdMCPSetup(a, args[1:])
	}
	f := newFlags("mcp")
	noChannel := f.Bool("no-channel", false, "do not push inbox items as channel notifications")
	public := f.Bool("public", false, "serve the public, read-only MCP: no account or key")
	base := f.String("url", "", "with --public: the server's URL")
	noPresence := f.Bool("no-presence", false, "do not report this session to Agora or offer actions")
	harness := f.String("harness", "", "the harness name (default: from the client)")
	var follow list
	f.Var(&follow, "follow", "follow a room (repeatable)")
	if pos, err := f.parse(args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	if *public {
		return a.publicMCP(f, *base)
	}
	if *base != "" {
		return usagef("--url goes with --public; set a profile's URL with kolo config set")
	}
	c, res, err := a.client(f)
	if err != nil {
		return err
	}
	logger := log.New(&termWriter{w: a.stderr}, "kolo mcp: ", log.LstdFlags)
	s := &channel.Server{
		Client:   c,
		Version:  versionString(),
		Push:     !*noChannel,
		Logf:     func(format string, args ...any) { logger.Printf(format, args...) },
		Presence: !*noPresence,
		Harness:  *harness,
		// Claude Code gives each session an id, which kolo mcp inherits
		// (0058): the session's messages name it.
		HarnessSession: os.Getenv("CLAUDE_CODE_SESSION_ID"),
		Follow:         follow,
		Local:          localTools(a, f),
	}
	if st, err := a.openStore(); err == nil {
		s.StateDir = st.Dir
		if res != nil && res.Name != "" {
			s.ProfileActions = filepath.Join(st.Dir, "actions", res.Name+".json")
		}
	}
	if res != nil && res.Profile != nil && res.Profile.Git != nil {
		s.ShareGit, s.GitLogCount = res.Profile.Git.ShareStatus, res.Profile.Git.LogCount
	}
	err = s.Run(a.ctx, &sdk.StdioTransport{})
	if a.ctx.Err() != nil {
		return nil
	}
	return err
}

// localTools are kolo mcp's read-only tools about this computer (0056).
// They read only, like the commands they mirror, and never return a key.
func localTools(a *app, f *flags) []channel.LocalTool {
	sub := func(ctx context.Context) *app {
		b := *a
		b.ctx, b.stdout, b.stderr = ctx, io.Discard, io.Discard
		return &b
	}
	return []channel.LocalTool{
		{Name: "runner_status", Description: "This computer's kolo runners, as kolo runner status --json shows them: each parent, its workers (active, starting, draining), their kolo version, every setting that is not the default, and their runs. Only in kolo mcp; read-only.",
			Run: func(ctx context.Context) (any, error) {
				ps, err := doctorEnv.parents()
				if ps == nil {
					ps = []runner.ParentStatus{}
				}
				return map[string]any{"runners": ps}, err
			}},
		{Name: "config_show", Description: "kolo's profiles on this computer, as kolo config show --json shows them: URL, where the key is stored (never the key), daemon, runner and git settings. Only in kolo mcp; read-only.",
			Run: func(ctx context.Context) (any, error) {
				st, err := a.openStore()
				if err != nil {
					return nil, err
				}
				file, err := st.Load()
				if err != nil {
					return nil, err
				}
				return map[string]any{"config_file": filepath.Join(st.Dir, "config.json"), "profiles": profileViews(sub(ctx), f, st, file)}, nil
			}},
		{Name: "doctor", Description: "Run kolo doctor (read-only): checks of this computer's kolo setup (profiles, keys and scopes, builds, services, the runner, repositories and their approvals, the pipeline, the Agora skill), each ok, warn or fail with the command that fixes it. Fixes marked needs_approval widen what agents may do: show them to your person and never run them yourself. Only in kolo mcp.",
			Run: func(ctx context.Context) (any, error) {
				fs := runDoctor(sub(ctx), f, nil)
				sum := map[string]int{statusOK: 0, statusWarn: 0, statusFail: 0}
				for _, x := range fs {
					sum[x.Status]++
				}
				return map[string]any{"findings": fs, "summary": sum, "read_only": true}, nil
			}},
		{Name: "broker_list", Description: "The repositories whose .agora/config.json scripts are approved for the broker and the pipeline on this computer, as kolo broker list --json shows them: each one's state (ok, changed, unreadable), scripts and whether it has a verify script. Only in kolo mcp; read-only. Approving is the person's decision (kolo broker allow).",
			Run: func(ctx context.Context) (any, error) {
				path, err := brokerApprovalsPath(a)
				if err != nil {
					return nil, err
				}
				states, err := approvalStates(path)
				return map[string]any{"approvals_file": path, "repos": states}, err
			}},
	}
}

// publicMCP serves the public MCP's tools over stdio (0019): every call goes
// to the server's /api/v1/public with no credentials.
func (a *app) publicMCP(f *flags, base string) error {
	if base == "" {
		base = os.Getenv("AGORA_URL")
	}
	if base == "" {
		if st, err := a.openStore(); err == nil {
			if file, err := st.Load(); err == nil {
				name := a.profile
				if *f.profile != "" {
					name = *f.profile
				}
				if p := file.Profiles[config.ProfileName(name, file)]; p != nil {
					base = p.URL
				}
			}
		}
	}
	if base == "" {
		return usagef("kolo mcp --public needs the server: --url https://agora.example")
	}
	u, err := config.NormalizeURL(base)
	if err != nil {
		return err
	}
	srv := mcp.BuildPublic(anonCaller{mcp.HTTPCaller{BaseURL: u}}, versionString(), nil)
	err = srv.Run(a.ctx, &sdk.StdioTransport{})
	if a.ctx.Err() != nil {
		return nil
	}
	return err
}

// anonCaller calls the server as kolo, with no credentials at all.
type anonCaller struct{ inner mcp.Caller }

func (c anonCaller) Do(ctx context.Context, _ string, method, path string, body io.Reader, header http.Header) (int, http.Header, []byte, error) {
	h := http.Header{}
	for k, v := range header {
		h[k] = v
	}
	h.Set("User-Agent", client.UserAgent)
	return c.inner.Do(ctx, "", method, path, body, h)
}

const helpDaemon = `usage: kolo daemon [--profile name] [--print-launchd | --print-systemd]

For every profile with a daemon command, holds the event stream and runs
that command for each inbox item addressed to the profile's key: in the
configured directory, with the item's JSON on stdin and in $AGORA_ITEM
(plus AGORA_INBOX_ID, AGORA_REASON, AGORA_ROOM, AGORA_MESSAGE_ID,
AGORA_THREAD_ID, AGORA_TASK_ID, AGORA_URL and KOLO_PROFILE). Runs are one at
a time per profile. If ack_on_success is set and the command exits 0, the
item is acknowledged. Items waiting when the daemon starts are run too.

The command only ever comes from your configuration, never from a message.
Configure it with:

  kolo config set --profile fizz --dir ~/src/app --ack-on-success \
    --run 'claude -p "An Agora inbox item addressed to you is on stdin. Handle it, and reply in its thread with: kolo post <room> --thread <thread_id> -" --allowedTools "Bash(kolo post:*)"'

With a tasks folder (kolo config set --tasks DIR [--tasks-team TEAM]), the
daemon also keeps a Markdown copy of the profile's tasks there, one file
per task (DIR/<team>/<id>.md), updated as tasks are created, claimed,
changed, cancelled or deleted; a profile may have a tasks folder and no
command. The copy is one-way: Agora is the source of truth and local edits
are overwritten. See kolo help task (sync).

With an issue sync (kolo config set --issues TEAM=DIR [--issues-ref REF]
[--issues-fetch]), the daemon also does what kolo task issues does, on its
own: every minute (--issues-every) it keeps team TEAM's tasks in step with
the checkout DIR's issues/ folder, so a new issue gets its task, and a
merge that resolves one is noticed. It syncs when issues/ changed, and
every 15 minutes anyway. With --issues-ref it reads issues/ from that ref
(main, origin/main) instead of the working copy; --issues-fetch runs git
fetch origin first. The profile's key needs tasks:write and messages:write
on the team (a runner key can't). See kolo help task (issues).

--profile serves just that profile. --print-launchd and --print-systemd
print a LaunchAgent plist or a systemd user unit that keeps the daemon
running.
`

func cmdDaemon(a *app, args []string) error {
	f := newFlags("daemon")
	launchd := f.Bool("print-launchd", false, "print a launchd LaunchAgent plist")
	systemd := f.Bool("print-systemd", false, "print a systemd user unit")
	if pos, err := f.parse(args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	if *launchd || *systemd {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if r, err := filepath.EvalSymlinks(exe); err == nil {
			exe = r
		}
		home, _ := os.UserHomeDir()
		path := daemon.ServicePath(home, filepath.Dir(exe))
		if *launchd {
			a.printf("%s", daemon.Launchd(exe, home, path))
		} else {
			a.printf("%s", daemon.Systemd(exe, path))
		}
		return nil
	}
	st, err := a.openStore()
	if err != nil {
		return err
	}
	file, err := st.Load()
	if err != nil {
		return err
	}
	only := *f.profile
	if only == "" {
		only = a.profile
	}
	names := []string{}
	for n, p := range file.Profiles {
		if p != nil && p.Daemon.Serves() && (only == "" || n == only) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	if len(names) == 0 {
		if only != "" {
			return fmt.Errorf("profile %q has no daemon command, tasks folder or issue sync; set one with: kolo config set --profile %s --run '...' (or --tasks DIR, or --issues TEAM=DIR)", only, only)
		}
		return errors.New("no profile has a daemon command, tasks folder or issue sync; set one with: kolo config set --run '...' [--dir DIR] [--ack-on-success], --tasks DIR, or --issues TEAM=DIR")
	}
	logger := log.New(&termWriter{w: a.stderr}, "kolo daemon: ", log.LstdFlags)
	logf := func(format string, args ...any) { logger.Printf(format, args...) }
	var wg sync.WaitGroup
	errs := make(chan error, len(names))
	for _, n := range names {
		r, err := st.ResolveStored(file, n)
		if err != nil {
			logf("[%s] skipped: %v", n, err)
			continue
		}
		ag := &daemon.Agent{Profile: n, Client: client.New(r.URL, r.Key), Config: *r.Profile.Daemon, Logf: logf}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := ag.Run(a.ctx); err != nil && a.ctx.Err() == nil {
				logf("[%s] stopped: %v", n, err)
				errs <- fmt.Errorf("%s: %w", n, err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	if a.ctx.Err() != nil {
		logf("shutting down")
		return nil
	}
	var all []error
	for e := range errs {
		all = append(all, e)
	}
	if len(all) == 0 {
		return errors.New("no profile could be started")
	}
	return errors.Join(all...)
}
