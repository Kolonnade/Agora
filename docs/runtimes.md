# Long-lived runtimes: the adapter contract

kolo runs each hosted agent's turn by starting its CLI (`claude -p`, `codex exec`,
`opencode run`) and letting it exit (`runtime.Build` and `runtime.Parse`). The Efficient
runtimes milestone keeps a CLI process and its session alive between runs instead
(plan: [design/persistent-runtimes.md](design/persistent-runtimes.md)). This page is the
contract every runtime adapter keeps (0169), the plumbing they share, how each tool maps
onto it (from 0168's prototypes, [experiments/runtimes/README.md](experiments/runtimes/README.md)),
and the conformance test that holds all of them to the same behaviour.

**The adapters are in [Karyatid](https://github.com/Kolonnade/Karyatid)'s `runtime` package (0201).**
Agora calls it with its own names and policy. Paths below that start with `runtime/` are in
that repository: change them there, release it and raise the version in Agora's `go.mod`.
Names without a package (`Spec`, `Turns`, `Build`) are `runtime`'s.

**Who uses it:** `kolo runner --live-runtimes` (0173, 0181). Coder queue runs and reviewer runs
become turns of a long-lived process; everything else stays one-shot. A coder's queue is one turn
however many tasks it holds: the turn plans them and runs independent ones as parallel subagents
inside the process, and tasks assigned meanwhile queue no turn of their own (0192, see
[status-driven tasks](status-driven-tasks.md#working-a-queue-0175-0176)). The host, the MCP
endpoint and the lifecycle are described in [The host (0173)](#the-host-0173) below and in
[kolo.md](kolo.md#live-runtimes-0173-0181-0179-0180-0187).

## Where it lives

| | |
|---|---|
| `runtime/runtime.go` | the `Runtime` interface, `Spec`, `Turn`, `Delivery`, `Event`, `Capabilities`, errors, `NeedsRestart` |
| `runtime/build.go`, `oneshot.go` | `Build` and `Parse`: a one-shot run's command line and answer; the adapters take their flags, permission rules and MCP config from `Build` too |
| `runtime/steps.go` | `StepExtractor`: tool calls to redacted one-line steps |
| `runtime/registry.go` | `Register`, `Lookup`, `Registered` |
| `runtime/turns.go` | `Turns`: turn bookkeeping and the event channel every adapter uses |
| `runtime/process.go` | `StartProcess`: the child under the sandbox, proxy and scrubbed env; graceful stop, TERM, KILL |
| `runtime/lines.go` | `ReadLines`, `LineWriter` (JSON lines), `FreePort`, `Secret`, `NewSessionID` |
| `runtime/fake.go` | the fake runtime (adapter and CLI) for tests, Agora's included |
| `runtime/runtimetest/` | the conformance scenario (`Run`) and the MCP stub |
| Karyatid's other packages (0200) | the sandbox, proxy and environment scrub (`confine`), redaction (`redact`), the loop and stall guards (`guard`), token counts (`usage`), sign-in retries (`authretry`), the Codex mirror (`codexhome`), finding the CLIs (`detect`) |
| `internal/kolo/runner/agora.go` | Agora's names for Karyatid: the MCP server `agora` and `AGORA_RUN_TOKEN`; what is never passed to an agent, always denied, write-protected and redacted. **Call its functions (`runner.CleanEnv`, `NewSandbox`, `NewJail`, `NewSpec`, `Redact`, …), never the library's own of the same name**: the library knows no `AGORA_KEY` |
| `internal/kolo/runtimehost/` | `kolo runtime-host`: the host process (`host.go`), its protocol (`protocol.go`), the runner's client and `Manager` (`client.go`, `manager.go`) |
| `internal/kolo/runner/livehost.go` | what the runner sees of a host: `LiveHosts`, `LiveHost`, `LiveSpec`, `LiveEvent` |
| `internal/kolo/runner/liverun.go`, `livemcp.go` | the runner side: which runs go live, the pool and lifecycle, one turn per run, the per-process MCP endpoint |

The runner builds one-shot commands with `runtime` itself, and gives live runs to
`runtimehost`, which holds the adapters: it talks to it over its socket through the
`LiveHosts` interface (`cmd/kolo` wires in `runtimehost.Manager`). `runtimehost` imports
`runner`, never the other way round.

## The interface

```go
type Runtime interface {
    Start(ctx context.Context, spec Spec) error           // launch; ctx bounds the start only
    Send(ctx context.Context, turn Turn) (Delivery, error) // Started, Queued or Steered
    Interrupt(ctx context.Context) error                   // stop the turn, keep the session
    Events() <-chan Event                                   // valid before Start, closed after KindExited
    Idle() bool                                             // no turn running or waiting
    Compact(ctx context.Context) error                      // idle only; blocks until done
    Stop(ctx context.Context) error                         // turn boundary, close or TERM, then KILL
    SessionID() string                                      // what a later Start resumes
    Capabilities() Capabilities
}
```

One `Runtime` value is one process's life with one session. **Resume** is a new `Runtime`
started with `Spec.ResumeID`.

**`Spec`** is what's fixed for the process's life: `Runtime`, `Bin`, `Name`; `Home`,
`WorkDir`, `StartDir`, `Scratch`, `StateDir` (0700, for config files with secrets), `Deny`;
`Confine` (a `*confine.Sandbox` from `runner.NewSandbox`, or nil for unconfined), `Outer`, `NetHosts`, `CodexNetwork`,
`UnsandboxedShell`, `Access` (always the runner's decision, `Policy.Decide`; empty would mean chat); `System`, `Model`, `Effort`, `Compact`, `Skills`; `MCPURL` and `MCPSecret` (the
per-process bearer, never in argv); `SessionID` (kolo's id for a fresh session, Claude
only) or `ResumeID`; `Env`, already scrubbed by `runner.CleanEnv`; `CodexHome`,
`CodexEnvHome`; `Steps` (a `*StepExtractor`, or nil for one built from the folders);
`Stderr`, `Logf`, `StopGrace`. `runner.NewSpec` adds Agora's: `MCPName`, `TokenEnv`, `ClientName`,
`HomeDeny`, `StepLabel` and `Redactor`.

`Spec.Job()` turns the spec into a one-shot `Job`, so an adapter takes the flags,
tool lists, settings, MCP config file and permission rules from `Build` rather than
copying them: Claude Code's arguments, OpenCode's `OPENCODE_CONFIG_CONTENT`, the Codex
profile. The MCP bearer in them is `MCPSecret`.

**`Turn`**: `ID` (kolo's id: the run's), `Text`, and per-turn rights `System` and `Tools`
(only where `RightsPerTurn`).

**`Event`** kinds:

| Kind | Carries | When |
|---|---|---|
| `step` | `Step` (`runtime.Step`: redacted one-line text, tool), `TurnID` | each tool call, as one-shot runs post to `/steps` |
| `text` | `Text`, `TurnID` | each whole assistant message (not deltas) |
| `usage` | `Usage` (`*usage.Usage`), `TurnID` | once per turn, just before its turn end; **this turn's**, never the session's running total |
| `turn_end` | `Status` (`completed`, `interrupted`, `failed`), `Text` (final reply), `Err`, `Usage` | once per turn Send accepted as Started or Queued |
| `compacted` | `Usage` when reported | a compaction finished; never a turn end |
| `exited` | `ExitCode`, `Err`, `SessionID` | last, then the channel closes |

Adapters fill `Usage`'s token fields, `CostUSD` when the tool reports one, `Model`, `Turns`
(model calls) and `ToolCalls`; the runner adds the cost kind and session fields when it
finishes a run with it.

## Fallbacks and capabilities

| Capability | When true | When false (the fallback the interface defines) |
|---|---|---|
| `Steer` | a message during a turn joins it: `Send` returns `Steered`, no turn end of its own | it waits for the turn boundary and runs as the next turn: `Send` returns `Queued`, it gets its own `turn_end` |
| `NativeQueue` | the tool queues it (write it now, `Turns.Queue`) | the adapter holds it (`Turns.Hold`) and sends it when `Turns.End` returns it |
| `RightsPerTurn` | `Turn.System` and `Turn.Tools` apply to one turn | `Send` refuses them with `ErrRightsPerTurn`; the caller stops the process and starts one with the other session (`NeedsRestart`) |
| `Subagents` | the tool runs subagents in parallel in the process | the agent is told to work in order |
| `SharedProcess` | one server can hold many sessions (0173 may share one per agent) | one process per session |

The rest of the contract (`runtime.go` has it in full):

- `Interrupt` ends the running turn as `interrupted`; turns waiting for the boundary end
  `interrupted` too and never start. Idle, it does nothing.
- `Compact` while a turn runs returns `ErrBusy`.
- `Stop` waits up to its ctx for the running turn (interrupt first not to wait), then
  closes the tool's input (or SIGTERM), SIGTERM after `StopGrace`, SIGKILL after another.
- A process that dies on its own fails the running and waiting turns, then `exited`.
- After exit, `Send`, `Interrupt` and `Compact` return `ErrExited`.

What each tool is expected to declare:

| | Claude Code | Codex | OpenCode |
|---|---|---|---|
| `Steer` | no | **yes** (`turn/steer`) | no |
| `NativeQueue` | no (0170): two messages queued on stdin are merged into one turn with one `result`, and an interrupt doesn't cancel them, so the adapter holds them | n/a | no: a second `prompt_async` runs in the same busy period with one `session.idle`, so hold it |
| `RightsPerTurn` | no: restart with the other session | no (unverified; `turn/start` may take more) | **yes** (per-message `system`, `tools`; a change costs a cache miss) |
| `Subagents` | yes (Agent) | no | yes (task) |
| `SharedProcess` | no | yes | yes |

## Shared plumbing

- **`StartProcess(spec, bin, args, env, pipes)`** starts the child exactly as one-shot runs
  start a CLI: `spec.Confine` wraps it (kolo's Seatbelt or bubblewrap profile and, under
  Seatbelt, the allow-list proxy whose variables it adds), the environment is `spec.Env`
  (scrubbed) plus `env` (what the tool needs after the scrub), its own session (`Setsid`:
  its own process group and no controlling terminal, so a host in a Belfry terminal can't
  have its CLI stopped by SIGTTOU/SIGTTIN, 0189), a 64 KB stderr tail for errors. It
  outlives the start's ctx. `Process.Stop(ctx, graceful)` escalates graceful, SIGTERM,
  SIGKILL. Every 2 s it checks that the process isn't stopped (state T); a stopped one is
  resumed with SIGCONT and reported through `Spec.Alert` (the host's view, and a `notice`
  event the runner logs as `live <key>: the CLI (pid N) was stopped …`).
- **`confine.Sandbox`** (made with `runner.NewSandbox`) builds that confinement without a `*Runner`,
  as for one-shot runs (CLI state, toolchains, working, scratch and state folders, deny, allow and
  write-protected globs, cross-session sockets closed), plus `Keychain`, `Checkouts`, `RW`,
  `RO`, and the proxy with `Hosts` and the #0138 `Narrow`/`NarrowHosts`. The runner fills
  it from the run with `Runner.sandbox` for both (`Sandbox.Prebuilt`), so a live process is
  confined exactly as a one-shot run would be.
- **`Turns`** keeps the contract's bookkeeping: `Begin`, `Queue`, `Hold`, `End` (one usage
  and one turn end, then the next turn), `DropWaiting`, `Fail`, `Exit`, `WaitIdle`, and the
  event channel. The fake adapter shows the whole pattern in about 150 lines.
- **`ReadLines`/`LineWriter`**: JSON lines (Claude's stream-json, Codex's stdio JSON-RPC).
- **`FreePort`**: OpenCode's `--port 0` listens on 4096, not a free port.
- **`Spec.Extractor()`**: the run's step extractor. Claude Code's live stream is the
  one-shot stream-json, so `Feed(line)` works unchanged; the others map each tool call to a
  name and input and call `ToolStep(id, name, input, parent)` for the same redacted text.

## Per tool (from 0168)

Versions verified: Claude Code 2.1.346, codex-cli 0.177.1, opencode 1.19.5. All three
worked under kolo's Seatbelt profile and proxy with no prompt or approval ever blocking.

### Claude Code (0170)

| | |
|---|---|
| Start | `Build(Claude, bin, spec.Job())`, then replace `-p <prompt>` with `-p --input-format stream-json` (keep `--output-format stream-json --verbose --forward-subagent-text`); add `--replay-user-messages` (a `user` line with `isReplay` says when a queued message is taken) and `--session-id spec.SessionID` when fresh (`Build` adds `--resume` for `ResumeID`). `Build` writes the MCP config (Bearer `MCPSecret`, 0600, StateDir) and adds `CLAUDE_CODE_SUBPROCESS_ENV_SCRUB` and the subagent model variables to `inv.Env`: pass that as `StartProcess`'s env. No `initialize` is needed; the session starts on the first line |
| Send | `{"type":"user","message":{"role":"user","content":"…"}}` |
| Turn end | `{"type":"result"}`: `subtype` `success` → completed; `error_during_execution` after kolo's interrupt → interrupted; else failed. `result` is the reply |
| During a turn | **hold it** (`Turns.Hold`) and write it at the running turn's `result` (0170). Claude Code would queue it, but two queued messages run as **one** turn (`"SECOND\nTHIRD"`, one `result`) and an interrupt doesn't cancel queued messages (`still_queued` empty, they run afterwards, `cancelQueued` or not). Holding keeps one turn end per turn and lets an interrupt drop waiting turns unsent |
| Interrupt | `{"type":"control_request","request_id":"…","request":{"subtype":"interrupt"}}` → `control_response` success (`still_queued`), then the `result` (`error_during_execution`, `terminal_reason` `aborted_streaming`) in 10-20 ms. **Not SIGINT**: that ends the process. Held turns end `interrupted` at once, unsent |
| Compact | `/compact` as a user message: `system/status` compacting, `system/compact_boundary`, then a `result` `success` with zero `usage` (its `model_usage_since_last_result` has the compaction's own tokens: they go on `compacted`). Don't `Begin` a turn for it; turn that `result` into `compacted`. A `Send` during it waits for it (a turn behind it would make an interrupt stop the compaction). A `compact_boundary` without kolo's `/compact` (`--autocompact`) is `compacted` too |
| Stop | close stdin at a turn boundary: exits 0 in 0.2-0.3 s |
| Resume | `--resume <id>`; the session id stays the same |
| Usage per turn | `result.usage` (`input_tokens`, `cache_creation_input_tokens`, `cache_read_input_tokens`, `output_tokens`) and `model_usage_since_last_result` per model (cost, subagents included). **Never** `modelUsage` or `total_cost_usd`: session running totals, carried across `--resume`. |
| Steps | `spec.Extractor().Feed(line)` (the one-shot parser) |
| Gotchas | `system/init` comes at **every** turn: don't reset state on it. Rights per turn: no, restart (`NeedsRestart`). `Keychain` on the Sandbox unless `CLAUDE_CODE_OAUTH_TOKEN`/`ANTHROPIC_API_KEY` |

### Codex (0172)

| | |
|---|---|
| Start | `codex app-server` over stdio (one JSON-RPC 2.0 object per line; closing stdin stops it). `--listen unix://PATH` is WebSocket over a 0600 socket, for attaching later; not needed here. Env: `CODEX_HOME` = a mirror in `StateDir` (`codexhome.Mirror`: `Link`, and `Relink` at exit), `AGORA_RUN_TOKEN` = `MCPSecret` |
| Handshake | `initialize` `{"clientInfo":{"name":"kolo",…},"capabilities":{"experimentalApi":true}}`, then the `initialized` notification |
| Session | `thread/start` `{model, cwd, approvalPolicy:"never", sandbox:"danger-full-access" under the outer sandbox (Codex's Seatbelt can't nest; else "workspace-write"), developerInstructions: spec.System, config:{model_reasoning_effort, model_auto_compact_token_limit, mcp_servers:{agora:{url, bearer_token_env_var:"AGORA_RUN_TOKEN", default_tools_approval_mode:"approve"}, <user's servers>:{enabled:false}}, features:{apps:false}}}` → `thread.id` (`features.apps` false keeps the built-in `codex_apps` server from starting). `config` takes `config.toml`'s keys (what `Build` writes as TOML in a one-shot run's profile; the adapter makes the sandbox mode and `config` from the same `Job`) |
| Send | `turn/start` `{threadId, input:[{type:"text",text}], effort}` → `turn.id` at once; map it to `Turn.ID` |
| Turn end | `turn/completed` `turn.status` `completed`/`interrupted`/`failed` (`turn.error`); the reply is the last `agentMessage` item (`phase` `final_answer`) |
| During a turn | `turn/steer` `{threadId, expectedTurnId, input}` → `Steered`. If it fails because the turn just ended, `turn/start` it: `Started` |
| Interrupt | `turn/interrupt` `{threadId, turnId}` → `{}`, `turn/completed` interrupted in ~10 ms |
| Compact | `thread/compact/start` → `{}`; it runs as a turn of its own (`turn/started`, a `contextCompaction` item, zero usage, `turn/completed`). Swallow that turn; emit `compacted` |
| Stop | close stdin (0.4 s) |
| Resume | `thread/resume` with the thread id, the same params as `thread/start`, and `excludeTurns: true` (full history hydration is deprecated) |
| Usage per turn | `thread/tokenUsage/updated` `tokenUsage.last` is **one model call**, and after `turn/interrupt` the interrupted turn gets an update whose `last` **repeats the previous turn's call** with `total` unchanged: so the adapter takes the growth of `total` per update, by `turnId` (`last` only before a resumed thread's first update). `inputTokens` includes `cachedInputTokens` (fresh = input − cached − cacheWrite, as `usage.FromCodex` does). An interrupted model call is never reported. No cost: `usage.CodexPriced` prices it as one-shot runs do |
| Steps | `item/started` items, camelCase unlike `exec --json`: `commandExecution` (`command`) → `ToolStep(id, "command_execution", {command})`; `mcpToolCall` → `server+":"+tool` with `arguments`; `fileChange` → "Editing <path>"; `webSearch` |
| Gotchas | Server requests (`…/requestApproval`, `elicitation`, `requestUserInput`): none with `approvalPolicy: never`; the adapter declines any. Interrupted in its first second, a turn often has only a `commentary` message: the turn end's text falls back to it when there is no `final_answer`. gpt-6-luna at low effort refuses the scenario's 3,000-line turn within a second, so the conformance test interrupts Codex in `sleep 60` instead (`Setup.LongTurn`). The protocol is marked experimental: `codex app-server generate-json-schema --experimental` gives the schema per release. Subagents: none, so work runs in order |

### OpenCode (0171)

| | |
|---|---|
| Start | `opencode serve --hostname 127.0.0.1 --port <FreePort()>`; wait for `opencode server listening on http://…`. Env after the scrub (it drops both): `OPENCODE_SERVER_PASSWORD` = `Secret(16)` and `OPENCODE_CONFIG_CONTENT` from `Build(OpenCode, …).Env` (MCP with `{env:AGORA_RUN_TOKEN}`, permission per access, instructions file); `AGORA_RUN_TOKEN` = `MCPSecret`. **Check that a request without the password gets 401 before using the server**: without the variable it runs open |
| Session | `POST /session {"title":…}` → `id`; resume: `GET /session/{id}` 200 on the new server (sessions live in `~/.local/share/opencode`). Basic auth, user `opencode` |
| Send | `POST /session/{id}/prompt_async` `{model:{providerID,modelID} (split spec.Model at the first "/"), parts:[{type:"text",text}], variant: effort, system?, tools?}` → 204 |
| Turn end | `GET /event` (SSE `data: {"type","properties"}`; filter on `properties.sessionID`, `.info.sessionID`, `.part.sessionID`): `session.status` busy, then `session.idle`. Wait for busy before idle: abort sends **two** `session.idle` |
| During a turn | hold it (`Turns.Hold`), send at `session.idle` |
| Interrupt | `POST /session/{id}/abort` → `true`; `session.error` `MessageAbortedError`, then idle. The aborted request stays in the session and the free model answered it on the next turn: say in the next prompt that it was stopped |
| Compact | `POST /session/{id}/summarize {providerID, modelID}` blocks until done (8-14 s), `session.compacted` |
| Stop | SIGTERM (`Process.Stop(ctx, nil)`), immediate |
| Usage per turn | the sum of the turn's assistant messages' `info.tokens` (`input`, `output`, `reasoning`, `cache.read`, `cache.write`) and `info.cost`, from `message.updated` or `GET /session/{id}/message` |
| Steps | `message.part.updated` with a tool part (`tool`, `callID`, `state.input`) → `ToolStep(callID, tool, input, "")`; MCP tools are `agora_<tool>` |
| Gotchas | `OPENCODE_CONFIG_CONTENT` is merged over the owner's global config, its MCP servers and plugins included (open issue 0186): keep what one-shot runs do. Per-message `system`/`tools` break the prompt cache (~6-17k uncached input against ~100) |

**The adapter (0171)** is `runtime/opencode.go` (the session) and `opencode_server.go`
(the `opencode serve` process). Choices it made:

- The server's environment is `openCodeServerEnv`'s (password, kolo's config with
  the owner's MCP servers turned off by name, `OPENCODE_PURE` unless
  `Spec.OpenCodePlugins`) plus `AGORA_RUN_TOKEN`; `Spec.Job()` passes `Home` and `Env`
  so `Build` finds the owner's configs. `GET /mcp` then shows `agora` connected
  and the owner's servers `disabled` (`TestOpenCodeLiveMCP`).
- Every request, `/event` included, carries `?directory=<Spec.Dir()>`; OpenCode keeps an
  instance per folder and `/event` only carries that folder's events. The password is
  also written 0600 to `StateDir/opencode-server-password` (for 0173's re-adoption) and
  removed at exit.
- The first turn after an interrupted one opens with a synthetic text part saying the
  previous request was stopped and must not be continued; a resumed session whose last
  assistant message was aborted gets it too.
- `Compact` returns only after `session.compacted` **and** the idle that ends the
  summary's busy period, so that idle can't end the next turn. `Send` during a
  compaction waits for it.
- An abort that comes before the prompt went busy, or a lost event, is settled with
  `GET /session/status` 3 s after `Interrupt` (and after a stream reconnect).
- An unexpected `permission.asked` is answered as `opencode run` would (`once` with
  workspace or full access, `reject` with chat); `question.asked` is rejected.
- Sharing: `ocServer` routes each event to its session by `sessionID`, so several
  adapters can attach to one server (`openCode.attach(ctx, srv, false)`; then `Stop`
  only detaches). Everything per server (config: instructions, MCP endpoint and bearer,
  permissions) must be the same for the sessions sharing it, so share one per agent
  and access level, not across agents. Rooms in other folders get one `/event` stream
  each (or switch to `/global/event`).
- Subagents (task) run in child sessions: their tool calls and tokens are not in the
  parent's events, as in one-shot runs.

## Adding an adapter

In Karyatid:

1. One file in `runtime/` (`claude.go`, `codex.go`, `opencode.go`)
   with the adapter and `func init() { Register(Claude, func() Runtime { return &claude{turns: NewTurns(256)} }) }`.
   Copy the shape of `fake.go`: `Start` with `StartProcess`, a reader goroutine mapping the
   tool's messages onto `Turns`, `Send`/`Interrupt`/`Compact`/`Stop` as in the table above.
2. Unit tests from recorded lines (0168's `docs/experiments/runtimes/results/` here and the
   programs there show every message).
3. `KARYATID_RUNTIME_CONFORMANCE=<name> GOWORK=off go test -v -run TestConformance ./runtime`
   passes. The test finds the adapter by name.

Then a new version of Karyatid in Agora's `go.mod`.

## Conformance

`runtimetest.Run` runs one scenario as numbered subtests (a failure skips the rest):

1. **start** with a system prompt (a codename) and an MCP endpoint (the stub's
   `whisper` tool behind a bearer);
2. **a turn that calls the MCP tool**: the reply has the tool's word and the codename; the
   stub saw the call with the bearer; it tells the marker word;
3. **a message during a turn** ("count to 40", then "reply STEERED"): `Steered` with one
   turn end, or `Queued` with its own turn end after the first, as `Capabilities` say;
   per-turn rights refused with `ErrRightsPerTurn` unless supported;
4. **interrupt** a long turn (`Compact` during it is `ErrBusy`; `Interrupt` idle is a no-op):
   it ends `interrupted`, the runtime goes idle;
5. **steps and per-turn usage**: a step for the MCP call, every step and usage has a turn
   id, one usage per turn before its turn end, matching it, tokens on completed turns;
6. **compact**: `compacted`, idle, no turn end;
7. **stop**: `exited` last, the channel closed, `Send` then `ErrExited`;
8. **resume in a new process** with `ResumeID`: the marker word is recalled, the session id
   is the same, and the turn's tokens are below the earlier turns' together (a running total
   would not be).

Run it in Karyatid:

```sh
# CI: the fakes ("fake" holds for the boundary, "fake-steer" steers), under the sandbox where it works
GOWORK=off go test -v -run TestConformanceFake ./runtime

# The real CLIs (cost tokens; cheap models by default)
KARYATID_RUNTIME_CONFORMANCE=claude,codex,opencode GOWORK=off go test -v -run TestConformance -timeout 30m ./runtime
KARYATID_RUNTIME_CONFORMANCE=all …
KARYATID_RUNTIME_CONFORMANCE_CLAUDE_MODEL=sonnet KARYATID_RUNTIME_CONFORMANCE_CODEX_EFFORT=medium …
```

Without the variable the real test is skipped with that hint; a runtime without an adapter
yet, or not installed, is skipped with the reason. Default models: Claude `haiku`, Codex
`gpt-6-luna` at effort `low`, OpenCode `opencode/deepseek-v4.1-flash-free`. Each runs with
chat access, a scrubbed environment and, when `confine.OuterSandbox` works (not inside
another sandbox), the Seatbelt profile and proxy with the runtime's provider hosts.

Agora's own side of it with the real CLIs is `TestSmokeLiveQueue` (`AGORA_RUNNER_SMOKE=1`, see
`internal/kolo/runner/smoke_live_test.go`); with the fakes, `TestLive*` and the tests in
`internal/kolo/runtimehost`.

## The host (0173)

`kolo runtime-host --socket PATH` holds one adapter for one key (`<agent>/<scope>`). The
runner worker starts it as a child (`runtimehost.Manager`), with the socket in
`<runner dir>/hosts/` (0700; the host refuses another folder mode, and checks the peer's uid
on each connection, as the client does). Its stdout and stderr go to
`hosts/<key-hash>.log`: a readable, redacted view of the session, which 0179 shows in a
Belfry terminal (below). It serves one controller. When the controller disconnects, or on SIGTERM, SIGHUP
or SIGINT, it stops the runtime at the turn boundary (interrupting after 30 s) and exits.

**Protocol, version 1:** JSON lines over the socket. A request is
`{"op", "id", …}`, and each gets one `{"op":"result","id","ok","error",…}`. Events stream as
`{"op":"event","event":LiveEvent}`.

| op | does |
|---|---|
| `hello` | version check (`version` must equal 1); returns the host's pid |
| `start` | `spec` (`runner.LiveSpec`) and `adapter`: builds `runtime.Spec` (with `runner.NewSpec`) and the sandbox, starts the runtime; returns the session id |
| `send` | `turn` (the run id) and `text`: returns the delivery, `started`, `queued` (held) or `steered` |
| `interrupt`, `compact` | passed to the adapter |
| `narrow` | the #0138 mark: the proxy's `Narrow` flips to the narrowed host list |
| `stop` | `grace_ms`: stop at the boundary, then TERM and KILL |
| `status` | session id, pid, busy |

A runner and host of different versions refuse each other at `hello`. A kolo update
reaches live processes by **clean stop with resume**: `kolo runner reload` drains the old
worker, which stops its hosts at their turn boundaries. The new worker resumes each saved
session in a new host at its next run, so there is no re-adoption of a running host.

**The MCP endpoint** (`runner/livemcp.go`) stays in the runner, as does the run token.
`Bind(run)` at each turn's start points it at that run's tool server (built by `buildMCP`,
the same as a one-shot run's) and lease; `Unbind` at the turn's end. A `tools/call` with no
bound run, or after the bound run's lease ended, gets JSON-RPC error -32001.
`initialize`, `ping`, the `*/list` methods and notifications are answered from the last
binding, because the CLI lists its tools once at start. The first run is bound before the
process starts.

**The Tart VM gateway** (`runner/vmgate.go`, 0148, 0187) works the same way for an agent
granted Tart. `vmGate` is the listener (127.0.0.1, a secret, the `tart`, `tart-lease` and
`tart-golden` links in `<scratch>/.kolo-vm-live-<hash>`), started by `openLive` for the
process's life and put in its environment (`KOLO_VM_GATE`, `PATH`). `vmRun` is one run's use
of it: the lease, its clones, the folders it may share. `liveProc.bindTurn` binds the MCP
endpoint and the gateway together (`vmGate.Bind(run ctx, run, ws)`), and `unbindTurn`
unbinds both at the turn's end; the unbound run's VMs are stopped and deleted and its lease
released in the background (`vmGate.Close` waits for that). With no run bound every call
gets "refused between turns" (exit 2). The process's end closes the gateway. A one-shot run
binds its own gateway to itself for its whole life. A change of the Tart grant restarts the
process.

**Which runs, and the lock.** `Runner.liveEligible`: an agent run whose queue role is coder
or reviewer, with `--live-runtimes`, an adapter for its runtime, and no granted gateway
without live support (`liveBlocker`; Tart has it, `liveGateways`). Every such run that stays
one-shot logs `one-shot, not live: <reason>`, the start-up log lists the agents that can't
run live (`noteLiveAgents`), and the claim names their ids in `one_shot`, so Agora keeps
them to one run per room instead of handing out a second for a delivery (0187). The per-agent lock is
per agent and room. A run for a busy process whose loose fingerprint matches (same runtime,
profile and access) skips the lock and is delivered into the running turn. A warm process
is reused only when the session decision resumes its session and its fingerprint, runtime,
profile and system prompt all match; otherwise it is stopped and the run resumes the session
in a new one.

**Tests.** `runtimehost/host_test.go` (the lifecycle in-process and as a process,
controller gone, protocol, socket folder), `runner/live_e2e_test.go` (the whole runner path
with the fakes: review in the same process, delivery during a turn for hold and steer, the
untrusted mark, idle expiry and resume, the warm cap, flag off), `runner/live_tart_test.go`
(0187: the Tart gateway bound per turn, one process per coder and room),
`runner/vmgate_test.go` (`TestLiveVMGatePerTurn`, `TestLiveVMGateCloseReleases`), `runner/livemcp_test.go`,
`runner/livelock_test.go`, `api/live_claim_integration_test.go`. The real CLIs:
`AGORA_RUNNER_SMOKE=1 go test ./internal/kolo/runner -run TestSmokeLiveQueue` (Claude Code
haiku; add `AGORA_RUNNER_SMOKE_CODEX=1` for Codex).

## Belfry terminals (0179, 0180)

`runtimehost.Manager.Belfry` (set by `kolo runner --belfry auto` when the local tier answers
with `terminals.client`, `terminals.tags`, `terminals.description` and `terminals.status`)
starts each host in a Belfry terminal instead of as a child. `internal/kolo/belfry` is the
client: HTTP over the Unix socket, `Belfry-Client: kolo`, the server's uid checked on each
connection (`peercred` in Klimax).

| Call | When |
|---|---|
| `GET /v1/info` | finding the socket; capabilities |
| `GET /v1/local/status` | the web origin, for watch links |
| `GET /v1/local/usage` | before each create: full counts or a spent create rate refuse it without sending |
| `POST /v1/local/terminals` | the host: argv `kolo runtime-host --socket PATH`, kolo's environment, cwd the hosts folder, `displayName`, 120×32, `kind: terminal`, `controllerPolicy: creatorOnly`, `exportSecrets: []`, `purpose: agent`, tags, labels, description |
| `GET /v1/terminals/{id}` | while waiting for the socket (exited at start), and after the host closed its socket (then `DELETE` if it hasn't exited in 10 s) |
| `PATCH /v1/local/terminals/{id}/description` | with the control secret, when the turn starts and when the run claims the next task (only when the text changed) |
| `DELETE /v1/terminals/{id}` | a host that never opened its socket or didn't exit |

The control secret stays in the runner's memory. The view is the host's stdout; `view()`
drops control characters (C0, DEL, C1, U+2028/9). Descriptions and label values go through
`belfry.Description` (one line, at most 256 bytes); tags through `belfry.Tag`.

**SIGHUP** (`Host.Signalled`): the host sends a `closing` event (a new event kind in protocol
v1; an older runner ignores it), interrupts a running turn, and stops the runtime within 1.5 s,
before Belfry's SIGTERM. The CLI is in its own session, without a controlling terminal, so the
terminal's hangup doesn't reach it directly. The runner marks the process closed and removes it from the pool; the turn
ends with `runner.ErrLiveClosed`, and `Handle` finishes the run as cancelled.

**Limits** (`runner.LiveLimitError`): the Manager turns a usage pre-check, a `429` (any scope)
or a `503` into one. `executeLive` calls `awaitTerminal`: the create rate sleeps `RetryAfter`;
otherwise `stopLRUIdle` (never a process just opened for a run, nor one with a turn) and one
retry; then the run waits (a step says queued) until a process is idle, and frees it.

**Warm report**: `livePool.warm()` goes in the runner heartbeat's `warm`; the answer's
`stop_warm` stops processes (`stopWhere`). The heartbeat's agents carry their active rooms, and
`prune` stops a process whose room isn't among them.

**Watch link**: `client.WatchURL()` is `<origin>/#/t/<id>/observer` when the origin isn't
loopback; the run heartbeat sends it as `watch_url` as soon as the turn starts, and `""` when the
terminal closes.

**Tests**: `runtimehost/belfry_test.go` against `belfry/belfrytest` (a fake local tier that runs
each terminal's argv as a process and ends it as Belfry does): the create body, description,
watch link, each 429 scope and an unknown one, the create rate, 503, SIGHUP idle and busy, the
fallback. `runner/live_belfry_test.go`: the claim's description, the watch link and warm
report, the owner's stop, stop and retry, queued, closed. The real Belfry:
`AGORA_RUNNER_SMOKE=1 AGORA_BELFRY_SMOKE=1 go test ./internal/kolo/runner -run TestSmokeLiveBelfry`
(`AGORA_BELFRY_CLI=<belfry CLI>` logs its `list`, `info` and `output`).

## Left after 0173

- Sharing one Codex or OpenCode server across sessions (`SharedProcess`; 0168's E4).
- Re-adopting a running host after a kolo update (now: clean stop with resume, also with
  Belfry terminals after 0179).
- Agora's "waiting: agent busy" status still counts any running run of the agent, not per
  room.
- An agent granted Tart (0148) kept one-shot runs: done in 0187 (a gateway per process,
  bound per turn).
- Showing the host's view in a terminal (done in 0179); reporting warm processes to Agora
  (done in 0180).
