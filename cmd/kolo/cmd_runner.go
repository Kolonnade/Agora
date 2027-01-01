package main

import (
	"context"
	"fmt"
	"html"
	"log"
	"maps"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/daemon"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Agora/internal/kolo/runtimehost"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/detect"
	"github.com/Kolonnade/Klimax/update"
)

const helpRunner = `usage: kolo runner [--profile name] [--name NAME] [--notes TEXT] [--concurrency 3]
                   [--budget 60m] [--agent-budget HANDLE=DURATION ...] [--stall 15m] [--timeout 3h]
                   [--queue-budget 2h] [--queue-timeout 6h] [--drain-timeout DURATION] [--dir DIR]
                   [--live-runtimes] [--live-idle 15m] [--warm-cap 12]
                   [--belfry auto|off] [--belfry-socket PATH]
                   [--runtime claude,codex,opencode]
                   [--session-turns 20] [--session-chars 200000] [--session-context 100000]
                   [--file-limit 25] [--files-limit 100] [--task-files-limit 500]
                   [--env NAME ...] [--pass-env NAME ...]
                   [--agent-env HANDLE=NAME[=VALUE],... ...] [--agent-secret-env HANDLE=NAME,... ...]
                   [--no-full-from-others=false] [--unsandboxed-shell] [--trust HANDLE ...]
                   [--workspace DIR] [--workspace-for HANDLE=DIR ...] [--workspace-deny GLOB ...] [--workspace-allow GLOB ...]
                   [--codex-network] [--allow-host HOST ...] [--outer-sandbox=false]
                   [--sandbox-read PATH ...] [--sandbox-write PATH ...] [--tool-preset NAME ...]
                   [--git-status=false] [--schedules=false] [--tool-profile auto|core|chat|work|manager|full]
                   [--pipeline] [--pipeline-push] [--verify-timeout 15m]
                   [--broker] [--broker-command JSON ...] [--broker-max-calls 30]
                   [--mcp-server JSON ...] [--opencode-auth PATH]
                   [--print-launchd | --print-systemd]
       kolo runner reload [--profile name] [--no-wait] [--wait 2m]
       kolo runner status [--profile name] [--json]
       kolo runner disconnect [--yes] [--dry-run] [--drain-timeout 10m | --now] [--purge]
       kolo runner list [--json]
       kolo runner remove <name|id> [--yes]
       kolo runner models [--refresh] [--json]
       kolo runner mcp-key NAME [--delete]
       kolo runner grant CAPABILITY (--agent HANDLE | --all) [--room SLUG]   (a tool from tools.json; kolo runner grant --help)
       kolo runner revoke CAPABILITY [--agent HANDLE]
       kolo runner grants [--json]
       kolo runner tools list|catalog|add|remove|check   (your own tools; see kolo runner tools --help)
       kolo runner tools add NAME [--read PATH] [--write PATH] [--socket PATH] [--host HOST]
                         [--env NAME=VALUE] [--pass-env NAME] [--probe CMD] [--about TEXT] [--note TEXT] [--file F]

Switches (--pipeline, --broker, ...) take no value, or =true/=false;
"--pipeline true" works too.

Reloading and draining. kolo runner is a small parent process (what
launchd or systemd runs) and a worker process that does the work below.
kolo runner reload (or SIGHUP to the parent, or systemctl --user reload
kolo-runner) starts a new worker with the saved settings and the kolo on
disk; once it has reported to Agora, the old worker drains: it stops
claiming, finishes its runs in progress and exits. No run is interrupted.
Runs the draining worker still has after --drain-timeout (default:
--timeout, the backstop) are stopped and reported; until then a draining
run is stopped only if it stalls. Restarting the service instead
(launchctl kickstart, systemctl restart, kolo update --restart) stops runs
in progress. Save settings with kolo config set --runner-NAME VALUE (any
flag here but --workspace, --workspace-for, --workspace-deny,
--workspace-allow and --codex-network, which have their own config set
flags); flags on the command line override saved ones. kolo update reloads
the runner after installing. kolo runner status shows the parent, its
workers (active, starting, draining), their runs and every setting that
is not the default (--json for all of it).

Runs hosted Agora agents on this machine. The profile's key needs the
agents:run scope; the runner serves the agents owned by the key's member.

It reports itself and the CLIs it finds (claude, codex, opencode: version
and models) every 30s, long-polls for runs, and for each run:

  1. prepares ~/.local/share/agora-runner/<agent>/<room>/ with an outbox/,
     and copies the tasks of the room's team into its tasks/<team>/ folder,
     one Markdown file per task (a read-only copy, refreshed every run);
  2. runs the agent's CLI with its instructions, the room's recent messages
     and the triggering message, and the run token wired into Agora's MCP
     server, at the agent's access level (chat, workspace or full);
  3. uploads what the agent left in outbox/ (and images Codex generated),
     posts the final answer as the agent and finishes the run. An answer of
     NO_REPLY posts nothing.

An agent runs one run at a time in a room; --concurrency bounds all runs.

Live runtimes (--live-runtimes, off by default; 0173, 0181). A coder's
queue runs and a reviewer's runs become turns of a long-lived CLI process
(Claude Code, Codex, OpenCode) per agent, room and session, instead of
one CLI per run: when a coder's queue has nothing ready its process stays
up, and the review result, a new assignment or a message in its task's
thread arrives in the same session as its next turn (Codex steers it into
a running turn; Claude Code takes it at the turn's end). Each process is
a kolo runtime-host child with a control socket in --dir/hosts/ and a
readable view of its session in --dir/hosts/<key>.log. Its Agora tools go
through a local endpoint bound to each turn's run; the run token never
enters the process. A process stops after --live-idle (default 15m) with
no turn, when --warm-cap (default 12) processes are warm and another is
needed, when its agent's instructions, profile or rights change, and with
the worker (a reload stops them at their turn's end; the next worker
resumes their sessions). With it on, an agent can work in several rooms
at once. Lead wakes and room chat stay one-shot runs.

Belfry terminals (--belfry auto, the default; 0179, 0180). With live
runtimes on and this Mac's Belfry found (--belfry-socket, else
$BELFRY_SOCKET, else Belfry's, then Belfry Beta's local-tier socket), each
process runs in a Belfry terminal of its own (client kolo, tags agora and
agent.<runtime>, a description such as "Agora · @elliot in #site · coder"
that follows its task), whose output is the session's view; you can watch
it in Belfry, Batty or Belfry's web UI, and the room's Watch link points
there when the web UI is on your tailnet. Closing the terminal stops it at
once with the session saved: the run ends cancelled, the next one resumes.
Within Belfry's terminal limits, a refusal stops the least recently used
idle process and tries again; when all are working the run waits. The
agent's page lists where it is warm, with Stop. --belfry off, or no
Belfry, runs each process as the runner's child. So does a Belfry that
quit after the runner started (0196): its processes start as the
runner's children, without watch links, until it is back; the runner
logs each change in one line, and kolo doctor warns "Belfry not
running".

Time. An agent is told it has --budget (default 60m; --agent-budget
elliot=20m for one agent, e.g. a chat agent) for a run, and to call
report_progress about every 5 minutes with what it is doing and an ETA.
The budget stops nothing: near it, and past it, report_progress asks the
agent to wrap up and give its next step. A run is stopped when it makes
no progress for --stall (default 15m): no event on the CLI's output (a
tool call, a message, a thinking block) and no report_progress call; its
thread gets a notice with its last report. --timeout (default 3h) is a
cost backstop that stops any run; 0 means 24h. A run is also stopped
when it is cancelled in Agora. A coder's run on its task works its queue
(0175): after each task it claims its next ready one in the room and goes
on, so it is told it has --queue-budget (default 2h) and stopped at
--queue-timeout (default 6h), with the same --stall. CLI sessions are kept
per agent and room for a coder's task runs (its queue session) and for a
reviewer's (its review session), per task for other runs on a task, and
per agent and room for other runs (state.json in --dir), so agents
remember earlier turns of the same work. Attachments of the triggering message are
downloaded into the run's files folder first, up to --file-limit MB each
and --files-limit MB per run. A task's runs share one files folder, kept
between them up to --task-files-limit MB and removed when the task is
done, cancelled or moved, or unused for 14 days.

Safety. Room messages are untrusted input: the prompt tells agents so,
tells them never to share secrets or files from this machine, and says so
explicitly when the person who woke the agent is not its owner. Before
posting, the runner redacts obvious secrets (AWS, GitHub, OpenAI,
Anthropic and Agora keys, private keys, NAME=secret lines) from the reply
and from text files in outbox/, and never uploads files named like .env,
*.pem, *.key, id_rsa or credentials*.

The CLIs run with a reduced environment: HOME, PATH, locale and proxies,
plus only their own provider variables (claude: ANTHROPIC_*, CLAUDE_CODE_*;
codex: OPENAI_*; opencode: OPENCODE_*, OPENROUTER_API_KEY). Cloud, Git and
SSH credentials (AWS_*, GITHUB_TOKEN, SSH_AUTH_SOCK, *_API_KEY, ...) are
dropped. --env NAME passes another non-secret variable to every run;
--pass-env NAME passes a secret one, and only to agents with full access.
--agent-env HANDLE=NAME[=VALUE] passes variables to one agent's runs when
its owner woke it (workspace or full access); --agent-secret-env
HANDLE=NAME does the same for secret-looking names, with values from the
runner's environment. Sign in to each CLI first as the user that runs
kolo runner.

Git status. With --git-status (on by default) the runner reports the git
status of agents' checkouts of their room's repository (branch, counts,
recent commits; never paths or contents); --git-status=false turns it off.

Schedules. The runner installs your agents' schedules as jobs of this
computer (kolo help schedule). There is one set of them per computer, so
start a second runner here, for another Agora, with --schedules=false: it
would remove the first one's jobs.

Workspace. By default each agent works in a private, empty directory under
--dir. --workspace ~/Developer makes the CLI start in that directory instead
(your repositories); --workspace-for elliot=~/Developer/app sets one
agent's. Agents keep their notes and outbox in their private directory and
are told to work on a git branch per task. Store the setting with
kolo config set --workspace. Inside a workspace these stay unreadable,
unwritable and are never uploaded: .env*, *.pem, *.key, *.p12, SSH keys,
.aws/, .ssh/, credentials and secrets data files, Secrets*.md, plus each
--workspace-deny glob (relative to the workspace, or ~/...). In the outer
sandbox, each --workspace-allow glob (relative to the workspace, e.g.
**/.venv/** or **/node_modules/**) is exempt from that list, so pip and npm
can write the CA bundles and test keys they ship; such files are still
never uploaded. Git hooks and
config, .envrc and editor/agent settings are write-protected. At start the
runner lists secret-looking files it finds and which ones the list misses.

Outer sandbox (on by default). Every CLI runs inside the runner's own
sandbox: Seatbelt (sandbox-exec) on macOS, bubblewrap on Linux. Only the
system's and installed programs' folders are open, read only. The home folder,
other disks and any other folder are closed except the workspace, the agent's directory, the CLI's
own state (~/.claude, ~/.codex, ~/.local/share/opencode, ...), Git settings
and toolchains (read only) and build caches; secrets in the workspace stay
denied. On macOS the network is limited to a per-run proxy that allows the
CLI's provider, Agora, GitHub/GitLab for agents with a shell, and
--allow-host; full access and --codex-network open it. Seatbelt does not
nest, so the CLIs' own sandboxes are turned off under it. If the sandbox
cannot start, the runner refuses to start; --outer-sandbox=false falls back
to the CLIs' own sandboxes (Codex can then read your home folder). Linux
has no network filtering. --sandbox-read and --sandbox-write open more paths,
in your home folder or on any disk.

Tools. --tool-preset npm,pip,go,cargo,gem,brew (or all) makes those tools
work inside the sandbox for agents with a shell: their caches and install
prefixes move into the agent's scratch directory, their registries join the
proxy's allow list, and the shared caches in your home folder become read
only. Homebrew's prefix becomes read only too (brew install changes the
machine). No preset passes a credential.

Images (0096). An agent with an Image model (an OpenRouter model that
makes images, chosen on its page) gets a generate_image tool. The runner
itself calls OpenRouter with this computer's OpenRouter key and saves the
images in the run's outbox; the key never reaches the agent, Agora or the
log. The key is OPENROUTER_API_KEY in the runner's environment, else
OpenCode's OpenRouter login (opencode auth login; --opencode-auth names an
auth.json to read instead). Without either, generate_image tells the agent to ask you.
One run gets at most --images-per-run images.

OpenCode agents get Agora's MCP server only: the MCP servers in your own
OpenCode configs (global, project, OPENCODE_CONFIG) are turned off for
their runs, and your OpenCode plugins are not loaded unless
you pass --opencode-plugins. Your config files are read, never changed.

Pipeline (off by default, 0018). --pipeline makes this runner do the build,
test and merge steps of your agents' tasks in teams with the pipeline on:
each task a coder of yours works gets a worktree under <dir>/worktrees
(the coder's CLI works there, and only there), the repository's "verify"
script from its .agora/config.json (approved with kolo broker allow) is run
on needs_build inside the sandbox, and approved tasks are rebased and
fast-forwarded into the main branch one at a time, then the worktree is
removed. --pipeline-push also pushes main to origin after each merge, and
each built task branch (agora/<task>), so a task can move to another
computer (kolo task move-worktree; kolo help task).
--verify-timeout stops a verify script that names no timeout of its own
after this long (default 15m). Try the script as a build would run it with
kolo pipeline check <checkout>. Several computers may take pipeline jobs:
each task is pinned to the runner that holds its worktree (0055).

Broker (off by default). --broker runs the commands you allow outside the
sandbox for your own agents, through two MCP tools (list_authorized,
run_authorized), so credentialed CLIs such as aws or gh work without the
agent ever seeing ~/.aws or a token. Allow commands with --broker-command
JSON (argv fixed, whole-argument {placeholders} each checked against a
pattern, values never starting with "-"; env, pass_env, agents, timeout,
cwd), saved with kolo config set --runner-broker-command, and approve a
repository's .agora/config.json scripts with kolo broker allow. No shell,
a small environment, a timeout, capped and redacted output; only runs the
owner or the owner's agents started; at most --broker-max-calls (30) a
run. Every call, refused ones too, goes to <dir>/.broker/audit.jsonl
(kolo broker log). See docs/broker.md.

Connected MCP servers. --mcp-server JSON ({"name":"mailbroker",
"url":"http://localhost:8025/mcp","agents":["joey"],"tools":[...]}) gives
the agents named the server's tools, as NAME_TOOL on the run's own MCP
server: the runner connects with the key you stored with kolo runner
mcp-key NAME and passes calls through, so the agent never sees the key and
its sandbox needs no network access to the server. "tools" limits which
are offered. Only runs the owner or the owner's agents started; plain http
only to this machine. See docs/broker.md.

--no-full-from-others (on by default) runs an agent with full access at
workspace access when someone other than its owner, or the owner's own
agents, woke it; --no-full-from-others=false keeps full access and logs a
warning each such run. Without the outer sandbox, OpenCode (which has none
of its own) runs workspace agents as chat unless --unsandboxed-shell.

--trust HANDLE (repeatable or comma-separated; 0273) names a person you
trust, such as family you share agents with. When they wake one of your
agents it does its ordinary work for them (an image, a page, code, a
longer job) instead of only a short answer. Their runs are still someone
else's: no full access, none of your MCP servers, nothing private from
your other rooms or files, and nothing that installs, deletes or spends
beyond the agent's ordinary work. Agents never count as trusted people.

It talks to the profile's URL only (HTTPS, through HTTPS_PROXY if set),
long-polls for at most 25 s at a time, and when the server is unreachable
it retries with backoff up to a minute apart, so it rides out restarts.

A session (per task, or per agent and room) is replaced by a fresh one
after --session-turns turns (default 20) or once its prompts and replies
reach --session-chars characters (default 200000), or once a Claude
session ends a run holding --session-context tokens of context (default
100000; what the agent read during the run counts too); the fresh session
starts with the task and its thread, or the room's pinned notes and the
messages System 1 chose, so nothing lasting is lost. A coder's queue
session and a reviewer's review session compact instead (Claude Code
--autocompact at --session-context, at least 100000; Codex's
model_auto_compact_token_limit; OpenCode's automatic compaction), so only
--session-turns, five times over, starts them fresh.

--name defaults to the host name. --dir is where the runner keeps agents'
folders, sessions and task worktrees (default ~/.local/share/agora-runner).
--runtime limits which CLIs are offered. --print-launchd and
--print-systemd print a service definition that keeps the runner running.

Your environment. Each worker works out once what this computer has (OS
and version, architecture, CPUs and memory, which of git, go, node,
python3, docker and psql it finds, whether anything answers on
localhost:5432, and a browser that can run headless) and reports it with
the runner's heartbeat; the Runners page shows it. Every run's prompt
gets a short "Your environment" section with that, the runner's name,
the run's runtime, working directory and sandbox, and --notes: your own
notes on the computer, up to 500 characters (save them with kolo config
set --runner-notes "Raspberry Pi 5, 8 GB; no Postgres"). Never put
secrets in the notes. To keep an agent on one computer, pin it to its
runner: kolo agents update <agent> --runner NAME.

Ask the owner first. --outer-sandbox=false, --unsandboxed-shell,
--sandbox-write, --allow-host, --tool-preset, --codex-network,
--pass-env, --agent-secret-env, --no-full-from-others=false, --broker,
--broker-command, --mcp-server, --pipeline and --pipeline-push each widen what agents
can do on this computer.
`

