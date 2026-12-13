# Persistent agent runtimes in Belfry terminals

Status: plan, 2026-12-12. Nothing here is built, filed or decided. It builds on
`../Batty/docs/design/agent-ptys-agora-belfry.md` (2026-12-08, "the joint proposal"),
Belfry's `docs/agent-cli.md` and `docs/batty-integration.md` (Belfry at `7382f7c`), and
kolo's runner at `8767991` (`internal/kolo/runner/`, called `runner/` below).

Every claim is marked **(V: source)** for verified, or **(A)** for assumed. CLI facts come
from `--help` on this Mac: Claude Code 2.1.346, codex-cli 0.177.3, opencode 1.19.5.

**Revised 2026-12-12 on the owner's direction:** one Belfry terminal per agent, not per
room or task, and not linked to a room. The agent runs subagents when it needs to do more
work in parallel. See "One terminal per agent" below; the sections after it follow from it.

## Findings

1. **Keeping a process alive saves no tokens by itself.** A live process and `--resume`
   send the same context on every model call, and the prompt cache doesn't care which
   process asks. The tokens went to how many model calls were made and how large the
   context was on each. Details and numbers are in "Tokens" below.
2. **The fix for the measured waste is already merged but not measured.** #0160 caps a
   resumed session at 100,000 tokens of context (V: `runner.go:2298-2312`, issue 0160
   resolved in `9ef2da6`). No benchmark has run since: the results folder holds only run 1
   and run 5 (V: `ls AgoraPlayground-results`). Run 5's own estimate is that fresh lead
   wakes bring Agora from 3.4× to about 1.5× (V: run 5 README, "What the numbers say").
