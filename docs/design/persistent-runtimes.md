# Persistent agent runtimes: organize the work, then run it in parallel

Status: plan, 2026-12-12. Nothing here is built, filed or decided. It builds on
`../Batty/docs/design/agent-ptys-agora-belfry.md` (2026-12-08, "the joint proposal"),
Belfry's `docs/agent-cli.md` and `docs/batty-integration.md` (Belfry at `7382f7c`), and
kolo's runner at `8767991` (`internal/kolo/runner/`, called `runner/` below).

**Issues:** milestone "Efficient runtimes", 0163-0184 (see `issues/Issues.md`). The owner chose to build phases 1 to 4 and then run one experiment of the whole thing (E14, 0184); E13 (0178) is an optional checkpoint after phase 1.

Every claim is marked **(V: source)** for verified, or **(A)** for assumed. CLI facts come
from `--help` on this Mac: Claude Code 2.1.346, codex-cli 0.177.3, opencode 1.19.5.

**Goal: fewer tokens and projects finished sooner.** Revised 2026-12-12 on the owner's
direction:

- one Belfry terminal per agent per room, so a terminal only ever holds what that room's
  members can see (revised again the same day; an earlier draft had one per agent);
- Belfry enforces resource limits and says when a new terminal would exceed them; kolo
  then shuts down idle terminals that aren't needed;
- the lead combines related issues into one task for a coder;
- the coder runs subagents to carry out work in parallel.

Organizing the work and running it in parallel are the plan's two efficiency levers.
Everything else serves them.

## Target: near parity with one Claude Code session

**Revised 2026-12-12 after E0.** Your own Claude Code session finished the 19-issue
benchmark in 14.05M tokens and 26.5 min; Agora took 47.37M and 49:49. The goal is to come
within about 1.5× on both while keeping what Agora adds: tasks, status in rooms, review,
and watching the work.

E0 (issue 0167) showed where the gap comes from. Keeping a process alive is not, by itself,
the saving: the model re-reads its whole context from the prompt cache every turn, live or
resumed, at a tenth of the input price. The gap is the **shape of the work**:

| | Direct session | Agora, run 5 |
|---|---|---|
| Sessions doing the coding | 1, working issue after issue | 19, one per task, each re-orienting (about 1M tokens each) |
| Coordination | none | about 15 lead wakes, each re-reading a growing session: 24.9M |
| Handoffs | none | about 15, half a minute to a minute each |
| Cache | warm: turns seconds apart | often cold: about 94k tokens rewritten per resumed run |
| Long context | compacted | capped, then a new session |

So Agora should work the way the direct session does: **one coder session works its queue
of tasks back to back**, compacting as it goes and using subagents for parallel work, while
the lead plans once and steps in only when needed. Persistence then keeps that loop alive
between messages (phase 2), which is what keeps the cache warm and lets people watch.

### The work loop

```
lead (fresh session per wake)
  plans once: groups issues into tasks (0163), orders them with waits_on,
  assigns each coder a queue
        │
        ▼
coder (one session for the queue, compacted, subagents for parallel issues)
  ┌─► claim the next ready task
  │   work its issues (in order, or as parallel subagents), verify, commit
  │   set needs_review with a reviewer ──────────────► reviewer woken (0152 flow)
  │   check messages: changes asked on an earlier task?   reviews in its own session,
  │     yes: fix that first                               in parallel with the coder
  └── no: next task                                       approved / changes_requested
        │                                                     │
        ▼                                                     │
  queue empty, or nothing ready (all waiting on review) ◄─────┘
    one-shot today: the run ends; the coder's next wake is a review result (status wake)
    persistent (phase 2): the session idles and the result arrives into it
        │
        ▼
lead woken only when: a coder is blocked, a review asks for changes twice,
a queue runs dry while issues remain, or new issues arrive
```

### Reporting and review stay as they are