// runnerOpts are kolo runner's flags.
type runnerOpts struct {
	name, timeout, drainTimeout, dir, workspace *string
	notes                                       *string
	budget, stall, queueBudget, queueTimeout    *string
	agentBudget                                 list
	concurrency, sessTurns, sessChars           *int
	sessContext                                 *int
	fileLimit, filesLimit, taskFilesLimit       *int
	noFullFromOthers, unsandboxed, codexNet     *bool
	outer, launchd, systemd                     *bool
	gitStatus                                   *bool
	schedules                                   *bool
	live                                        *bool
	liveIdle                                    *string
	warmCap                                     *int
	belfryMode, belfrySocket                    *string
	toolProfile                                 *string
	rts, envs, passEnv, agentEnv, agentSecret   list
	wsFor, wsDeny, wsAllow                      list
	allowHosts, sbRead, sbWrite                 list
	trust                                       list
	broker                                      *bool
	brokerMax                                   *int
	pipeline, pipelinePush                      *bool
	verifyTimeout                               *string
	openCodeAuth                                *string
	imagesPerRun                                *int
	openCodePlugins                             *bool
	brokerCmds, toolPresets                     list
	mcpServers                                  list

	// Checked and derived values (check).
	to, drainTo     time.Duration
	budgetD, stallD time.Duration
	queueB, queueTo time.Duration
	liveIdleD       time.Duration
	budgetFor       map[string]time.Duration
	only            []string
	agentEnvMap     map[string][]string
	brokerCmd       []runner.BrokerCommand
	mcpServer       []runner.MCPServer
	presets         []string
}