3. **Persistence is still worth building, for other reasons:** a person can watch and
   take over; a message can reach an agent in the middle of a turn (#0144, open: the
   owner's message waited 6 min 11 s behind a run); no start-up wait per wake; and one
   interface for three tools. It also makes "one session across several tasks" natural,
   which is the one place persistence-shaped work could cut coder tokens.
4. **Belfry's `pipe` kind isn't needed.** The runtime can run headless inside an ordinary
   Belfry `terminal`, under a small kolo host process that prints a readable view. That
   gives the watchable terminal the owner asked for, with structured control, on what
   Belfry has built today.
5. **Agora's server needs no change for the core.** One run stays one turn. The existing
   heartbeat, steps, progress and finish endpoints carry everything.
6. **Belfry's web UI can be linked but not embedded,** and only the Mac's owner can open
   it (V: `frame-ancestors 'none'`, `X-Frame-Options: DENY`,
   Belfry `Sources/BelfryWeb/BelfryWebServer.swift:296`). The link belongs on the agent,
   not on a room.
7. **One terminal per agent changes the unit from a conversation to an agent.** Every
   room and task the agent works in feeds one live session, and subagents carry the
   parallel work. That needs three things today's runner doesn't do: one session across
   rooms, rights decided per turn rather than per process, and subagents allowed at chat
   and workspace access (V: `runner/command.go:164-165` has no `Agent` tool).

## Recommendation

- **First, measure.** Re-run the 19-issue benchmark on today's build, and pull the cache
  numbers from run 5's usage rows (experiments E0 and E1). That costs no code and says
  how much is left to save.
- **Pull the token levers in kolo, independent of Belfry:** fewer lead wakes (#0155,
  #0143), compaction or fresh starts at the cap, and one coder session across related
  tasks (#0145).
- **Build persistent runtimes as a watch-and-steer feature,** in small phases, Claude Code
  first, behind a flag that is off by default. Don't promise token savings for it.
- **Shape:** one Belfry `terminal` per agent. Each agent's runtime runs headless (its
  structured stream), as a child of `kolo runtime-host`, which is the process the
  terminal hosts. kolo controls it over kolo's own socket. The agent starts subagents
  for parallel work inside that one process. People watch the rendering in Belfry, from
  a link on the agent. Without Belfry, the same host runs as a child of the runner, so
  Agora never depends on Belfry.

## One terminal per agent

The owner's direction: create one Belfry terminal for each agent, not for each room or
task, and don't link it to a room. The agent runs subagents as needed to do more work in
parallel.

```
            room A ─┐                       ┌─ subagent: task 12
            room B ─┼─> kolo ─> host ─> agent session ─┼─ subagent: task 14
   task 12, task 14 ─┘     (one Belfry terminal)      └─ subagent: review
```

**What changes:**

| | Per conversation (first draft) | Per agent (revised) |
|---|---|---|
| Processes | one per agent and room or task | one per agent |
| Session | one per agent and room or task (V: `runner.go:1307-1308`, issue 0043) | one per agent, across its rooms and tasks |
| Parallel work | separate processes | subagents inside the process |
| Belfry labels | agent, room, task | `agora.agent`, `runtime`, `agora.proc`; no room or task |
| Watch link | on the room's status entry | on the agent (Agents page and the agent's profile) |
| Belfry terminals | could reach 16 per creator quickly | one per agent; subagents aren't terminals |

**How a run becomes a turn.** Runs still come from rooms and tasks, and each still has
its own lease, heartbeat, steps and finish (V: `internal/api/routes.go:168-170`). kolo
sends each run into the agent's process as a user message that names its room, thread
and task. The parent agent answers it or hands it to a subagent. Today kolo holds one
lock per agent, so a second run waits for the first (V: `runner.go:1108`). With one
process per agent, that lock becomes "one parent turn at a time". Runs that arrive while
the parent is busy queue in kolo and go in at the next turn boundary (phase 1), or go
into the running turn as a new message (phase 6, #0144) (A: the tools' input modes accept
messages mid-turn; E2, E8).

**Subagents:**

| | Claude Code | Codex | OpenCode |
|---|---|---|---|
| How | the `Agent` tool; `--agents <json>` defines subagents for one session (V: `claude --help`) | unverified: `codex agents` is a session browser, not subagents (V: `codex agents --help`) | its own agents and subagents (V: `opencode agent create\|list`); how a session starts one is unverified (A) |
| Seen in the stream | `--forward-subagent-text` forwards subagent text and thinking (V: `claude --help`) | unverified | unverified |
| Allowed by kolo today | no: chat and workspace allow-lists lack `Agent` (V: `runner/command.go:164-165`, `:273`, `:279`); full access allows everything | — | — |

- Subagents run inside the parent's process, so they share its sandbox, working folder,
  proxy and rights (A for Codex and OpenCode). That is simpler than separate processes,
  and also means one agent's rights cover all its parallel work.
- A subagent returns a summary to the parent, so the parent's context grows by the
  summary, not by the subagent's work. This is the main way one long session stays small
  enough (A: measured in E10).
- Parallel subagents spend tokens in parallel. kolo's 3 run slots no longer bound how
  much runs at once. A cap on subagents per agent goes in the system prompt and, where
  the tool allows it, in config (A: no such flag found in the three `--help` outputs).

**Consequences to decide:**

1. **Context spans rooms.** What the agent read in room A is in its context when it
   answers room B. If the rooms have different members, that can leak. Today separate
   sessions per room prevent it (V: issue 0043). See decision 13.
2. **Rights vary per turn, not per process.** Who woke the run, and whether connected
   servers such as MailBroker are offered, change from one turn to the next. The stable
   MCP endpoint must decide each call from the current run (already in the plan). The
   session fingerprint can no longer include owner-or-not (V: `runner.go:2354-2366`),
   because one process serves both.
3. **#0138 narrowing becomes agent-wide.** Once the session reads mail, every room's
   turns are narrowed until the session is replaced with a fresh one. A resume would carry
   the mail along, so the only way out is a fresh session.
4. **Working folder.** Today a pipeline coder works only in its task's worktree (V: `runner.go:1275-1301`, issue 0018).
   One process needs a sandbox that covers the agent's workspace root, with every task's
   worktree under it, set when the process starts. A new task's worktree is then made
   inside it, and the parent tells the subagent which one to use.
5. **The context grows faster.** Every room and task adds to one session, so the 100k
   cap (#0160) arrives sooner. Compaction becomes required, not optional, and subagents
   must do the heavy reading.

## Tokens: where persistence saves, and where it doesn't

Run 5 (V: `AgoraPlayground-results/run5-2026-12-05/README.md`):

| | Claude Code alone | Agora with runners |
|---|---|---|
| Tokens | 14.05M | 47.37M (3.4×) |
| Model calls | 92 API calls | 482 model turns in 42 runs |
| Tokens per call (derived) | about 153k | about 98k |

- Agora's average call was smaller. It made about five times as many calls. (Derived;
  "API calls" and "turns" may not be the same unit.)
- The lead's 20 queue wakes used 24.89M tokens, about 1.24M each, in about 10 s each.
  With a context of "several hundred thousand tokens" (V: issue 0160), that is 3 to 5
  model calls per wake, each re-reading everything. A live process would make the same
  calls with the same context.
- The 20 assignment runs used 18.83M tokens, about 1M per task, mostly orientation.
- Agora counts input, cache reads, cache writes and output equally
  (V: `runner/usage.go:24`, `:93`). The run cost $37.00 at API prices, about $0.78 per
  million, so most of the 47M were cheap cache reads (derived). How a subscription's
  weekly limit weighs cache reads is not known (A).

| Possible saving | Does a live process get it? | Size |
|---|---|---|
| System prompt and tool definitions reloaded per wake | No. They are sent on every model call in both modes (V: issue 0117, about 14,400 tokens of tools per turn before profiles) | 0 |
| Cache writes after the cache's lifetime runs out | No. The cache expires on time since the last request, about 5 minutes by default (A: Anthropic's published caching rules; what Claude Code uses on a subscription is unverified). A sleeping process doesn't keep it warm | 0 |
| Cache writes on a warm resume, if resuming changed the prompt's leading bytes | Only if that happens. Claude Code records the system prompt once and reuses it "verbatim on every request and resume" (V: `claude --help`, `--system-prompt-snapshot`), so it probably doesn't (A) | Unknown; E0 measures it from data Agora already has |
| The lead re-reading a growing session | No. Same context either way. The lever is the cap (#0160) or compaction | Up to about 22M of run 5's 47M (V: README estimate) |
| Coders re-orienting on each task | Not by itself: today a new task is a new session key (V: `runner.go:1307-1308`). One session per agent (revised shape) makes it possible, if subagents do the reading and the session is compacted. That is a session policy and works with `--resume` too | Some part of 18.8M; unmeasured (E6, E10) |
| Wakes that needed no model call (timed checks, replies) | No. Lever is #0155: 20 of 34 lead runs were "coders are free" checks (V: issue 0155) | Large for the lead |
| Start-up time per wake | Yes | Seconds per wake, no tokens; unmeasured (E2) |
| A message waiting behind a long run | Yes, if it is fed into the running turn | #0144's 6 min 11 s |

**Levers, in order of expected effect:**

| Lever | State | Belongs to |
|---|---|---|
| Measure after #0160 (run 6) | not done | Agora, no code |
| Stop needless lead wakes; batch several events into one wake | #0155, #0143, #0144 open | Agora |
| Compact at the cap instead of only starting fresh. Claude Code has `--autocompact <auto\|tokens>`, minimum 100k (V: `claude --help`); the Codex and OpenCode equivalents are unverified | not built; nothing compacts today (V: issue 0160) | kolo |
| One session per agent, across tasks, compacted, with subagents doing the reading | #0145 open; the revised shape makes it the default | kolo |
| Shorter orientation: a task brief that names the files | not filed | Agora prompts |
| Tool profiles | done (#0117 resolved) | — |

## Terminal or pipe: three shapes compared

| | A. Interactive TUI in a `terminal` | B. Headless in a `pipe`, plus a companion `terminal` (joint proposal) | C. Headless under `kolo runtime-host` in one `terminal` |
|---|---|---|---|
| Belfry work needed | none | the `pipe` kind, not built (V: `ShellProvider` refuses with 409, batty-integration.md "Agent processes") | none expected (E5 confirms) |
| What a person watches | the real TUI | kolo's rendering in the second terminal | kolo's rendering |
| Inbound control | typed keystrokes; or, Claude only, Agora's channel push, which needs `--dangerously-load-development-channels` (V: `docs/kolo.md:496`, `:538`) | Belfry `input` frames | kolo's own socket to the host |
| Steps, usage, idle, stall watchdog | lost: they come from the structured stream today (V: `runner/steps.go:671-789`, `usage.go`, `progress.go:162`). Hooks would have to replace them, differently per tool | kept | kept |
| Belfry processes per agent | 1 | 2, against a limit of 16 per creator (V: batty-integration.md "Limits") | 1 |
| Survives a Belfry hand-off | yes | the stream is cut and resynced | yes; control doesn't pass through Belfry |
| Works without Belfry | no | no | yes (the host runs under the runner) |
| Sandbox must reach the Belfry socket | only if the agent posts its own status | no | no |
| Person takes over | types into the same TUI (two writers) | stop, then an interactive terminal with resume | same as B |

**Recommendation: C.** It keeps the joint proposal's first decision (headless streams, no
typed keystrokes) and meets the owner's new request (a terminal people watch) without
waiting for `pipe`. A is the fallback only for a tool with no usable headless mode; all
three have one. The cost of C is one new kolo protocol (runner to host) that kolo must
version.

**How C works:**

1. The runner creates a Belfry terminal on the local tier: argv
   `kolo runtime-host --spec <file>`, a 0600 spec file in kolo's state folder,
   `controllerPolicy: creatorOnly`, display name such as `claude @elliot`, labels
   `agora.agent`, `agora.proc` and `runtime` (no room or task: one terminal serves the
   agent's every room), tags `agora` and `agent.<runtime>`, client `kolo` (all built: V,
   agent-cli.md "Verbs", "As built").
2. The host starts the CLI headless as its child, inside the same Seatbelt wrapper and
   proxy kolo builds today (V: `runner.go:2080-2125`). It listens on a Unix socket in
   kolo's state folder (0700, peer uid checked).
3. The host writes a readable view to its own stdout, which is the PTY: the agent's text
   and the same redacted steps Agora shows, each line marked with its room or task and,
   for a subagent, which one (Claude: `--forward-subagent-text`). It strips control characters from anything
   the model or a tool produced, so untrusted text can't drive the viewer's terminal.
4. The host ignores typed input. With `creatorOnly`, the browser and Batty can only
   observe anyway (V: batty-integration.md "Agent processes").
5. kolo posts Belfry `attention` and `status` itself, from outside the sandbox. No
   Belfry secret enters the agent's environment, and kolo's Seatbelt profile and env
   allow-list need no change. That sidesteps both blockers in agent-cli.md ("kolo
   runs"). If agents should later call `belfry` themselves, the profile already has a
   way to allow one socket folder (V: `runner/sandbox.go:99-102`, `:253`).

## Runtime adapter

One Go interface in kolo. The host owns the process; the adapter knows the tool.

```go
type Runtime interface {
    Start(ctx, Spec) (Session, error)   // fresh, or resuming Spec.SessionID
    Send(ctx, Prompt) error             // one user turn; returns when accepted
    Interrupt(ctx) error                // stop the current turn, keep the session
    Events() <-chan Event               // Step, Usage, TurnDone{result, usage}, Exited
    Idle() bool                         // no turn in progress
    Stop(ctx) error                     // graceful: at a turn boundary, then TERM, then KILL
}
```

`Spec` carries what is fixed for the process's life: working directory, sandbox, access,
system prompt, model, the MCP endpoint, and the session id to resume. The existing
per-runtime step and usage parsers stay (V: `runner/steps.go:691`, `:721`, `:789`).

| | Claude Code | Codex | OpenCode |
|---|---|---|---|
| Today (V: `runner/command.go`) | `claude -p … --output-format stream-json --verbose [--resume id]` (`:238-246`) | `codex exec [resume] --json` (`:330-334`) | `opencode run --format json [-s id]` (`:402`, `:440`) |
| Long-lived mode | `claude -p --input-format stream-json --output-format stream-json` | `codex app-server` (marked experimental) | `opencode serve` |
| Verified from `--help` | `--input-format stream-json` ("realtime streaming input"); `--replay-user-messages` (echoes stdin messages as acknowledgment); `--include-hook-events`; `--resume`; `--session-id <uuid>`; `--fork-session`; `--autocompact`; `--permission-prompts host\|none`; `--system-prompt-snapshot` | `app-server` with `daemon start\|stop\|restart`, `proxy` (stdio to the control socket) and `generate-json-schema` (the protocol can be generated); `codex queue --thread <id> --message <text> [--resume]`; `codex resume [SESSION_ID]`; `codex exec resume`; `--remote ws://\|unix://` attaches the TUI to an app server | `serve --port --hostname` (127.0.0.1 by default); `run --attach <url> -s <id> --format json`; `attach <url> -s <id>` (TUI); basic auth from `OPENCODE_SERVER_PASSWORD`; `session list\|delete`; `acp` |
| Send a prompt | a JSON line on stdin | a turn request on the app-server protocol, or `codex queue` | `opencode run --attach` (the call kolo makes today, pointed at the server), or its HTTP API |
| Detect idle | the `result` event | the turn-completed event | the run's stream ends, or the server's idle event |
| Interrupt | a control message on stdin (A) | a turn-interrupt request (A) | an abort call on the HTTP API (A) |
| Graceful stop | close stdin at a turn boundary, wait, then SIGTERM (A) | stop request or SIGTERM (A) | SIGTERM; sessions are in its store (A) |
| Resume | `--resume <id>` (V, used today) | resume the thread by id in the app server (A); `codex resume <id>` interactive (V) | `-s <id>` (V, used today) |
| Take over | `claude --resume <id>` in a new terminal | `codex resume <id>`, or `codex --remote` onto the same server | `opencode attach <url> -s <id>` |
| Needs a prototype | the stdin message format (not in `--help`); interrupt mid-turn; whether the process waits for more input after `result`; whether `/compact` can be sent; behaviour of `--permission-prompts none` over many turns | the app-server protocol end to end; one server per agent under kolo's own `CODEX_HOME` and Seatbelt; stability of an experimental surface | the HTTP routes for abort and events; permissions fixed at `serve` start through `OPENCODE_CONFIG_CONTENT`; whether another local process can reach the port without the password |

Two things found on the way:

- **Codex marks `-c key=value` as "Deprecated. Override a legacy configuration key"**
  (V: `codex --help`, 0.177.3). kolo passes its MCP server, instructions and effort that
  way (V: `runner/command.go:341-354`). It works today; it is a risk for every Codex
  run, persistent or not.
- **Only OpenCode ships ACP** (V: `opencode --help`; no `acp` in the other two). One
  shared protocol across the three would need third-party adapters (A), so a kolo
  interface with three small adapters is the consistent way.

Considered and not chosen: `claude --bg` with `claude attach`, `logs`, `stop` and
`respawn` (V: `claude --help`). It is Claude Code's own manager for long-lived sessions,
but Claude only, and it would put a second supervisor beside kolo.

## Communication

**Inbound: Agora to the runtime.**

| Path | Works for | Verdict |
|---|---|---|
| The tool's structured input (stdin JSON, app server, HTTP) | all three | **Primary.** Acknowledged, no screen involved, one writer |
| Keystrokes typed into a TUI (`belfry send --enter`) | all three | Only a person's takeover. `inputAck` means written, not acted on (V: agent-cli.md "Verbs"), and a program and a person typing into one TUI corrupt each other |
| Agent pulls with Agora's MCP (`check_messages`, `read_inbox`) | all three | Keep, as today. It can't wake an idle model: something must start a turn |
| Claude Code channel push from `kolo mcp` | Claude only, interactive only, behind a development flag (V: `docs/kolo.md:538`) | No |
| Claude Code's cross-session `SendMessage` | Claude only | No. kolo's sandbox closes those sockets on purpose (V: `runner/sandbox.go:109-120`, `:257-261`, issue 0059) |

**On the owner's idea** (a system prompt that tells the runtime how to talk to Agora over
MCP and REST): this is how the outbound half already works, and it stays. kolo appends
the system prompt and gives each run Agora's MCP server (V: `runner/command.go:256-258`,
`mcpserve.go:52`). It can't be the inbound half, because a prompt can't start a turn in
an idle process.