- **Task complete:** the coder still moves each task through its statuses as it finishes
  it (`needs_review` with a reviewer, or `done` when the project doesn't review), with the
  per-issue status note from 0163. The room and the task thread show each one as it
  happens; the run's progress names the task it's on. Nothing waits for the queue to end.
- **Review:** `needs_review` wakes the reviewer as today (0152, status-driven tasks). The
  coder doesn't stop for it: it goes on to the next ready task. A later task that builds
  on the one under review may start on top of the unreviewed commit, since it's the same
  coder and branch line; if review then asks for changes, the coder fixes them before its
  next task.
- **Review results reach the coder** between tasks (it checks its messages at each task
  boundary), or, when its run has ended, as a status wake that resumes the same session.
  With persistence, they arrive in the live session.
- **The reviewer keeps one session per room** across reviews, by the same reasoning, so it
  orients once.
- **The lead** starts each wake from a fresh session with the board's state, instead of
  resuming its growing one, and isn't woken for routine handoffs (run 5: 24.9M tokens).

### What it should cost, and how we'll know

The coder's part should approach the direct session: one orientation, warm cache, compacted
context, plus Agora's instructions and status calls. The reviewer and the lead are extra; a
reviewer on a cheaper model keeps that small. E13 tests this before anything is built for
persistence: the 19-issue benchmark with one coder working its queue in one long run.
Within about 1.5× of 14.05M and 26.5 min, the shape is right and phase 2 is worth building;
well above it, we learn why first.

## The two levers

### 1. The lead combines related issues into one task

Run 5 shows what one task per issue costs (V: AgoraPlayground-results
`run5-2026-12-05/README.md`, "What the numbers say"):

- **Every task starts over.** Each coder task re-read AGENTS.md, issues/Issues.md, the
  issue and the code it touches: about 1M tokens per task, 19.6M for the coders in all.
  Claude Code's whole run used 14.05M.
- **Every handoff waits.** About 15 handoffs (a coder sets `done`, the lead wakes and
  assigns, the next coder starts and orients) each added half a minute to a minute.
- **Most issues were a chain.** Only about 6 of the 19 could overlap; within a milestone
  most issues depend on the one before.

A chain of related issues given to one coder as one task pays the orientation once and
has no handoffs inside it. The coder already has the files and decisions of issue N in
context when it starts issue N+1. Grouping 19 issues into, say, 5 tasks would remove
about 14 orientations and about 11 handoffs (derived; the real saving is measured in E6).

**What it takes (Agora, no Belfry needed):**

- **Lead prompt.** Today the lead is told "one task per free coder" (V: issue 0143; the
  lead rules in `runner/prompt.go`, rewritten in #0158). Add: group issues that depend on
  each other, or touch the same files, into one task, in order; keep unrelated issues in
  separate tasks so they can run in parallel; size a task so it finishes well inside the
  context cap.
- **A task that carries several issues.** The task names its issues in order, the coder
  resolves each one (one commit per issue, as the workflow already asks), and the task
  is done when all are. Whether today's task model can hold this without a schema
  change is unverified (A); a list in the task body may be enough at first.
- **The lead's wake carries the issue graph.** The wake request already lists free
  coders and the queue (V: #0153). Adding each issue's relations lets the lead group
  without reading every issue.
- **One worktree and session per task,** as today (V: `runner.go:1275-1301`, `:1307-1308`).
  A combined task is still one session key, so #0160's cap and compaction apply to it.

### 2. A coder runs subagents in parallel, in its room's terminal

A combined task still contains independent pieces: issues with no dependency between
them, the tests for one issue while the next is written, a review of the last commit. A
coder that lives in a persistent terminal can hand those to subagents and keep going.

- **Fewer tokens in the parent.** A subagent returns a summary, so the coder's context
  grows by the summary, not by the subagent's reading (A; E10). That keeps one long task
  inside the cap.
- **Faster.** Independent pieces run at once inside one coder, with no lead wake, no
  assignment and no new process between them.
- **Fewer coders needed.** One coder with three subagents does what three coders did,
  without three orientations. More coders remain useful only for truly separate areas.
- **Persistence makes it practical.** Subagents run inside the agent's process. A
  one-shot run that ends after one turn loses them; a process that stays alive across
  wakes keeps them and the parent's context between runs.

**What it takes:**

- **Subagents allowed at chat and workspace access.** kolo's allow-lists lack Claude's
  `Agent` tool today (V: `runner/command.go:164-165`, `:273`, `:279`).
- **Coder prompt:** run independent issues of a task as parallel subagents; run
  dependent ones in order; give each parallel subagent its own worktree when they touch
  the same files, then merge them in order.
- **A cap on subagents per agent,** in the prompt and in config where the tool allows
  it, since parallel subagents spend tokens in parallel.
- **Subagent activity in the stream,** so Agora's steps and the terminal view show who
  is doing what (Claude: `--forward-subagent-text`, V: `claude --help`).

### How the levers fit the rest

| Lever | Saves tokens | Saves time | Needs Belfry | Needs persistence |
|---|---|---|---|---|
| Lead combines related issues into one task | yes: fewer orientations | yes: fewer handoffs | no | no |
| Coder runs parallel subagents | yes: small parent context | yes: parallel work, no handoffs | no | helps: subagents and context outlive one run |
| Fresh lead wakes, fewer wakes (#0160, #0155) | yes: run 5's largest cost | some | no | no |
| Compaction at the cap | yes | no | no | no |
| Persistent process per agent per room | no by itself (below) | start-up per wake | optional | — |
| Belfry terminal | no | no | — | — |

Persistence and Belfry don't save tokens on their own. They make the two levers work
better (a coder that keeps its subagents and context across wakes) and let a person
watch and steer.

## Findings

1. **Organizing the work is the largest lever we haven't pulled.** One task per issue
   paid about 1M tokens of orientation and a handoff for each of 19 issues (V: run 5
   README). Combining related issues pays both once per group.
2. **Parallel subagents inside one coder replace parallel coders.** They do independent
   work at once without new orientations or lead wakes. kolo blocks them today at chat
   and workspace access (V: `runner/command.go:164-165`).
3. **Keeping a process alive saves no tokens by itself.** A live process and `--resume`
   send the same context on every model call, and the prompt cache doesn't care which
   process asks. What it adds is that the coder's subagents and context survive between
   wakes, no start-up wait, and a person can watch and take over. Details in "Tokens".
4. **The fix for the lead's waste is merged but not measured.** #0160 caps a resumed
   session at 100,000 tokens of context (V: `runner.go:2298-2312`, resolved in
   `9ef2da6`). No benchmark has run since (V: `ls AgoraPlayground-results`). Run 5
   estimates fresh lead wakes bring Agora from 3.4× to about 1.5× (V: run 5 README).
5. **Belfry's `pipe` kind isn't needed.** The runtime runs headless inside an ordinary
   Belfry `terminal`, under a small kolo host process that prints a readable view.
6. **Agora's server needs no change for the core.** One run stays one turn. The existing
   heartbeat, steps, progress and finish endpoints carry everything.
7. **Belfry's web UI can be linked but not embedded,** and only the Mac's owner can open
   it (V: `frame-ancestors 'none'`, `X-Frame-Options: DENY`,
   Belfry `Sources/BelfryWeb/BelfryWebServer.swift:296`). The link belongs on the agent.
8. **One terminal per agent per room keeps visibility simple.** Every room is private to
   its members, and an agent works in many rooms with different members. A terminal per
   agent per room holds only that room's work, so anyone allowed to watch it could
   already read the room. It also matches how kolo keys sessions today (per agent and
   room, or task, issue 0043), so session, sandbox and narrowing rules stay as they are. See "One
   terminal per agent per room".
9. **More terminals means resource limits matter.** Belfry already refuses creates past
   its limits with a `429` that says which limit and the caller's usage (V:
   batty-integration.md "Limits"). kolo answers that by stopping its least recently
   used idle terminal and retrying. See "Resource limits".

## Recommendation

1. **Organize the work now, without Belfry:** change the lead prompt to combine related
   issues into one task, let a task carry several issues, and give the lead's wake the
   issue graph. Measure it (E6).
2. **Allow parallel subagents now, without Belfry:** add `Agent` to kolo's allow-lists
   with a cap, tell coders to run independent issues as parallel subagents, and forward
   subagent activity to Agora's steps. Measure it (E10).
3. **Keep the lead's fixes going:** fresh lead wakes (#0160, merged), fewer wakes
   (#0155, #0143), compaction at the cap.
4. **Measure the whole:** re-run the 19-issue benchmark on today's build with 1 and 2 in
   place (E1), and on a project with more parallel work, as run 5 recommends (V: run 5
   README, "Recommended next steps").
5. **Then build persistent runtimes,** in small phases, Claude Code first, behind a flag
   that is off by default: one Belfry `terminal` per agent per room, the runtime headless as a
   child of `kolo runtime-host`, controlled over kolo's own socket, its subagents and
   context kept across wakes. People watch from a link on the agent. Without Belfry the
   same host runs under the runner, so Agora never depends on Belfry.

## One terminal per agent per room

**Every room is private to its members.** An agent works in many rooms, each with a
different mix of people. If one terminal served all of an agent's rooms, two things would
leak: the terminal view would show activity from rooms a viewer can't read, and the
agent's context would carry one room's content (payroll, say) into its answers in
another. So each agent gets one Belfry terminal for each room it works in. (An earlier
draft had one terminal per agent to save resources; this is the simpler rule to
understand and to enforce.)

```
   @elliot in room "payroll"  -> terminal 1 -> host -> session (payroll only)
   @elliot in room "site"     -> terminal 2 -> host -> session (site only) ─┬─ subagent: #12
                                                                            └─ subagent: #14
```

| | One per agent (previous draft) | One per agent per room (now) |
|---|---|---|
| Processes | one per agent | one per agent and room |
| Session | one per agent, across rooms | one per agent and room; kolo keys sessions per agent and room today, and per agent and task for task runs (V: `runner.go:1307-1308`, issue 0043) |
| What a terminal shows | every room the agent is in | one room, which its members can already read |
| Context across rooms | yes: a leak between rooms with different members | none |
| Parallel work | subagents | subagents, inside the room's terminal |
| Belfry labels | agent | `agora.agent`, `agora.room`, `runtime`, `agora.proc` |
| Watch link | on the agent | on the room's status entry |
| Resource cost | lowest | one process per active agent and room, bounded by limits (below) |

- **Tasks.** A task's runs go to the terminal of the room its task is announced in. A
  task's thread is in that room, so its members can already see it. Today a task run
  has its own session per agent and task. In the room's terminal, a new task either
  continues the room's session or switches to its own, which restarts the process with
  that session (decision 8). A combined task of related issues is one task, so this
  happens rarely.
- **Membership changes need nothing new.** A terminal holds only its room's work. A new
  member sees what the room's history shows them; a removed member loses the room and
  its watch link at once.
- **Rights by who woke the run stay as today.** The session fingerprint includes whether
  the owner (or their agents) started the run, and a change forces a fresh session (V:
  `runner.go:2354-2366`, `:1322-1326`). So mail read in an owner-started run is never in
  the context when another member wakes the agent in the same room. In a live process a
  fingerprint change stops the process and starts one with the other session.
- **Subagents stay in their room's terminal,** sharing its sandbox, worktree and rights.
- **Runs in different rooms can go in parallel.** Today kolo holds one lock per agent, so
  an agent's run in one room waits for its run in another (V: `runner.go:1108`). With a
  process per room, the lock can become per agent and room, bounded by run slots
  (decision 16).

**Subagents in each tool:**

| | Claude Code | Codex | OpenCode |
|---|---|---|---|
| How | the `Agent` tool; `--agents <json>` defines subagents for one session (V: `claude --help`) | not used by kolo: `codex agents` is a session browser (V: `codex agents --help`); `codex features list` (0.177.3) shows `multi_agent` (deprecated, on) and `multi_agent_v2` (stable, off), untested in `codex exec` (#0164) | the `task` tool starts its `general` or `explore` subagent as a child session (V: a real `opencode run`, 1.19.5, #0164) |
| Seen in the stream | each subagent event carries `parent_tool_use_id`; `--forward-subagent-text` adds its text and thinking (V: a real run, 2.1.346, #0164) | — | only the parent's `task` call, when the subagent has finished; not the child's tool calls (V: a real run, #0164) |
| Allowed by kolo | yes since #0164: `Agent` at chat and workspace access; full access allows everything | — | yes: OpenCode's defaults allow `task`, and kolo's permissions apply to the subagents (V: `opencode agent list` with kolo's config, #0164) |

## Resource limits

More terminals means a ceiling is needed. Belfry owns it; kolo reacts to it.

**What Belfry has today** (V: batty-integration.md "Limits", "Agent processes", agent-cli.md;
Belfry `main` at d3fe860, 2026-12-12):

- per creator 32 running terminals, of which at most 16 may be `agent` purpose; 128 on
  the server; 6 creates a minute per creator (burst 3) and 30 for the server;
- a refusal is `429 {"error":"terminal limit reached","limit","active","scope":"device"|"agent"|"server","usage"}`,
  or `429 create rate limit` with `Retry-After`, or `503 server at capacity`;
- `GET /v1/local/usage` gives the caller's usage (Belfry confirms it's the right pre-check);
- **activity times:** `lastOutputAt` and `lastInputAt` in `TerminalInfo`, now also kept in
  the terminal's record (0113), at most about 5 minutes behind for a terminal found `lost`;
  `lastControlledAt`, when the last controller detached (0111);
- **descriptions** (0110), see "How C works" step 1;
- **terminals an agent creates count as agent terminals** (0122): a terminal created by a
  process inside an agent terminal, and its descendants, can't reach Belfry's admin routes
  (pairing, devices, hand-off). kolo creates hosts from the runner, outside any agent
  terminal, with purpose `agent`, so nothing changes for kolo; it closes a way an agent's
  shell could have opened pairing;
- records no longer keep terminal titles (0126);
- process listings report memory (`physFootprint`) and the working directory per
  process (V: batty-integration.md "Processes: the working directory").

**What kolo does with it:**

1. Before creating, kolo checks its own warm cap (start at 12 terminals) and
   `GET /v1/local/usage`.
2. On `429 terminal limit reached`, kolo stops its least recently used terminal that has
   no turn in progress (graceful stop, session saved), then retries once; the same for
   `scope: server` and `503`. **A `scope` kolo doesn't know is treated as a generic
   terminal limit:** Belfry will add scopes (`client`, memory) and keeps the body's other
   fields stable through the v1 freeze (V: Belfry's reply). Other clients' terminals are
   never touched.
3. If every kolo terminal is mid-turn, the run waits in kolo's queue, shown in the room as
   queued (the same as "waiting for a runner slot" today, V: `docs/hosted-agents.md:103`),
   and starts when a terminal frees.
4. Separately from refusals, kolo stops terminals idle for 15 minutes (as a setting), and
   at once when the agent is removed from the room, the agent is disabled, or the room is
   retired. Nothing is lost: the next run resumes the saved session. kolo times idleness
   from its own turn ends; after a kolo restart it reads `lastOutputAt` from Belfry for
   the hosts it re-adopts.
5. kolo reports warm terminals to Agora, so the agent's activity can show "warm in 4
   rooms" and the owner can stop one.

**What Belfry will add** (filed after Agora's request; not built; after Belfry 0.1.0 unless
the owner moves them up; V: Dumont inbox 20261212-190915-Belfry.md):

| Belfry issue | What | How kolo uses it |
|---|---|---|
| 0114 | Owner-set limits, changed live with no restart from the local tier (`belfry limits`, `belfry limits set …`), and **per-client limits**, e.g. `belfry limits set --client kolo --terminals 12 --agents 12`, counted inside the per-creator and server limits and refused with `scope: client` | The owner sizes kolo's share of the Mac with Belfry's own command. kolo's warm cap can then default to its client limit from `GET /v1/local/usage` instead of its own setting |
| 0115 | Verify a client's name: on macOS the local peer's code signature, on Linux its executable path. Unverified names fall under the default per-client limit | **kolo is only ad-hoc signed today** (`codesign -dv`: `Identifier=a.out`, `adhoc,linker-signed`), so it would count as unverified. Decision 18 |
| 0116 | Memory budget: refuse an `agent` create when agent terminals' combined footprint, or memory pressure, passes an owner threshold, with its own `scope` | Handled like any refusal (step 2) |
| 0117 | Memory footprint and CPU per terminal, in `TerminalInfo` and `list --json` | kolo stops the heaviest idle terminal first, not only the oldest |

None of these block Agora: they matter from phase 3 (Belfry terminals), which comes after
phase 2.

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
| Coders re-orienting on each task | Not by itself: today a new task is a new session key (V: `runner.go:1307-1308`). Combining related issues into one task, with subagents doing the reading and compaction, is what helps. That is a session policy and works with `--resume` too | Some part of 18.8M; unmeasured (E6, E10) |
| Wakes that needed no model call (timed checks, replies) | No. Lever is #0155: 20 of 34 lead runs were "coders are free" checks (V: issue 0155) | Large for the lead |
| Start-up time per wake | Yes | No tokens; about 0.6-0.7 s per wake for Claude Code with an MCP server (0.6 s per live turn against 1.2-1.5 s per one-shot run; V: E2, `docs/experiments/runtimes/README.md`). Tokens per turn were identical in both modes |
| A message waiting behind a long run | Yes, if it is fed into the running turn | #0144's 6 min 11 s |

**Levers, in order of expected effect:**

| Lever | State | Belongs to |
|---|---|---|
| **The lead combines related issues into one task** | not filed; the lead prompt says one task per free coder (#0143, #0158) | Agora (prompts, tasks) |
| **Coders run independent work as parallel subagents** | blocked: `Agent` not in kolo's allow-lists | kolo, prompts |
| Measure after #0160 and the two levers (run 6) | not done | Agora, no code |
| Stop needless lead wakes; batch several events into one wake | #0155, #0143, #0144 open | Agora |
| Compact at the cap instead of only starting fresh. Claude Code has `--autocompact <auto\|tokens>`, minimum 100k (V: `claude --help`); the Codex and OpenCode equivalents are unverified | not built; nothing compacts today (V: issue 0160) | kolo |
| One session per agent and room across tasks, compacted, with subagents doing the reading | #0145 open | kolo |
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
   `controllerPolicy: creatorOnly`, purpose `agent`, display name such as `claude @elliot`, labels
   `agora.agent`, `agora.room`, `agora.proc` and `runtime`, tags `agora` and `agent.<runtime>`, client `kolo` (all built: V,
   agent-cli.md "Verbs", "As built"). Tags must be `[a-z0-9._-]`, 1-64 bytes, at most 32 per
   terminal (V: Belfry's reply, Dumont inbox 20261212-190915-Belfry.md).
   A **description** names it for people (Belfry 0110, built: V, batty-integration.md
   "Descriptions"): set at create (`description` in the local create request), for example
   `Agora · @elliot in #payroll-2027 · coder`, and updated with
   `PATCH /v1/local/terminals/{id}/description` as the queue moves on, for example
   `… · #0012 #0013 Upload retries`. One line, 1-256 bytes, no control characters; kolo
   builds it from Agora's own names and strips anything else. The web UI names the row by it,
   and records keep it after exit. It shows in Belfry's list to the Mac's owner only, who can
   read the room anyway.
2. The host starts the CLI headless as its child, inside the same Seatbelt wrapper and
   proxy kolo builds today (V: `runner.go:2080-2125`). It listens on a Unix socket in
   kolo's state folder (0700, peer uid checked).
3. The host writes a readable view to its own stdout, which is the PTY: the agent's text
   and the same redacted steps Agora shows, each line marked with its task and, for a subagent,
   which one (Claude: `--forward-subagent-text`). It strips control characters from anything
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
| Send a prompt | `{"type":"user","message":{"role":"user","content":"…"}}` on stdin (V: E2, `claude-stream`) | `turn/start` `{threadId, input:[{type:"text",text}]}` over stdio JSON-RPC (V: E8, `codex-appserver`) | `POST /session/{id}/prompt_async` `{model, parts, system?, tools?}` → 204 (V: E8, `opencode-serve`) |
| Detect idle | the `result` event; the process waits on stdin after it (V: E2) | `turn/completed` with `turn.status` (V: E8) | `session.status` busy, then `session.idle` (V: E8) |
| Interrupt | `{"type":"control_request","request_id":…,"request":{"subtype":"interrupt"}}`; result `error_during_execution`; session survives. SIGINT ends the process (V: E2) | `turn/interrupt {threadId, turnId}`; `turn/completed` status `interrupted` (V: E8) | `POST /session/{id}/abort`; `session.error` `MessageAbortedError`, then idle (V: E8) |
| Graceful stop | close stdin at a turn boundary: exits 0 in 0.3 s (V: E2) | stdio: close stdin, exits in 0.4 s; over `--listen unix://`: SIGTERM, 1.6 s (V: E8) | SIGTERM, immediate; sessions stay in its store (V: E8) |
| Resume | `--resume <id>` in a new process, context intact (V: E2, used today) | `thread/resume` on a fresh server, context intact (V: E8); `codex resume <id>` interactive (V) | a new server serves the stored session by id, context intact (V: E8); `-s <id>` (V, used today) |
| Take over | `claude --resume <id>` in a new terminal | `codex resume <id>`, or `codex --remote` onto the same server | `opencode attach <url> -s <id>` |
| Prototyped (0168, `docs/experiments/runtimes/`) | all verified, also under kolo's Seatbelt and proxy (E3): three turns, interrupt, `/compact` as a user message, idle after `result`, `--permission-prompts none` never blocks; a message during a turn is queued as the next turn. Usage: take `usage` or `model_usage_since_last_result`, not `modelUsage`/`total_cost_usd` (session running totals, even across `--resume`) | all verified, also under kolo's Seatbelt over `--listen unix://` (WebSocket) with `sandbox: danger-full-access`, `approvalPolicy: never`: zero approval requests; `config.mcp_servers` and `developerInstructions` on `thread/start`; `turn/steer`; `thread/compact/start`. Usage: `thread/tokenUsage/updated.last` is per model call; sum per `turnId`. Still experimental | all verified, also under kolo's Seatbelt: 401 without the password; per-message `system` and `tools`; `summarize`; a second prompt during a turn is queued. kolo's env scrub drops `OPENCODE_SERVER_PASSWORD` (the server then runs without auth: pass it after the scrub and check for 401); `--port 0` means 4096 |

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
- **In the room:** the runner sends the link with the run; the room's status entry shows
  "Watch". For now only the agent's owner can open it, because Belfry's web UI signs in
  with the Mac owner's passkey. Since a terminal holds only one room's work, letting the
  room's other members watch later is safe; it needs Agora to serve the view, because
  they can't sign in to the owner's Belfry. Rooms keep what they have today otherwise:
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
| Tools by who woke the run | connected servers are offered only when the owner (or their agents) started the run (V: `runner/mcpproxy.go:131`) | Unchanged: the fingerprint includes owner-or-not and a change forces a fresh session (V: `runner.go:2354-2366`, `:1322-1326`), so a change stops the process and starts one with the other session. The stable MCP endpoint also checks each call against the current run |
| #0138 narrowing | a flag on the run; the proxy and outward tools read it (V: `runner/types.go:302-304`, `runner.go:2108`, `mcpproxy.go:186-189`) | The flag moves to the process and is never cleared. It is also saved with the session, so a resume starts narrowed. It affects only that room's session |
| Sandbox paths | profile, working folder, files folder and proxy built per run (V: `runner.go:2080-2125`) | Fixed at start, per agent and room. A task's worktree in that room is under it. Subagents share it. The files folder becomes per process, with a subfolder per run |
| Per-run prompt parts | system prompt set at start (V: `runner/command.go:258`) | Anything that changes per run must travel in the user message. Which parts those are needs an audit of `prompt.go` (A) |
| Secrets | env and 0600 files | Same. The spec file is 0600 and deleted on exit. Belfry never logs or returns argv or env, and shows only the display name (V: batty-integration.md "Local tier"). Belfry's control secret stays with kolo |
| What observers see | redacted steps in Agora (V: `runner/steps.go:60`) | The rendering uses the same redaction. No raw tool output in the first version |
| Rooms with different members | separate sessions per room, so nothing crosses (V: issue 0043) | Unchanged: one terminal and session per agent and room. The MCP endpoint of a room's process refuses reads and posts for other rooms, so even a misled agent can't pull another room's content into this one (A: Agora MCP calls carry the room; to confirm) |

**A gap that exists today,** found while reading: the #0138 flag isn't stored with the
session (V: no such field in `runner/state.go`; `markUntrusted` is called only in
`mcpserve.go:56` and `mcpproxy.go:262`). So a run that resumes a session which read mail
appears to start un-narrowed, with the mail still in its context. This should be
confirmed with a test and fixed whatever happens to this plan. Confirmed and fixed in
issue 0166: the mark is saved with the session.

Same-user limits are unchanged: Belfry's secrets and kolo's socket stop mistakes and
confused agents, not malware running as the owner (V: agent-cli.md "Access is enforced by
Belfry").

## Lifecycle

- **Key:** agent, room and fingerprint. At most one live process per key.
- **Start:** on the agent's first run in the room. It resumes the saved session id if one exists and
  isn't over the caps (V: `runner.go:2305-2312`); otherwise fresh.
- **Idle expiry:** stop after 15 minutes with no turn, as a flag. Past the cache's
  lifetime a warm process saves only start-up time, so the default is about memory, not
  tokens. Tune after E2 and E4. Nothing is lost: the session id is saved, as today
  (V: `runner/state.go:14-35`).
- **Caps:** when a session reaches a cap, stop the process and start fresh, or compact
  (decision 7).
- **Graceful exit:** `Stop` at a turn boundary, then SIGTERM, then SIGKILL, each with a
  timeout. Per-tool details in the adapter table.
- **Also stop on:** agent disabled or deleted, profile switch (V: `runner.go:1328-1332`),
  fingerprint change, the agent removed from the room or the room retired, the person ending the terminal in Belfry or Batty (the
  host gets SIGHUP and stops cleanly; kolo treats it as a stop, not a failure).
- **kolo update:** the new worker finds hosts by Belfry label and client, or by the
  sockets in kolo's state folder, and reconnects. A terminal found `lost` after Belfry
  stopped without a hand-off keeps its record, description and last activity times
  (Belfry 0113), so kolo can tell the owner which room's agent it was and when it last
  worked. A host from an older kolo that speaks
  another protocol version is stopped at its turn boundary and restarted with resume.
  Today's drain rule stays for turns in progress (V: `runner/worker.go:22`).
- **Belfry hand-off:** every PTY process survives; streams end with "server restarting"
  (V: batty-integration.md "Restarts that keep every terminal"). The host and its socket
  are untouched. kolo reconnects only to post status.
- **Belfry stops or crashes:** hosts get SIGHUP and stop cleanly. The next run starts a
  new host and resumes.
- **Concurrency:** run slots still count turns in progress (3 by default,
  V: `runner.go:295-296`). The per-agent lock (V: `runner.go:1108`) can become per agent
  and room (decision 16). Subagents add parallel work inside a process that run slots
  don't see, so each agent gets a subagent cap. Warm terminals have a cap (start at 12)
  and Belfry's limits, handled as in "Resource limits".
- **Memory:** idle footprint per session: Claude Code ~56 MB per process; Codex ~80 MB for one thread in a server and ~1-2 MB more per extra thread, or ~62 MB per thread with a server each; OpenCode ~360 MB for a server with one to eight sessions, ~370 MB per server with a server each (V: E4, `docs/experiments/runtimes/README.md`).

## Phases

| Phase | What | Owner of the work | Depends on |
|---|---|---|---|
| 0 | **Efficiency, without Belfry or persistence** (0163-0167, 0174). Done and merged: combined tasks, parallel subagents, subagents held to the run's model, Codex settings in a profile, the #0138 mark kept on resume. E0 done | Agora (server, prompts, kolo) | nothing |
| 1 | **Work the queue like a direct session.** A coder works its queue of tasks in one session and one run, compacting instead of starting fresh, with a run budget sized for it (0175). Review and completion keep working while it does (0176). The lead plans once, wakes fresh, and is woken only for exceptions (0177). Gate: E13 (0178) | Agora (server, prompts, kolo) | phase 0 |
| 2 | **Persistent runtimes,** to keep the queue loop alive between messages: warm cache, review results and new work delivered into the live session, no start-up per wake. Prototypes (0168), adapter interface with a conformance test all three runtimes pass (0169), the Claude Code, OpenCode and Codex adapters in parallel (0170-0172), `kolo runtime-host` with the stable MCP endpoint and a lock per agent and room (0173), then review results and new work delivered into the live session (0181). Flag off until all three pass | Agora (kolo) | phase 1; E13 optional checkpoint |
| 3 | Host inside a Belfry terminal: create with labels, tags and a description naming the agent, room and current task (updated as the queue moves on), rendering, `attention` and `status`, re-adoption, limit handling (stop the least recently used idle terminal on `429`, queue when all are busy). Falls back to phase 2's mode when no Belfry socket is found (0179, 0180) | Agora (kolo). Belfry: nothing expected | E5 passes; Belfry's local tier on the runner's Mac |
| 4 | Watch link in the room: the run carries it; the room's status entry shows it to the agent's owner (0182). Later, room members through an Agora-served view. Then E14 (0184) | Agora (server and web) | phase 3 |
| 5 | Takeover and hand back (stop headless, interactive terminal with resume, exit, resume headless), as in the joint proposal (0183) | Agora (kolo), Batty for its Pane | E9; the `kolo runner` control socket |
| 6 | Feed a run into a running turn (#0144), so the parent can hand it to a subagent at once | Agora (server and kolo) | phase 2 |

Phases 0 and 1 are where the saving is: they give Agora the direct session's shape, and
need neither Belfry nor persistence. Phase 2 keeps that shape alive across messages, and
phases 3 to 6 let people watch and step in.

**Belfry work, to go to the Belfry project and not this repo:**

- None is required for phases 1 to 6 if E5 passes. Owner-set limits, a memory budget
  and resource use per terminal ("Resource limits") make phase 3 better and were
  requested on 2026-12-12.
- Tell Belfry that Agora no longer needs the `pipe` kind, so it can drop or delay it.
- If E5 fails on any point (a `kolo`-created process not listed in the web UI, exact
  spawn of the host, `creatorOnly` not holding against the browser), that is a Belfry
  issue to raise there.
- Optional: a larger create burst for one creator, if queued creates prove too slow.

**Experiments, with what counts as a pass:**

| # | Experiment | Pass |
|---|---|---|
| E0 | From run 5's usage rows (`get_usage`), split resumed runs' tokens into cache reads and cache writes | Known share of cache writes on warm resumes. If it is high, fixing that comes before everything else. **Done:** resumed runs were 93% cache reads and 6.7% writes (1.89M of 28.35M); see issue 0167 |
| E1 | Re-run the 19-issue benchmark on the current build with phase 0 in place, and a second project with more parallel work (run 5's recommendation) | Total tokens and wall time against run 1 and run 5. Check with the owner first: it uses a rationed week's tokens |
| E2 | `claude -p --input-format stream-json`: three turns, an interrupt mid-turn, stdin closed, then `--resume` of the same id in a new process. Compare per-turn usage with three `-p --resume` runs | Same or fewer tokens per turn; interrupt keeps the session; nothing lost on resume. Record the start-up time saved. **Done (0168):** identical tokens per turn, interrupt keeps the session, resume intact, ~0.6-0.7 s saved per wake; see `docs/experiments/runtimes/README.md` |
| E3 | The same process under kolo's Seatbelt profile and proxy, with `--permission-mode dontAsk --permission-prompts none` | No prompt ever blocks; sandbox and proxy behave as in a one-shot run. **Done (0168)** for all three long-lived modes: no prompt, approval or question ever blocked |
| E4 | Resident memory of 1, 4 and 8 idle headless processes per tool | A number, to set the warm cap and idle expiry. **Done (0168):** footprint per idle session: Claude ~55 MB per process; Codex ~80-90 MB for a server with 1-8 threads; OpenCode ~360 MB for a server with 1-8 sessions (~370 MB per server with a server each). Codex and OpenCode should keep many sessions per server |
| E5 | Through Belfry's local tier: create a terminal with a stand-in host (exact argv, env, cwd, `creatorOnly`), watch it at `#/t/<id>/observer` in the browser, try to type as the browser, run `belfry handoff`, end it from the web UI | Listed and watchable; browser input refused; survives hand-off; SIGHUP on end |
| E6 | Combined task: three dependent issues as one task for one coder, against three tasks, one per issue (with `--autocompact 100000` if the task nears the cap) | Fewer tokens and less wall time with the same results. Record orientation tokens per task and handoff time |
| E7 | Stable MCP endpoint: two turns with different run tokens, a call between turns, a turn after reading untrusted content | Calls go out under the right run; refused between turns; narrowing sticks |
| E8 | `opencode serve` with `run --attach`, and `codex app-server` from its generated schema: send, interrupt, idle, resume, under kolo's sandbox | Each of the six adapter calls works, or that tool stays on one-shot runs. **Done (0168):** all work for both, over the app-server protocol and the HTTP API (not `run --attach`); neither falls back |
| E9 | Takeover round trip per tool | The session file is intact after headless, interactive, headless |
| E11 | Limits: one agent in more rooms than Belfry's agent limit allows; a run in a new room when all terminals are idle, then when all are busy | Refused with `429`; kolo stops the least recently used idle terminal and the run starts; when all are busy the run queues and the room shows it; the stopped room's next run resumes its session |
| E12 | Isolation: one agent in two rooms with different members; from each room's process, try to read and post in the other room through the MCP endpoint | Refused both ways; each watch link opens only its own room's terminal |
| E10 | Parallel subagents: one coder with a task of three issues, two of them independent, runs those two as subagents (own worktrees) under kolo's sandbox with `--forward-subagent-text`. Against the same task done in order, and against three coders. Repeat for OpenCode; find whether Codex has subagents | Less wall time than in order; fewer tokens than three coders; the parent grows by summaries only; the stream shows which subagent did what; merges are clean |
| E13 | **Parity:** the 19-issue benchmark with phase 1 in place: the lead plans once, one coder works its whole queue in one long run (compacting, subagents for independent issues), a reviewer on each task. Against the direct session (14.05M, 26.5 min) and run 5 | Within about 1.5× of the direct session on tokens and wall time. Record tokens by role (lead, coder, reviewer), orientation, cache writes, and time waiting on review. Check with the owner first: it uses rationed tokens |
| E14 | **The whole thing:** the 19-issue benchmark with phases 1 to 4 on: lead plans once, coders work their queues in live runtimes in Belfry terminals with subagents, reviewers in room sessions, results into the live session, the owner watching | Within about 1.5× of 14.05M tokens and 26.5 min. Tokens by role, orientation, cache writes, start-up saved, terminals and limits, memory per terminal (0184) |

## Decisions for the owner

| # | Decision | Recommendation |
|---|---|---|
| 1 | **The lead combines related issues into one task** for a coder; unrelated issues stay separate tasks so they can run in parallel | Yes, in phase 0. File it in Agora |
| 2 | **Coders run independent work as parallel subagents,** in today's one-shot runs first: `Agent` in kolo's allow-lists at chat and workspace access, with a cap per agent | Yes, in phase 0, before any persistence work |
| 3 | Accept that a live process is not the token fix by itself; measure phase 0 first (E0, E6, E10, E1) | Yes. E1 spends tokens, so say when |
| 4 | Shape: headless under `kolo runtime-host` in one Belfry `terminal` (C), not a TUI driven by keystrokes (A), not `pipe` plus a companion (B) | C |
| 5 | Belfry is optional: the same host runs under the runner when Belfry isn't there | Yes. Everyday users and Linux runners shouldn't need Belfry |
| 6 | One terminal per agent per room (owner's direction); 15 minutes idle; 12 warm terminals; a subagent cap per agent | Decided; tune the numbers after E4, E10 and E11 |
| 7 | At the context cap: start fresh (today) or compact | Fresh for leads, whose wake request already carries what they need (V: run 5 README); try compaction for long combined tasks in E6 |
| 8 | A new task in a room: continue the room's session, or switch to the task's own session (restarting the process) | Switch, as today, unless E6 shows continuing saves tokens |
| 9 | Watch link in the room's status entry: the agent's owner now, room members later through an Agora-served view; a link, never embedded | Yes |
| 10 | What the rendering shows: the agent's text and redacted steps, no raw tool output | Yes for the first version |
| 11 | Order of runtimes: Claude Code, then OpenCode, then Codex | Yes. Codex's app server is marked experimental |
| 12 | Takeover: phase 5, through a new interactive terminal with resume | Yes |
| 13 | Belfry request: owner-set limits, a memory budget, resource use per terminal, a stable refusal shape; `pipe` not needed | Sent 2026-12-12. Belfry filed 0114-0117 and confirmed the refusal shape; all after Belfry 0.1.0 unless the owner moves them up. Agora needs them only in phase 3 |
| 14 | The #0138 resume gap above: confirm and file in Agora | Yes, and ahead of this plan |
| 15 | When Belfry refuses a create: stop kolo's least recently used idle terminal and retry; queue the run if all are busy; never touch other clients' terminals | Yes |
| 16 | Let an agent run in two rooms at once: the per-agent lock becomes per agent and room, still bounded by run slots | Yes; finishes projects sooner when one agent serves several rooms |
| 17 | Target near parity with a direct session (within about 1.5×); build persistence only if E13 shows the queue shape works | Yes (owner, after E0) |
| 18 | Sign kolo with a Developer ID so Belfry can verify it as client `kolo` (Belfry 0115), or leave it unsigned under Belfry's default per-client limit | Sign it when kolo gets a release process; until then unverified is fine, since the per-creator and server limits stay the hard caps |

## Not verified

- Anthropic's cache lifetime and prices as they apply to Claude Code on a subscription,
  and whether a resume keeps the cached prefix byte-identical (E0).
- ~~The stream-json input format, interrupt and stop behaviour for Claude Code; the Codex
  app-server protocol; OpenCode's HTTP routes~~ Verified in 0168 (E2, E8), also under
  kolo's sandbox (E3): `docs/experiments/runtimes/README.md`.
- ~~Compaction controls for Codex and OpenCode~~ Verified: `thread/compact/start` and
  `POST /session/{id}/summarize` (0168).
- ~~Start-up time per wake and memory per idle process~~ Measured in 0168 (E2, E4). Only
  Claude Code's start-up was compared with one-shot runs.
- Found in 0168, outside this plan: kolo's `claudeUsage` sums `modelUsage` and takes
  `total_cost_usd`, which Claude Code 2.1.346 reports as the session's running totals even
  across `--resume`, so resumed one-shot runs appear to over-report usage; and kolo's
  OpenCode runs load the user's global OpenCode config (its MCP servers included).
- Hours-long idle, many compactions in one process, and the stability of Codex's
  experimental app server across releases.
- That Belfry's web UI lists and can watch a process created by `kolo` on the local tier;
  the Belfry facts dated 2026-12-12 in the brief were taken as given beyond the docs and
  source lines cited here (E5).
- Which parts of kolo's system prompt change per run (`prompt.go` audit).
- "API calls" (run 1) and "model turns" (run 5) being the same unit.
- The #0138 resume gap: reproduced and fixed in 0166.