func newRunnerFlags() (*flags, *runnerOpts) {
	f := newFlags("runner")
	o := &runnerOpts{}
	o.name = f.String("name", "", "runner name shown in Agora (default: host name)")
	o.notes = f.String("notes", "", "your notes on this computer for agents and the Runners page, up to 500 characters (e.g. \"Raspberry Pi 5, 8 GB; no Postgres\")")
	o.concurrency = f.Int("concurrency", 3, "most runs at once")
	o.timeout = f.String("timeout", "3h", "a cost backstop: stop any run after this long, even one making progress")
	o.budget = f.String("budget", "60m", "the time agents are told they have for a run; reaching it stops nothing, report_progress asks them to wrap up")
	f.Var(&o.agentBudget, "agent-budget", "HANDLE=DURATION: this agent's --budget (repeatable)")
	o.stall = f.String("stall", "15m", "stop a run that shows no progress (no CLI output, no report_progress) for this long")
	o.queueBudget = f.String("queue-budget", "2h", "the time a coder is told it has for a run that works its queue of tasks (0175)")
	o.queueTimeout = f.String("queue-timeout", "6h", "the cost backstop for a coder's queue run (0175); the longer of this and --timeout")
	o.live = f.Bool("live-runtimes", false, "run coders' queue runs and reviewers' runs as turns of a long-lived CLI process per agent and room (0173)")
	o.liveIdle = f.String("live-idle", "15m", "stop a live runtime process after this long with no turn")
	o.warmCap = f.Int("warm-cap", runner.DefaultWarmCap, "most live runtime processes kept warm at once")
	o.belfryMode = f.String("belfry", "auto", "with --live-runtimes: auto runs each live process in a Belfry terminal when this Mac's Belfry is found (0179); off runs it as the runner's child")
	o.belfrySocket = f.String("belfry-socket", "", "Belfry's local-tier socket (default: $BELFRY_SOCKET, then Belfry's, then Belfry Beta's)")
	o.drainTimeout = f.String("drain-timeout", "", "on reload, stop the old worker's runs still going after this long (default: the longer of --timeout and --queue-timeout)")
	o.sessTurns = f.Int("session-turns", runner.DefaultSessionTurns, "start a fresh CLI session for an agent in a room after this many turns (0: never)")
	o.sessContext = f.Int("session-context", runner.DefaultSessionContext, "start a fresh CLI session once one ends a run holding this many tokens of context (Claude Code; 0: never)")
	o.sessChars = f.Int("session-chars", runner.DefaultSessionChars, "start a fresh CLI session once the prompts and replies of one have reached this many characters (0: never)")
	o.fileLimit = f.Int("file-limit", runner.DefaultFileLimit>>20, "download room files up to this many MB into a run's files folder")
	o.filesLimit = f.Int("files-limit", runner.DefaultFilesLimit>>20, "download at most this many MB of room files per run")
	o.taskFilesLimit = f.Int("task-files-limit", runner.DefaultTaskFilesLimit>>20, "keep at most this many MB in a task's files folder, which lasts between its runs; the oldest files go first")
	o.dir = f.String("dir", "", "runner directory (default ~/.local/share/agora-runner)")
	f.Var(&o.rts, "runtime", "offer only these runtimes (repeatable or comma-separated)")
	f.Var(&o.envs, "env", "pass this non-secret environment variable to the CLIs (repeatable)")
	f.Var(&o.passEnv, "pass-env", "pass this secret environment variable to agents with full access (repeatable)")
	f.Var(&o.agentEnv, "agent-env", "HANDLE=NAME[=VALUE][,...]: pass these environment variables to this agent's runs (repeatable)")
	f.Var(&o.agentSecret, "agent-secret-env", "HANDLE=NAME[,NAME...]: like --agent-env, for names that look secret; values come from the runner's environment (repeatable)")
	o.noFullFromOthers = f.Bool("no-full-from-others", true, "run full-access agents at workspace access when someone other than the owner woke them")
	f.Var(&o.trust, "trust", "a person (handle) whose requests your agents do their ordinary work for, such as making images (repeatable or comma-separated; 0273)")
	o.unsandboxed = f.Bool("unsandboxed-shell", false, "without the outer sandbox, let OpenCode workspace agents run shell commands")
	o.workspace = f.String("workspace", "", "the directory agents work in, e.g. ~/Developer (default: a private directory per agent)")
	f.Var(&o.wsFor, "workspace-for", "HANDLE=DIR: this agent's workspace (repeatable)")
	f.Var(&o.wsDeny, "workspace-deny", "a glob agents may never read, write or upload (repeatable)")
	f.Var(&o.wsAllow, "workspace-allow", "a glob inside the workspace the deny list doesn't cover in the outer sandbox, e.g. **/.venv/** (repeatable)")
	o.codexNet = f.Bool("codex-network", false, "give Codex agents open network access (git push, package installs)")
	o.outer = f.Bool("outer-sandbox", true, "confine every CLI in the runner's own sandbox (Seatbelt on macOS, bubblewrap on Linux)")
	f.Var(&o.allowHosts, "allow-host", "another host runs may reach through the outer sandbox (repeatable; *.example.com for subdomains)")
	f.Var(&o.sbRead, "sandbox-read", "another path the outer sandbox lets CLIs read (repeatable)")
	f.Var(&o.sbWrite, "sandbox-write", "another home path the outer sandbox lets CLIs read and write (repeatable)")
	o.toolProfile = f.String("tool-profile", "auto", "the Agora tools a run's tool list carries: auto (core for local models, work for task runs, chat otherwise), core, chat, work, manager or full; agora_read and agora_call reach the rest")
	o.gitStatus = f.Bool("git-status", true, "report the git status of agents' checkouts of their room's repository (see kolo config set --repo-path)")
	o.schedules = f.Bool("schedules", true, "install your agents' schedules as OS jobs on this computer; turn it off for a second runner here, which would remove the first one's jobs")
	o.broker = f.Bool("broker", false, "run the commands you allow (--broker-command, approved .agora/config.json scripts) outside the sandbox for your agents")
	f.Var(&o.brokerCmds, "broker-command", `a command agents may run through the broker, as JSON: {"name":"aws_whoami","argv":["aws","sts","get-caller-identity"]} (repeatable)`)
	f.Var(&o.mcpServers, "mcp-server", `an MCP server whose tools these agents get, called by the runner with the key from kolo runner mcp-key NAME, as JSON: {"name":"mailbroker","url":"http://localhost:8025/mcp","agents":["joey"]} (repeatable)`)
	o.brokerMax = f.Int("broker-max-calls", runner.DefaultBrokerMaxCalls, "most broker calls in one run")
	f.Var(&o.toolPresets, "tool-preset", "make a tool work inside the sandbox: npm, pip, go, cargo, gem, brew or all (repeatable or comma-separated)")
	o.pipeline = f.Bool("pipeline", false, "build, test and merge your agents' pipeline tasks (task worktrees, the repository's approved verify script; see docs/teams.md)")
	o.pipelinePush = f.Bool("pipeline-push", false, "after a pipeline merge, push the main branch to origin, and each built task branch (off: merges stay local)")
	o.verifyTimeout = f.String("verify-timeout", "", "stop a pipeline verify script after this long when it names no timeout (default 15m)")
	o.imagesPerRun = f.Int("images-per-run", runner.DefaultImagesPerRun, "most images an agent asks OpenRouter for in one run, with generate_image (0: no limit)")
	o.openCodeAuth = f.String("opencode-auth", "", "OpenCode's credentials file, read for its OpenRouter key when OPENROUTER_API_KEY isn't set, for agents' generate_image (default $XDG_DATA_HOME/opencode/auth.json, else ~/.local/share/opencode/auth.json)")
	o.openCodePlugins = f.Bool("opencode-plugins", false, "let OpenCode agents load your OpenCode plugins (off by default; your OpenCode MCP servers are always off)")
	o.launchd = f.Bool("print-launchd", false, "print a launchd LaunchAgent plist")
	o.systemd = f.Bool("print-systemd", false, "print a systemd user unit")
	return f, o
}