**Outbound: the runtime to Agora.**

| Path | Carries | Verdict |
|---|---|---|
| The structured stream, read by the host | steps, tool calls, usage, turn end, exit | **Primary for mechanics.** Not up to the model, so nothing is forgotten |
| The agent calling Agora's MCP | replies, `report_progress`, task status and notes | **Primary for meaning.** Exists today |
| Hooks | Claude only; `--include-hook-events` puts them in the stream anyway | Not needed |
| Belfry `attention` and `status`, posted by kolo | "needs a person", idle or working, for Belfry and Batty | Yes, for viewers outside Agora |

**How activity reaches rooms: unchanged.** One run is one turn in the long-lived process.

| Event | Endpoint (V: `internal/api/routes.go`) | Shows as |
|---|---|---|
| Run claimed, prompt sent | `POST /runner/runs/{id}/heartbeat` (`:168`) renews the lease | room status entry: working, elapsed (V: `docs/hosted-agents.md:99-104`) |
| Steps from the stream | `POST /runner/runs/{id}/steps` (`:169`); also answers `stop` | current step; text for the owner, or everyone with `share_steps` |
| Agent calls `report_progress` | `POST /runs/{id}/progress` (`:146`) | Agents → Activity and the task card |
| Turn ends | `POST /runner/runs/{id}/finish` with usage (`:170`) | entry removed or settled |
| Stop pressed in the room | `stop: true` from `/steps` | the adapter's `Interrupt`; the process and session stay |

