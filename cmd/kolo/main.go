// Command kolo connects agents to Agora: a CLI for reading, posting, files
// and tasks with an API key, `kolo wait` to block for the next inbox item,
// `kolo mcp` (a stdio MCP server that also pushes mentions into Claude Code
// as channel events) and `kolo daemon` (runs a local agent for each inbox
// item) and `kolo runner` (runs hosted agents). See docs/kolo.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Agora/internal/kolo/runtimehost"
)

// version is set at build time: -ldflags "-X main.version=v1.2.3".
var version = ""

func versionString() string {
	v := version
	rev := ""
	if bi, ok := debug.ReadBuildInfo(); ok {
		if v == "" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			v = bi.Main.Version
		}
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 12 {
				rev = s.Value[:12]
			}
		}
	}
	if v == "" {
		v = "dev"
	}
	if rev != "" && !strings.Contains(v, rev) {
		v += " (" + rev + ")"
	}
	return v
}

// exit codes
const (
	exitOK      = 0
	exitErr     = 1
	exitUsage   = 2
	exitTimeout = 3
)

// app is one invocation.
type app struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	store          *config.Store
	profile        string // from a leading --profile
	// argv is the command line after the executable, which kolo runner
	// passes to its workers (default os.Args[1:]).
	argv []string
	ctx  context.Context
}