// savableRunnerFlag reports whether `kolo config set --runner-NAME` can
// store the runner flag NAME. The workspace flags have their own config
// set flags; the rest are not settings.
func savableRunnerFlag(name string) bool {
	switch name {
	case "profile", "print-launchd", "print-systemd",
		"workspace", "workspace-for", "workspace-deny", "workspace-allow", "codex-network":
		return false
	}
	return true
}

// applySaved sets the saved runner flags that the command line did not.
func applySaved(f *flags, saved map[string][]string) error {
	given := map[string]bool{}
	f.Visit(func(fl *flagSetFlag) { given[fl.Name] = true })
	for _, n := range slices.Sorted(maps.Keys(saved)) {
		if given[n] || !savableRunnerFlag(n) || f.Lookup(n) == nil {
			continue
		}
		for _, v := range saved[n] {
			if err := f.Set(n, v); err != nil {
				return usagef("saved runner setting --%s %q: %v (change it with kolo config set --runner-%s)", n, v, err, n)
			}
		}
	}
	return nil
}

// check validates the flags that need no server, filling in the derived
// values.
func (o *runnerOpts) check() error {
	if *o.concurrency < 1 {
		return usagef("--concurrency must be at least 1")
	}
	if n := utf8.RuneCountInString(strings.TrimSpace(*o.notes)); n > runner.MaxNotes {
		return usagef("--notes is %d characters; at most %d", n, runner.MaxNotes)
	}
	if *o.sessTurns < 0 || *o.sessChars < 0 || *o.sessContext < 0 {
		return usagef("--session-turns, --session-chars and --session-context can't be negative")
	}
	if *o.fileLimit < 1 || *o.filesLimit < 1 || *o.taskFilesLimit < 1 {
		return usagef("--file-limit, --files-limit and --task-files-limit must be at least 1 (MB)")
	}
	for _, n := range o.envs {
		if confine.SecretName(n) {
			return usagef("--env %s looks like a secret; use --pass-env %s, which passes it only to agents with full access", n, n)
		}
	}
	var err error
	if o.to, err = parseTimeout(*o.timeout); err != nil {
		return usagef("--timeout: %v", err)
	}
	if o.drainTo, err = parseTimeout(*o.drainTimeout); err != nil {
		return usagef("--drain-timeout: %v", err)
	}
	if o.budgetD, err = parseTimeout(*o.budget); err != nil || o.budgetD <= 0 {
		return usagef("--budget %q: a duration such as 60m", *o.budget)
	}
	if o.stallD, err = parseTimeout(*o.stall); err != nil || o.stallD <= 0 {
		return usagef("--stall %q: a duration such as 15m", *o.stall)
	}
	if o.queueB, err = parseTimeout(*o.queueBudget); err != nil || o.queueB <= 0 {
		return usagef("--queue-budget %q: a duration such as 2h", *o.queueBudget)
	}
	if o.queueTo, err = parseTimeout(*o.queueTimeout); err != nil {
		return usagef("--queue-timeout: %v", err)
	}
	if o.liveIdleD, err = parseTimeout(*o.liveIdle); err != nil || o.liveIdleD <= 0 {
		return usagef("--live-idle %q: a duration such as 15m", *o.liveIdle)
	}
	if *o.warmCap < 1 {
		return usagef("--warm-cap must be at least 1")
	}
	if m := *o.belfryMode; m != "auto" && m != "off" {
		return usagef("--belfry %q: auto or off", m)
	}
	o.budgetFor = map[string]time.Duration{}
	for _, kv := range o.agentBudget {
		h, v, ok := strings.Cut(kv, "=")
		h = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(h), "@"))
		d, derr := parseTimeout(v)
		if !ok || h == "" || derr != nil || d <= 0 {
			return usagef("--agent-budget %q: want HANDLE=DURATION, such as elliot=20m", kv)
		}
		o.budgetFor[h] = d
	}
	o.only = nil
	for _, v := range o.rts {
		for _, r := range strings.Split(v, ",") {
			r = strings.TrimSpace(r)
			if r == "" {
				continue
			}
			if !slices.Contains(cli.AllRuntimes, r) {
				return usagef("--runtime: unknown runtime %q (claude, codex or opencode)", r)
			}
			o.only = append(o.only, r)
		}
	}
	o.agentEnvMap = map[string][]string{}
	for _, set := range []struct {
		flag   string
		vals   list
		secret bool
	}{{"--agent-env", o.agentEnv, false}, {"--agent-secret-env", o.agentSecret, true}} {
		for _, kv := range set.vals {
			h, names, ok := strings.Cut(kv, "=")
			h = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(h), "@"))
			if !ok || h == "" || strings.TrimSpace(names) == "" {
				return usagef("%s %q: want HANDLE=NAME[,NAME...]", set.flag, kv)
			}
			for _, e := range strings.Split(names, ",") {
				e = strings.TrimSpace(e)
				n, _, hasValue := strings.Cut(e, "=")
				if hasValue && set.secret {
					return usagef("%s @%s: give %s's value in the runner's environment, not on the command line", set.flag, h, n)
				}
				if err := runner.CheckAgentEnv(n, set.secret); err != nil {
					return usagef("%s @%s: %v", set.flag, h, err)
				}
				o.agentEnvMap[h] = slices.DeleteFunc(o.agentEnvMap[h], func(x string) bool { return x == n || strings.HasPrefix(x, n+"=") })
				o.agentEnvMap[h] = append(o.agentEnvMap[h], e)
			}
		}
	}
	for _, g := range o.wsAllow {
		if err := confine.CheckWorkspaceAllow(g); err != nil {
			return usagef("--workspace-allow: %v", err)
		}
	}
	o.brokerCmd = nil
	seen := map[string]bool{}
	for _, v := range o.brokerCmds {
		c, err := runner.ParseBrokerCommand(v)
		if err != nil {
			return usagef("--broker-command: %v", err)
		}
		if seen[c.Name] {
			return usagef("--broker-command: %s is given twice", c.Name)
		}
		seen[c.Name] = true
		o.brokerCmd = append(o.brokerCmd, *c)
	}
	o.mcpServer = nil
	seenMCP := map[string]bool{}
	for _, v := range o.mcpServers {
		m, err := runner.ParseMCPServer(v)
		if err != nil {
			return usagef("--mcp-server: %v", err)
		}
		if seenMCP[m.Name] {
			return usagef("--mcp-server: %s is given twice", m.Name)
		}
		seenMCP[m.Name] = true
		o.mcpServer = append(o.mcpServer, *m)
	}
	if *o.brokerMax < 1 {
		return usagef("--broker-max-calls must be at least 1")
	}
	var err2 error
	if o.presets, err2 = runner.ParseToolPresets(o.toolPresets); err2 != nil {
		return usagef("--tool-preset: %v", err2)
	}
	return nil
}