The process outlives the run and simply waits. New on the server side, later and small: a
watch link on the status entry (below), and optionally a "warm" marker in activity. The
server refuses unknown usage fields (V: issue 0160), so any new usage field needs the
server first.

## Watching in Belfry's web UI

- kolo runners are on the owner's Macs; Agora's server is on photon. The link therefore
  points at the Mac's Belfry, not at photon:
  `https://<mac's tailnet name>:<port>/#/t/<id>/observer` (V: deep link in Belfry
  `Sources/BelfryWeb/Resources/web/app.js:247`). kolo reads the base address from
  `belfry urls --json` (V: agent-cli.md "Instances").
- **Who can open it:** someone on the tailnet with the Mac owner's passkey. In practice,
  the runner's owner. That matches Agora's default for live step text, which goes to the
  agent's owner only (V: `docs/hosted-agents.md:103`).
- **On the agent, not the room:** the terminal isn't linked to any room. The runner
  reports the link for the agent's process, and Agora shows "Watch" on the Agents page
  and the agent's profile, to the agent's owner only. Rooms keep what they have today:
  working, elapsed, and redacted steps when `share_steps` is on.
- **No embedding.** Belfry forbids framing, and should keep doing so. A link opens a new
  tab.
- The web UI groups terminals by client and shows tag chips (V: batty-integration.md
  "Clients and tags"), so the owner sees a `kolo` group. That it lists processes created
  on the local tier by another client is assumed (A; E5).