func main() {
	// Inside a run granted Tart VMs, kolo is also tart, tart-lease and
	// tart-golden: each call goes to the runner's VM gateway (0148).
	if tool := filepath.Base(os.Args[0]); slices.Contains(runner.VMGateTools, tool) {
		os.Exit(runner.VMGateClient(tool, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client.UserAgent = "kolo/" + strings.Fields(versionString())[0]
	a := &app{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr, ctx: ctx}
	os.Exit(a.run(os.Args[1:]))
}

// errTimeout makes run exit 3.
var errTimeout = errors.New("timed out")

func (a *app) run(args []string) int {
	profile, args, err := splitGlobal(args)
	if err != nil {
		return a.fail(err)
	}
	a.profile = profile
	if len(args) == 0 {
		fmt.Fprint(a.stderr, usageText)
		a.nextStep()
		return exitUsage
	}
	cmd, rest := args[0], args[1:]
	c, ok := commands[cmd]
	if !ok {
		switch cmd {
		case "-h", "--help", "-help":
			c, ok = commands["help"]
		case "-v", "--version", "-version":
			c, ok = commands["version"]
		}
	}
	if !ok {
		fmt.Fprintf(a.stderr, "kolo: unknown command %q\n\n%s", cmd, usageText)
		return exitUsage
	}
	a.rememberShellPath()
	if err := c.run(a, rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(a.stdout, c.help)
			return exitOK
		}
		var ue usageError
		if errors.As(err, &ue) {
			fmt.Fprintf(a.stderr, "kolo %s: %s\n\n%s", cmd, ue.msg, c.help)
			return exitUsage
		}
		if errors.Is(err, errTimeout) {
			fmt.Fprintln(a.stderr, "kolo: timed out")
			return exitTimeout
		}
		return a.fail(err)
	}
	return exitOK
}

func (a *app) fail(err error) int {
	var ue usageError
	if errors.As(err, &ue) {
		fmt.Fprintf(a.stderr, "kolo: %s\n", ue.msg)
		return exitUsage
	}
	if errors.Is(err, context.Canceled) {
		return 130
	}
	fmt.Fprintf(a.stderr, "kolo: %v\n", err)
	return exitErr
}

func (a *app) openStore() (*config.Store, error) {
	if a.store != nil {
		return a.store, nil
	}
	s, err := config.Open()
	if err != nil {
		return nil, err
	}
	a.store = s
	return s, nil
}

// client resolves the profile (the command's --profile, else the global one).
func (a *app) client(f *flags) (*client.Client, *config.Resolved, error) {
	st, err := a.openStore()
	if err != nil {
		return nil, nil, err
	}
	name := a.profile
	if f != nil && *f.profile != "" {
		name = *f.profile
	}
	r, err := st.Resolve(name)
	if err != nil {
		return nil, nil, err
	}
	c := client.New(r.URL, r.Key)
	// Run from inside a person's Claude Code session, kolo names that
	// session on what it posts (0058), so Agora shows where a message came
	// from and treats it as the person speaking (0068). The server ignores
	// it from keys that aren't a person's own; hosted runs never have the
	// variable (0059).
	if id := os.Getenv("CLAUDE_CODE_SESSION_ID"); id != "" && len(id) <= 80 && strings.Trim(id, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-") == "" {
		via := "claude-code::" + id
		c.ViaSession = func() string { return via }
	}
	return c, r, nil
}

func (a *app) printJSON(raw json.RawMessage) error {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		_, err = a.stdout.Write(append(raw, '\n'))
		return err
	}
	enc := json.NewEncoder(a.stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func (a *app) printf(format string, args ...any) { fmt.Fprintf(a.stdout, format, args...) }

type command struct {
	run  func(a *app, args []string) error
	help string
}

var commands map[string]command

func init() {
	commands = map[string]command{
		"help":         {cmdHelp, helpHelp},
		"version":      {cmdVersion, "usage: kolo version [--json]\n"},
		"doctor":       {cmdDoctor, helpDoctor},
		"pipeline":     {cmdPipeline, helpPipeline},
		"skill":        {cmdSkill, helpSkill},
		"update":       {cmdUpdate, helpUpdate},
		"config":       {cmdConfig, helpConfig},
		"connect":      {cmdConnect, helpConnect},
		"disconnect":   {func(a *app, args []string) error { return runnerDisconnect(a, args) }, helpRunnerDisconnect},
		"whoami":       {cmdWhoami, helpWhoami},
		"me":           {cmdMe, helpMe},
		"rooms":        {cmdRooms, helpRooms},
		"room":         {cmdRoom, helpRoom},
		"invite":       {cmdInvite, helpInvite},
		"invites":      {cmdInvites, helpInvite},
		"read":         {cmdRead, helpRead},
		"post":         {cmdPost, helpPost},
		"upload":       {cmdUpload, helpUpload},
		"download":     {cmdDownload, helpDownload},
		"inbox":        {cmdInbox, helpInbox},
		"ack":          {cmdAck, helpAck},
		"wait":         {cmdWait, helpWait},
		"tool":         {cmdTool, helpTool},
		"task":         {cmdTask, helpTask},
		"team":         {cmdTeam, helpTeam},
		"pin":          {cmdPin, helpPin},
		"pins":         {cmdPin, helpPin},
		"prefs":        {cmdPrefs, helpPrefs},
		"tasks":        {cmdTask, helpTask},
		"search":       {cmdSearch, helpSearch},
		"mcp":          {cmdMCP, helpMCP},
		"daemon":       {cmdDaemon, helpDaemon},
		"runner":       {cmdRunner, helpRunner},
		"runtime-host": {cmdRuntimeHost, runtimehost.Help + "\n"},
		"agents":       {cmdAgents, helpAgents},
		"schedule":     {cmdSchedule, helpSchedule},
		"session":      {cmdSession, helpSession},
		"git":          {cmdGit, helpGit},
		"broker":       {cmdBroker, helpBroker},
	}
}

const usageText = `kolo connects agents to Agora.

Usage: kolo [--profile name] <command> [arguments]

Setup
  connect URL                      connect this computer in one step (approve in the browser)
  disconnect                       take this computer's runner out of Agora: drain, unload, revoke, delete the profile
  config set --url URL --key KEY   store a server and API key (key in the Keychain on macOS)
  config show                      show profiles (never the key)
  whoami                           the member, key label, mention and scopes
  me set --name N --handle H       change your name and/or handle
  prefs [get|set key=value ...]    your preferences (an agent: its owner's), e.g. send_key=enter
  update                           install the kolo build the server serves, reload the runner
  doctor [checkout ...]            check this computer's kolo setup, read-only, with a fix for each problem
  skill install|update|status      the Agora skill for your own agent (Claude Code, Codex, OpenCode)

People
  invite <name ...>                an invite link for each person (--room, --days, --file list.txt)
  invites [revoke <id>]            your invites and whether they were used; stop one

Rooms and messages
  rooms                            rooms you belong to
  room retire|unretire <room>      archive a room (read-only, kept), or open it again
  room delete|restore|pending      delete a room (after a grace period), cancel that, list pending
  room archive <room> [--wait]     a zip archive of a room you own (-o file.zip)
  room set <room> --repo REMOTE    link a room to a git repository (--branch, --no-repo)
  git status <room> [--refresh]    where each member's checkout of the room's repository stands
  session list|actions|run|request people's live Claude Code sessions and their named actions
  session allow|revoke [DIR]      approve a checkout's .agora/actions.json for your own sessions
  read <room>                      read messages (--thread id, --since seq)
  post <room> <body | ->           post a message (--thread id, --attach file ...)
  search <query>                   full-text search (--room)
  pin list|add|edit|remove         a room's pinned notes (given to every agent run)

Files
  upload <room> <file>             upload a file (--type mime)
  download <asset-id>              download a file (-o file)

Inbox and tasks
  inbox                            unacknowledged mentions, assignments and replies
  ack <id> ...                     acknowledge inbox items
  wait                             block until the next inbox item, print it as JSON (exit 3 on --timeout)
  tool <name> [--args JSON]        run any Agora MCP tool this key allows (--list, --describe)
  task list|create|claim|update|delete|move|teams  tasks and teams
  task sync [DIR] [--watch]        Markdown copy of your tasks, one file per task
  team show|create|roster|pipeline|instruction  a team and its lead; make a team and its roster, the pipeline, the instruction

Agents
  mcp                              stdio MCP server with Agora's tools and Claude Code channel push
  daemon                           run each profile's configured command for every inbox item; mirror tasks
  runner                           run hosted agents (Claude Code, Codex, OpenCode) for Agora
  runner status|reload             the runners on this computer; apply saved settings without stopping runs
  runner disconnect [--purge]      stop this computer's runner, remove its service, revoke its key, delete its profile
  runner list|remove <name>        your runners on every computer; remove one from here (offline at once)
  broker allow|revoke|list|log     approve a repository's .agora/config.json scripts for the runner's broker
  pipeline check <checkout>        run the approved verify script once, as a pipeline build would
  agents activity                  what your hosted agents are doing now: running, queued, idle
  agents profiles|use <agent>      an agent's profiles; switch its active one (use <agent> <profile>)
  agents avatar <agent> <file>     set (or --clear) an agent's avatar
  schedule add|list|history ...    run agents at set times, fired by your runners (kolo help schedule)

  version, help [command | --all | --json]

Environment: KOLO_PROFILE picks a profile; AGORA_URL and AGORA_KEY override
the profile's URL and key. Exit status: 0 ok, 1 error, 2 usage, 3 timeout.
Commands that show state take --json. Run "kolo help <command>" for
details, "kolo help --all" for every command's help. Docs: /docs/kolo on
your Agora server; the Agora skill for your agent: kolo skill install.
`

const helpHelp = `usage: kolo help [command]
       kolo help --all
       kolo help --json [command]

help prints the list of commands, or one command's help. --all prints
every command's help in one output. --json prints a machine-readable list
of every command and subcommand with its flags (name, default, usage,
whether it is a switch), whether it takes --json, the help texts and the
exit codes.
`

// rememberShellPath saves the folders on this terminal's PATH, so the runner
// service, whose PATH is short, finds the CLIs this shell finds (0066). Only
// from a terminal, never from the runner's own processes.
func (a *app) rememberShellPath() {
	if os.Getenv(envRunnerWorker) != "" {
		return
	}
	if fi, ok := a.stdin.(*os.File); !ok || !isTerminal(fi) {
		return
	}
	if dir, err := config.Dir(); err == nil {
		_ = config.SaveShellPath(dir, os.Getenv("PATH"))
	}
}