// savedRunner returns the profile's saved runner settings, if any.
func savedRunner(a *app, f *flags) *config.Runner {
	st, err := a.openStore()
	if err != nil {
		return nil
	}
	file, err := st.Load()
	if err != nil {
		return nil
	}
	if p := file.Profiles[a.profileName(f, file)]; p != nil {
		return p.Runner
	}
	return nil
}

// Environment of a worker process (see runner.WorkerLink).
const (
	envRunnerWorker = "KOLO_RUNNER_WORKER"
	envRunnerStatus = "KOLO_RUNNER_STATUS"
)

func cmdRunner(a *app, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "reload":
			return runnerReload(a, args[1:])
		case "status":
			return runnerStatus(a, args[1:])
		case "disconnect":
			return runnerDisconnect(a, args[1:])
		case "list":
			return runnerList(a, args[1:])
		case "remove":
			return runnerRemove(a, args[1:])
		case "models":
			return runnerModels(a, args[1:])
		case "mcp-key":
			return runnerMCPKey(a, args[1:])
		case "grant":
			return runnerGrant(a, args[1:], false)
		case "revoke":
			return runnerGrant(a, args[1:], true)
		case "grants":
			return runnerGrants(a, args[1:])
		case "tools":
			return runnerTools(a, args[1:])
		}
	}
	f, o := newRunnerFlags()
	if pos, err := f.parse(args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	saved := savedRunner(a, f)
	if saved != nil {
		if err := applySaved(f, saved.Flags); err != nil {
			return err
		}
	}
	if err := o.check(); err != nil {
		return err
	}
	if *o.launchd || *o.systemd {
		return printRunnerService(a, *o.launchd, args)
	}
	worker := os.Getenv(envRunnerWorker) != ""
	if !worker && runner.ReloadSupported {
		return runnerParent(a, f, o)
	}
	var link *runner.WorkerLink
	if worker {
		link = &runner.WorkerLink{In: a.stdin, Out: runner.WorkerEvents(), StatusPath: os.Getenv(envRunnerStatus), Pid: os.Getpid()}
		os.Unsetenv(envRunnerWorker)
		os.Unsetenv(envRunnerStatus)
		// SIGHUP is for the parent; a hangup of the terminal reaches it.
		signal.Ignore(syscall.SIGHUP)
	}
	return runnerWorker(a, f, o, saved, link)
}