- Paired remote devices don't see locally created processes unless given `observeLocal`
  (V: batty-integration.md "Permissions", line 192).

## Security and rights

| Concern | Today | With a long-lived process |
|---|---|---|
| Agora token | per run, in `AGORA_RUN_TOKEN`; the local MCP server accepts only that bearer (V: `runner/command.go:19`, `mcpserve.go:120-135`) | The process gets a per-process secret for a stable local MCP endpoint. kolo binds the endpoint to the current run's token and lease per turn, and refuses calls between turns. The run token never enters the process |
| Tools by who woke the run | connected servers are offered only when the owner (or their agents) started the run (V: `runner/mcpproxy.go:131`) | One process serves owner-started and other turns, so the stable MCP endpoint decides each call from the current run. The fingerprint keeps model, effort, access, runtime and instructions (V: `runner.go:2354-2366`) and drops owner-or-not and the start folder; a change in what's left restarts the process with a fresh session |
| #0138 narrowing | a flag on the run; the proxy and outward tools read it (V: `runner/types.go:302-304`, `runner.go:2108`, `mcpproxy.go:186-189`) | The flag moves to the agent's session and narrows every room's turns. It is saved with the session, so a resume starts narrowed. Only a fresh session clears it |
| Sandbox paths | profile, working folder, files folder and proxy built per run (V: `runner.go:2080-2125`) | Fixed at start, for the agent's workspace root with every task worktree under it. Subagents share it. The files folder becomes per process, with a subfolder per run |
| Per-run prompt parts | system prompt set at start (V: `runner/command.go:258`) | Anything that changes per run must travel in the user message. Which parts those are needs an audit of `prompt.go` (A) |
| Secrets | env and 0600 files | Same. The spec file is 0600 and deleted on exit. Belfry never logs or returns argv or env, and shows only the display name (V: batty-integration.md "Local tier"). Belfry's control secret stays with kolo |
| What observers see | redacted steps in Agora (V: `runner/steps.go:60`) | The rendering uses the same redaction. No raw tool output in the first version |
| Rooms with different members | separate sessions per room, so nothing crosses (V: issue 0043) | One context across rooms: what room A said is there when the agent answers room B. Decision 13 |