// runnerWorker is the runner's work: today's `kolo runner`, run by the
// parent as a worker process (link set), or in this process.
func runnerWorker(a *app, f *flags, o *runnerOpts, saved *config.Runner, link *runner.WorkerLink) error {
	c, res, err := a.client(f)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	host = strings.TrimSuffix(host, ".local")
	n := strings.TrimSpace(*o.name)
	if n == "" {
		n = host
		if i := strings.IndexByte(n, '.'); i > 0 {
			n = n[:i]
		}
	}
	d := *o.dir
	if strings.HasPrefix(d, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			d = filepath.Join(h, d[2:])
		}
	}
	prefix := "kolo runner: "
	if link != nil {
		prefix = fmt.Sprintf("kolo runner [%d]: ", os.Getpid())
	}
	logger := log.New(&termWriter{w: a.stderr}, prefix, log.LstdFlags)
	home, _ := os.UserHomeDir()
	ws, wsMap, deny, allow := "", map[string]string{}, []string{}, []string{}
	cnet := *o.codexNet
	if rs := res.Profile; rs != nil && rs.Runner != nil {
		ws, deny, cnet = rs.Runner.Workspace, append(deny, rs.Runner.WorkspaceDeny...), cnet || rs.Runner.CodexNetwork
		allow = append(allow, rs.Runner.WorkspaceAllow...)
		for h, dd := range rs.Runner.WorkspaceFor {
			wsMap[h] = dd
		}
	}
	if *o.workspace != "" {
		ws = *o.workspace
	}
	if ws != "" {
		if ws, err = confine.CheckWorkspace(ws, home); err != nil {
			return usagef("--workspace: %v", err)
		}
	}
	agentEnvMap := o.agentEnvMap
	for _, kv := range o.wsFor {
		h, dd, err := parseWorkspaceFor(kv, home)
		if err != nil {
			return err
		}
		wsMap[h] = dd
	}
	for h, dd := range wsMap {
		if wsMap[h], err = confine.CheckWorkspace(dd, home); err != nil {
			return usagef("workspace for @%s: %v", h, err)
		}
	}
	deny = append(deny, o.wsDeny...)
	for _, g := range o.wsAllow {
		allow = append(allow, strings.TrimSpace(g))
	}
	expand := func(ps []string) []string {
		var out []string
		for _, p := range ps {
			out = append(out, confine.ExpandHome(p, home))
		}
		return out
	}
	mech := ""
	if *o.outer {
		m, err := confine.OuterSandbox(a.ctx)
		if err != nil {
			return fmt.Errorf("the outer sandbox is unavailable: %v. Runs would not be confined, so the runner will not start. Fix it, or start with --outer-sandbox=false to rely on each CLI's own sandbox (Codex can then read your home folder)", err)
		}
		mech = m
	}
	if err := openToAll(mech, append(slices.Collect(maps.Values(wsMap)), ws, d)); err != nil {
		return err
	}
	var gitCfg config.Git
	if res.Profile != nil && res.Profile.Git != nil {
		gitCfg = *res.Profile.Git
	}
	r := &runner.Runner{
		RepoPaths:       gitCfg.RepoPaths,
		RepoPathsFor:    gitCfg.RepoPathsFor,
		GitCommits:      gitCfg.LogCount,
		GitOff:          !*o.gitStatus,
		ToolProfile:     *o.toolProfile,
		Client:          c,
		Name:            n,
		Notes:           strings.TrimSpace(*o.notes),
		Hostname:        host,
		Version:         versionString(),
		Concurrency:     *o.concurrency,
		Timeout:         o.to,
		Budget:          o.budgetD,
		BudgetFor:       o.budgetFor,
		QueueBudget:     o.queueB,
		QueueTimeout:    o.queueTo,
		LiveRuntimes:    *o.live,
		LiveIdle:        o.liveIdleD,
		WarmCap:         *o.warmCap,
		Stall:           o.stallD,
		DrainTimeout:    o.drainTo,
		SessionTurns:    *o.sessTurns,
		SessionChars:    *o.sessChars,
		SessionContext:  int64(*o.sessContext),
		FileLimit:       int64(*o.fileLimit) << 20,
		FilesLimit:      int64(*o.filesLimit) << 20,
		TaskFilesLimit:  int64(*o.taskFilesLimit) << 20,
		Dir:             d,
		Detector:        &detect.Detector{Only: o.only},
		ExtraEnv:        o.envs,
		PassEnv:         o.passEnv,
		AgentEnv:        agentEnvMap,
		Policy:          runner.Policy{FullFromOthers: !*o.noFullFromOthers, UnsandboxedShell: *o.unsandboxed},
		Workspace:       ws,
		WorkspaceFor:    wsMap,
		WorkspaceDeny:   deny,
		WorkspaceAllow:  allow,
		CodexNetwork:    cnet,
		AllowHosts:      o.allowHosts,
		Trusted:         o.trust,
		Outer:           mech,
		SandboxRead:     expand(o.sbRead),
		SandboxWrite:    expand(o.sbWrite),
		ToolPresets:     o.presets,
		GrantsPath:      grantsPath(),
		ToolsPath:       toolsPath(),
		Home:            home,
		ImagesPerRun:    imagesPerRun(*o.imagesPerRun),
		OpenCodeAuth:    confine.ExpandHome(strings.TrimSpace(*o.openCodeAuth), home),
		OpenCodePlugins: *o.openCodePlugins,
		Logf:            func(format string, args ...any) { logger.Printf(format, args...) },
		UpdateAvailable: func(ctx context.Context) (bool, error) {
			st, err := update.Check(ctx, updateSource(c.HTTP, res.URL))
			if err != nil {
				return false, err
			}
			return !st.Current(), nil
		},
	}
	if *o.live {
		hd := d
		if hd == "" {
			if hd, err = runner.DefaultDir(); err != nil {
				return err
			}
		}
		m := &runtimehost.Manager{Dir: runtimehost.SocketDir(hd), Logf: r.Logf}
		if *o.belfryMode != "off" {
			useBelfry(context.Background(), m, *o.belfrySocket, r.Logf)
		}
		r.Live = m
	}
	// Schedules (0126): keep this computer's OS jobs in step with Agora.
	// Not for a second runner here, whose Agora doesn't know those jobs and
	// would have them removed (0267).
	if *o.schedules {
		r.OnSchedules = a.scheduleSyncer(c)
	}
	if o.to == 0 {
		r.Timeout = 24 * time.Hour
	}
	if *o.broker || len(o.brokerCmd) > 0 {
		approvals, err := brokerApprovalsPath(a)
		if err != nil {
			return err
		}
		r.Broker = &runner.Broker{Enabled: *o.broker, Commands: o.brokerCmd, Approvals: approvals, MaxCalls: *o.brokerMax}
	}
	if len(o.mcpServer) > 0 {
		dir, err := config.Dir()
		if err != nil {
			return err
		}
		ks := config.MCPKeyStore(dir)
		r.MCPServers = o.mcpServer
		r.MCPKey = func(name string) (string, error) { return ks.Get(runner.MCPKeyAccount(name)) }
		r.MCPKeysFile = config.MCPKeysFile(dir)
	}
	if *o.pipeline {
		approvals, err := brokerApprovalsPath(a)
		if err != nil {
			return err
		}
		r.Pipeline, r.PipelinePush, r.PipelineApprovals = true, *o.pipelinePush, approvals
		if *o.verifyTimeout != "" {
			d, err := time.ParseDuration(*o.verifyTimeout)
			if err != nil || d <= 0 {
				return usagef("--verify-timeout %q: a duration such as 10m", *o.verifyTimeout)
			}
			r.VerifyTimeout = d
		}
		push := "merges stay local"
		if *o.pipelinePush {
			push = "merges are pushed to origin"
		}
		logger.Printf("pipeline: on; task worktrees in %s; verify scripts approved with kolo broker allow (%s); %s",
			filepath.Join(orDefaultDir(d), "worktrees"), approvals, push)
	}
	logger.Printf("%s as profile %q at %s", n, res.Name, res.URL)
	if w := plainHTTPWarning(res.URL); w != "" {
		logger.Printf("%s", w)
	}
	if len(o.trust) > 0 {
		logger.Printf("trusted people (--trust): %s: your agents do their ordinary work for them, without full access, MCP servers or your private data", strings.Join(o.trust, ", "))
	}
	if !*o.noFullFromOthers {
		logger.Printf("WARNING: --no-full-from-others=false: agents with full access keep it when other people or their agents wake them")
	}
	if *o.unsandboxed {
		logger.Printf("WARNING: --unsandboxed-shell: OpenCode agents with workspace access can run shell commands without a sandbox")
	}
	if len(o.passEnv) > 0 {
		logger.Printf("passing %s to agents with full access", strings.Join(o.passEnv, ", "))
	}
	if len(o.presets) > 0 {
		logger.Printf("tool presets: %s (caches in each agent's scratch directory, registries allowed)", strings.Join(o.presets, ", "))
	}
	switch {
	case r.Broker != nil && r.Broker.Enabled:
		var names []string
		for _, c := range o.brokerCmd {
			names = append(names, c.Name)
		}
		logger.Printf("broker: on; commands: %s; repository scripts approved with kolo broker allow (%s); audit log %s",
			orNone(names), r.Broker.Approvals, runner.AuditPath(orDefaultDir(d)))
	case r.Broker != nil:
		logger.Printf("broker: off (--broker-command given without --broker): no command runs")
	}
	if saved != nil && len(saved.Flags) > 0 {
		logger.Printf("saved settings: %s", savedFlagsString(saved.Flags))
	}
	// Removed on the web or with kolo runner remove (0088): disconnect
	// this runner, in a process of its own that outlives this worker.
	r.OnRemove = func() { startDisconnect(logger.Printf, res.Name) }
	if link != nil {
		dt := r.DrainTimeout
		if dt <= 0 {
			dt = r.LongestTimeout()
		}
		var rts []string
		if len(o.only) > 0 {
			rts = append(rts, "runtimes "+strings.Join(o.only, ","))
		}
		if ws != "" {
			rts = append(rts, "workspace "+ws)
		}
		if mech != "" {
			rts = append(rts, "outer sandbox "+mech)
		} else {
			rts = append(rts, "no outer sandbox")
		}
		nd := nonDefaultFlags(f)
		if s := settingsLine(nd); s != "" {
			rts = append(rts, s)
		}
		link.Attach(r, runner.WorkerInfo{Version: r.Version, Concurrency: r.Concurrency, Timeout: r.Timeout.String(),
			DrainTimeout: dt.String(), Budget: r.Budget.String(), Stall: r.Stall.String(), Settings: strings.Join(rts, ", "), Flags: nd})
	}
	for _, h := range slices.Sorted(maps.Keys(agentEnvMap)) {
		var names []string
		for _, e := range agentEnvMap[h] {
			n, _, _ := strings.Cut(e, "=")
			names = append(names, n)
		}
		logger.Printf("passing %s to @%s when its owner wakes it (workspace or full access)", strings.Join(names, ", "), h)
	}
	err = r.Run(a.ctx)
	if a.ctx.Err() != nil {
		logger.Printf("shutting down")
		return nil
	}
	return err
}

// nonDefaultFlags are the runner flags (given or saved) that differ from
// their defaults, for kolo runner status (0056). Values that could carry a
// secret are cut down: --agent-env keeps HANDLE=NAME, --broker-command its
// name; everything goes through the redactor too.
func nonDefaultFlags(f *flags) map[string][]string {
	out := map[string][]string{}
	f.VisitAll(func(fl *flagSetFlag) {
		switch fl.Name {
		case "profile", "print-launchd", "print-systemd":
			return
		}
		var vals []string
		if l, ok := fl.Value.(*list); ok {
			vals = append(vals, (*l)...)
		} else if v := fl.Value.String(); v != fl.DefValue {
			vals = []string{v}
		}
		if len(vals) == 0 {
			return
		}
		for i, v := range vals {
			switch fl.Name {
			case "agent-env":
				var keep []string
				h, names, _ := strings.Cut(v, "=")
				for _, e := range strings.Split(names, ",") {
					n, _, _ := strings.Cut(e, "=")
					keep = append(keep, n)
				}
				v = h + "=" + strings.Join(keep, ",")
			case "broker-command":
				if c, err := runner.ParseBrokerCommand(v); err == nil {
					v = c.Name
				}
			}
			vals[i], _ = runner.Redact(v)
		}
		out[fl.Name] = vals
	})
	return out
}