**A gap that exists today,** found while reading: the #0138 flag isn't stored with the
session (V: no such field in `runner/state.go`; `markUntrusted` is called only in
`mcpserve.go:56` and `mcpproxy.go:262`). So a run that resumes a session which read mail
appears to start un-narrowed, with the mail still in its context. This should be
confirmed with a test and fixed whatever happens to this plan. Not filed.

Same-user limits are unchanged: Belfry's secrets and kolo's socket stop mistakes and
confused agents, not malware running as the owner (V: agent-cli.md "Access is enforced by
Belfry").

## Lifecycle

- **Key:** the agent (and its fingerprint). At most one live process per agent.
- **Start:** on the agent's first run. It resumes the saved session id if one exists and
  isn't over the caps (V: `runner.go:2305-2312`); otherwise fresh.
- **Idle expiry:** stop after 15 minutes with no turn, as a flag. Past the cache's
  lifetime a warm process saves only start-up time, so the default is about memory, not
  tokens. Tune after E2 and E4. Nothing is lost: the session id is saved, as today
  (V: `runner/state.go:14-35`).
- **Caps:** when a session reaches a cap, stop the process and start fresh, or compact
  (decision 5).
- **Graceful exit:** `Stop` at a turn boundary, then SIGTERM, then SIGKILL, each with a
  timeout. Per-tool details in the adapter table.
- **Also stop on:** agent disabled or deleted, profile switch (V: `runner.go:1328-1332`),
  fingerprint change, a fresh session needed after untrusted content, the person ending the terminal in Belfry or Batty (the
  host gets SIGHUP and stops cleanly; kolo treats it as a stop, not a failure).
- **kolo update:** the new worker finds hosts by Belfry label and client, or by the
  sockets in kolo's state folder, and reconnects. A host from an older kolo that speaks
  another protocol version is stopped at its turn boundary and restarted with resume.
  Today's drain rule stays for turns in progress (V: `runner/worker.go:22`).
- **Belfry hand-off:** every PTY process survives; streams end with "server restarting"
  (V: batty-integration.md "Restarts that keep every terminal"). The host and its socket
  are untouched. kolo reconnects only to post status.
- **Belfry stops or crashes:** hosts get SIGHUP and stop cleanly. The next run starts a
  new host and resumes.
- **Concurrency:** run slots still count turns in progress (3 by default,
  V: `runner.go:295-296`), and an agent still runs one turn at a time
  (V: `runner.go:1108`), which becomes one parent turn at a time. Subagents add
  parallel work inside the process that run slots don't see, so each agent gets a
  subagent cap. Warm idle processes get their own cap (start with 6 agents, least
  recently used stopped first). Belfry allows 16 agent terminals per creator and 6
  creates a minute with a burst of 3 (V: batty-integration.md "Limits"). With one
  terminal per agent, only many agents waking at once after a restart can hit the burst;
  kolo queues creates on 429.
- **Memory:** unmeasured (E4).

## Phases

| Phase | What | Owner of the work | Depends on |
|---|---|---|---|
| 0 | Measure: E0, E1. Prototype scripts: E2, E3, E4 | Agora; no product code | nothing |
| 1 | Adapter interface and the Claude Code adapter. One host per agent, as a child of the runner. One session per agent across rooms and tasks; runs queue to the turn boundary. Run equals turn. Stable MCP endpoint deciding per call, agent-wide narrowing, idle expiry, resume. Subagents allowed (`Agent` in the allow-lists) with a cap. Flag off by default | Agora (kolo) | E2, E3, E7, E10 pass; decision 13 |
| 2 | Host inside a Belfry terminal: create, labels, tags, rendering, `attention` and `status`, re-adoption, create-rate handling. Falls back to phase 1's mode when no Belfry socket is found | Agora (kolo). Belfry: nothing expected | E5 passes; Belfry's local tier on the runner's Mac |
| 3 | Watch link on the agent: the runner reports it per process; the Agents page and the agent's profile show it to the agent's owner. Not in rooms | Agora (server and web) | phase 2 |
| 4 | OpenCode adapter, then Codex | Agora (kolo) | E8 |
| 5 | Takeover and hand back (stop headless, interactive terminal with resume, exit, resume headless), as in the joint proposal | Agora (kolo), Batty for its Pane | E9; the `kolo runner` control socket |
| 6 | Feed a run into a running turn (#0144), so the parent can hand it to a subagent at once | Agora (server and kolo) | phases 1 and 4 |

The token levers (#0155, #0143, #0145, compaction) run in parallel and don't wait for
any phase.

**Belfry work, to go to the Belfry project and not this repo:**

- None is required for phases 1 to 5 if E5 passes.
- Tell Belfry that Agora no longer needs the `pipe` kind, so it can drop or delay it.
- If E5 fails on any point (a `kolo`-created process not listed in the web UI, exact
  spawn of the host, `creatorOnly` not holding against the browser), that is a Belfry
  issue to raise there.
- Optional: a larger create burst for one creator, if queued creates prove too slow.

**Experiments, with what counts as a pass:**

| # | Experiment | Pass |
|---|---|---|
| E0 | From run 5's usage rows (`get_usage`), split resumed runs' tokens into cache reads and cache writes | Known share of cache writes on warm resumes. If it is high, fixing that comes before everything else |
| E1 | Re-run the 19-issue benchmark on the current build (after #0160 and status-driven tasks) | A new total and per-agent table. Check with the owner first: it uses a rationed week's tokens |
| E2 | `claude -p --input-format stream-json`: three turns, an interrupt mid-turn, stdin closed, then `--resume` of the same id in a new process. Compare per-turn usage with three `-p --resume` runs | Same or fewer tokens per turn; interrupt keeps the session; nothing lost on resume. Record the start-up time saved |
| E3 | The same process under kolo's Seatbelt profile and proxy, with `--permission-mode dontAsk --permission-prompts none` | No prompt ever blocks; sandbox and proxy behave as in a one-shot run |
| E4 | Resident memory of 1, 4 and 8 idle headless processes per tool | A number, to set the warm cap and idle expiry |
| E5 | Through Belfry's local tier: create a terminal with a stand-in host (exact argv, env, cwd, `creatorOnly`), watch it at `#/t/<id>/observer` in the browser, try to type as the browser, run `belfry handoff`, end it from the web UI | Listed and watchable; browser input refused; survives hand-off; SIGHUP on end |
| E6 | One agent session across three related tasks with `--autocompact 100000`, against three fresh sessions | Fewer total tokens with the same results; otherwise start fresh sessions on task change even with one process |
| E7 | Stable MCP endpoint: two turns with different run tokens, a call between turns, a turn after reading untrusted content | Calls go out under the right run; refused between turns; narrowing sticks |
| E8 | `opencode serve` with `run --attach`, and `codex app-server` from its generated schema: send, interrupt, idle, resume, under kolo's sandbox | Each of the six adapter calls works, or that tool stays on one-shot runs |
| E9 | Takeover round trip per tool | The session file is intact after headless, interactive, headless |
| E10 | One headless Claude process under kolo's sandbox gets runs from two rooms; the parent hands each to a subagent with `--forward-subagent-text`. Repeat for OpenCode, and find whether Codex has subagents | Both finish in parallel; the stream marks which subagent said what; the parent's context grows by summaries only; tokens per run no worse than separate runs |

## Decisions for the owner

| # | Decision | Recommendation |
|---|---|---|
| 1 | Accept that a live process is not the token fix, and measure first (E0, E1) | Yes. E1 spends tokens, so say when |
| 2 | Shape: headless under `kolo runtime-host` in one Belfry `terminal` (C), not a TUI driven by keystrokes (A), not `pipe` plus a companion (B) | C |
| 3 | Belfry is optional: the same host runs under the runner when Belfry isn't there | Yes. Everyday users and Linux runners shouldn't need Belfry |
| 4 | One terminal per agent (owner's direction); 15 minutes idle; 6 warm agents at most; a subagent cap per agent | Decided; tune the numbers after E4 and E10 |
| 5 | At the context cap: start fresh (today) or compact | Fresh for leads, whose wake request already carries what they need (V: run 5 README); try compaction for coders in E6 |
| 6 | One session across tasks, or a fresh session on task change inside the same process | One session if E6 shows a saving, else fresh on task change |
| 7 | Watch link on the agent (Agents page, profile), not in rooms: owner only, a link, never embedded | Yes |
| 8 | What the rendering shows: the agent's text and redacted steps, no raw tool output | Yes for the first version |
| 9 | Order of runtimes: Claude Code, then OpenCode, then Codex | Yes. Codex's app server is marked experimental |
| 10 | Takeover: phase 5, through a new interactive terminal with resume | Yes |
| 11 | Tell the Belfry project that `pipe` isn't needed for Agora, and send it E5's findings | Yes; the owner or the Belfry session files it there |
| 12 | The #0138 resume gap above: confirm and file in Agora | Yes, and ahead of this plan |
| 13 | Context across rooms: one session sees every room the agent is in | Accept for agents used only by you and your agents. For an agent in rooms with other people, keep connected services such as mail out of its process, and start a fresh session when it would carry one room's content into a room with different members |
| 14 | Subagents at chat and workspace access: add `Agent` to kolo's allow-lists | Yes, with a cap per agent in the system prompt |

## Not verified

- Anthropic's cache lifetime and prices as they apply to Claude Code on a subscription,
  and whether a resume keeps the cached prefix byte-identical (E0).
- The stream-json input format, interrupt and stop behaviour for Claude Code; the Codex
  app-server protocol; OpenCode's HTTP routes. `--help` names the modes, not the wire
  formats (E2, E8).
- Compaction controls for Codex and OpenCode.
- Start-up time per wake and memory per idle process (E2, E4).
- That Belfry's web UI lists and can watch a process created by `kolo` on the local tier;
  the Belfry facts dated 2026-12-12 in the brief were taken as given beyond the docs and
  source lines cited here (E5).
- Which parts of kolo's system prompt change per run (`prompt.go` audit).
- "API calls" (run 1) and "model turns" (run 5) being the same unit.
- The #0138 resume gap: read from the code, not reproduced.