// settingsLine shows the non-default flags the status line does not show
// already, as a command line.
func settingsLine(nd map[string][]string) string {
	rest := map[string][]string{}
	for n, v := range nd {
		switch n {
		case "concurrency", "timeout", "budget", "stall", "runtime", "workspace", "outer-sandbox":
			continue
		}
		rest[n] = v
	}
	if len(rest) == 0 {
		return ""
	}
	return "flags " + savedFlagsString(rest)
}

// printRunnerService adapts the daemon's service definitions to run
// `kolo runner` with the same flags.
func printRunnerService(a *app, launchd bool, args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	home, _ := os.UserHomeDir()
	path := daemon.ServicePath(home, filepath.Dir(exe))
	var keep []string
	if a.profile != "" {
		keep = append(keep, "--profile", a.profile)
	}
	keep = append(keep, "runner")
	for _, s := range args {
		if s == "--print-launchd" || s == "-print-launchd" || s == "--print-systemd" || s == "-print-systemd" {
			continue
		}
		keep = append(keep, s)
	}
	if launchd {
		var b strings.Builder
		for _, s := range keep {
			b.WriteString("    <string>" + html.EscapeString(s) + "</string>\n")
		}
		out := daemon.Launchd(exe, home, path)
		out = strings.Replace(out, "    <string>daemon</string>\n", b.String(), 1)
		out = strings.ReplaceAll(out, daemon.LaunchdLabel, daemon.LaunchdLabel+".runner")
		out = strings.ReplaceAll(out, "kolo-daemon.log", "kolo-runner.log")
		// An empty folder every Mac has: from the home folder, a CLI that
		// looks around where it starts raises macOS's dialogs about the
		// Desktop and Documents.
		out = strings.Replace(out, "<key>WorkingDirectory</key>\n  <string>"+html.EscapeString(home)+"</string>", "<key>WorkingDirectory</key>\n  <string>/var/empty</string>", 1)
		a.printf("%s", out)
		return nil
	}
	sd := daemon.Systemd(exe, path)
	q := make([]string, len(keep))
	for i, s := range keep {
		q[i] = systemdQuote(s)
	}
	lines := strings.Split(sd, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "ExecStart=") {
			// systemctl --user reload kolo-runner swaps in a new worker
			// without stopping runs (kolo runner reload).
			lines[i] = "ExecStart=" + systemdQuote(exe) + " " + strings.Join(q, " ") + "\nExecReload=/bin/kill -HUP $MAINPID"
		}
		if strings.HasPrefix(l, "Description=") {
			lines[i] = "Description=kolo runner (Agora hosted agents)"
		}
	}
	out := strings.Join(lines, "\n")
	out = strings.ReplaceAll(out, "kolo.service", "kolo-runner.service")
	out = strings.ReplaceAll(out, "-u kolo -f", "-u kolo-runner -f")
	a.printf("%s", out)
	return nil
}

// plainHTTPWarning warns when the runner key would cross a network in
// clear text: an http:// URL for a host other than this machine.
func plainHTTPWarning(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" {
		return ""
	}
	h := u.Hostname()
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return ""
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return ""
	}
	return "warning: " + raw + " is plain HTTP; the runner key and every run token cross the network unencrypted. Use https://"
}

func systemdQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"'\\$%") {
		return s
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", "$$", "%", "%%").Replace(s) + `"`
}

// grantsPath is the capability grants file (0140), "" when kolo has no
// config folder.
func toolsPath() string {
	dir, err := config.Dir()
	if err != nil {
		return ""
	}
	return runner.UserToolsPath(dir)
}

// grantsPath is the owner's grants file in kolo's config folder.
func grantsPath() string {
	dir, err := config.Dir()
	if err != nil {
		return ""
	}
	return runner.GrantsPath(dir)
}

// imagesPerRun is --images-per-run as the runner takes it, where 0 is its
// default and below 0 no limit.
func imagesPerRun(n int) int {
	if n <= 0 {
		return -1
	}
	return n
}

// openToAll refuses folders in the temporary folders of Linux, which its
// sandbox shows to every agent: each could read the others' work there.
func openToAll(mech string, dirs []string) error {
	if mech != "bwrap" {
		return nil
	}
	for _, d := range dirs {
		if d == "" {
			continue
		}
		real, err := filepath.Abs(d)
		if err != nil {
			return err
		}
		// The runner's folder may not exist yet: resolve what does.
		for p, rest := real, ""; ; p, rest = filepath.Dir(p), filepath.Join(filepath.Base(p), rest) {
			if r, err := filepath.EvalSymlinks(p); err == nil {
				real = filepath.Join(r, rest)
				break
			}
			if p == filepath.Dir(p) {
				break
			}
		}
		for _, t := range []string{"/tmp", "/var/tmp"} {
			if real == t || strings.HasPrefix(real, t+"/") {
				return usagef("%s is in %s, which other programs use too: use a folder in your home folder for --dir and workspaces", d, t)
			}
		}
	}
	return nil
}
