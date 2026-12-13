# Long-lived runtimes under kolo: E2, E3, E4, E8 (issue 0168)

Small, re-runnable programs that drive the long-lived mode of each agent CLI, with the
answers they gave on 2026-12-13. They feed the runtime adapters (0169-0172) and the plan
`docs/design/persistent-runtimes.md`.

Versions tested: Claude Code 2.1.346 (`~/.local/bin/claude`), codex-cli **0.177.1** (the
issue said 0.177.3; `codex --version` on this Mac says 0.177.1), opencode 1.19.5. Cheap
models: Claude `haiku` (claude-haiku-5-5), Codex `gpt-6-luna` at effort `low`, OpenCode
`opencode/deepseek-v4.1-flash-free`. Total spend: under $0.10 of Claude (API-equivalent),
a few hundred thousand mostly cached Codex tokens on the ChatGPT plan, OpenCode free.

**Verdict:** all three long-lived modes work under kolo's Seatbelt profile and proxy, with
no permission prompt or approval request ever blocking. None needs the one-shot fallback.

| | Claude Code | Codex | OpenCode |
|---|---|---|---|
| Mode | `claude -p --input-format stream-json --output-format stream-json --verbose` | `codex app-server` (stdio JSON-RPC, or `--listen unix://PATH`: WebSocket) | `opencode serve` (HTTP + SSE) |
| Send a turn | JSON line on stdin | `turn/start` | `POST /session/{id}/prompt_async` (204) |
| Turn end | `{"type":"result"}` | `turn/completed` notification | `session.status` busy, then `session.idle` |
| Message during a turn | queued, runs as the next turn (its own `result`) | `turn/steer` joins the running turn | queued, runs in the same busy period; one `session.idle` at the end |
| Interrupt | `control_request` `interrupt`; result `error_during_execution` in ~10 ms | `turn/interrupt`; `turn/completed` status `interrupted` in ~10 ms | `POST /abort`; `session.error` `MessageAbortedError`, then `session.idle` in ~10 ms |
| Session survives interrupt | yes | yes | yes (see gotcha on the aborted request) |
| Compact | `/compact` as a user message | `thread/compact/start` | `POST /summarize` (blocks until done) |
| Idle after a turn | waits on stdin | waits | waits |
| Resume in a new process | `--resume <id>` | `thread/resume` on a fresh server | `GET /session/{id}` works on a new server; prompt it |
| Per-turn usage | `result.usage` | `thread/tokenUsage/updated` `last` (per model call) | assistant message `info.tokens` |
| Under kolo's Seatbelt and proxy | works | works (`sandbox: danger-full-access`, `approvalPolicy: never`) | works |
| Idle memory (footprint, 8 sessions) | 440 MB (55 MB per process) | 89 MB in one server (493 MB with a server each) | 359 MB in one server (2.9 GB with a server each) |

## How to run

All programs are Go `main` packages in this module (they import kolo's runner package for
the sandbox). Build them with `GOWORK=off` if a `go.work` above the checkout doesn't list
this module:

```sh
cd docs/experiments/runtimes
B=$(mktemp -d)
for c in sbwrap mcpstub claude-stream codex-appserver opencode-serve; do GOWORK=off go build -o $B/$c ./$c; done
$B/mcpstub -url-file /tmp/mcp.url 2>mcpstub.log &         # stand-in for kolo's Agora MCP endpoint
W=$(mktemp -d); ST=$(mktemp -d)
```

| Program | What it does |
|---|---|
| `sbwrap` | Runs a command as kolo confines a run: kolo's own `runner.Jail.Seatbelt()` profile, `runner.Proxy` allow-list proxy and `runner.CleanEnv` scrub. 0168 had to copy `cliState`, `toolchains`, `providerHosts` and `writeProtected`; since 0169 they are exported (`runner.CLIState`, `Toolchains`, `ProviderHosts`, `WriteProtected`) and sbwrap calls them, so all of it is kolo's code. `runner.Sandbox` does the same in one call for the adapters. `SBWRAP_PASS=A,B` passes the variables kolo adds after its scrub. `-profile-out F` writes the profile |
| `mcpstub` | A streamable-HTTP MCP server on 127.0.0.1 with a bearer token and one tool, `agora_whisper`, that returns a secret word ("periwinkle"). A runtime that says the word called it through its MCP config |
| `claude-stream` | E2: `-scenario live` (three turns, MCP call, prompt probe, idle, interrupt, `/compact`, stdin closed, `--resume`), `oneshot` (three `-p --resume` runs), `sigint`, `queue` (message during a turn, interrupt while idle), `all`; `memory` for E4 |
| `codex-appserver` | E8: initialize, `thread/start` with MCP in `config` and `developerInstructions`, three turns, MCP call, shell probe, `turn/steer`, `turn/interrupt`, `thread/compact/start`, idle, `thread/resume` on a fresh server; `-transport stdio\|unix`; `-memory server\|process` for E4 |
| `opencode-serve` | E8: password check, `/event`, session, three turns, MCP call, per-message `tools` and `system`, shell probe, message during a turn, `abort`, `summarize`, idle, the session on a new server; `-memory server\|process` for E4 |
| `memtree` | Sums RSS (ps) and physical footprint (`footprint(1)`) over process trees |

```sh
# E2 (no outer sandbox), then E3 (the same under kolo's sandbox)
$B/claude-stream -bin ~/.local/bin/claude -out out-claude -scenario all -mcp $(cat /tmp/mcp.url)
$B/claude-stream -bin ~/.local/bin/claude -out out-claude-sb -scenario all -mcp $(cat /tmp/mcp.url) \
  -wrap "$B/sbwrap -rt claude -work $W -state $ST --"
# E8 + E3, Codex
$B/codex-appserver -out out-codex -mcp $(cat /tmp/mcp.url)
$B/codex-appserver -out out-codex-sb -transport unix -sandbox danger-full-access -mcp $(cat /tmp/mcp.url) \
  -wrap "$B/sbwrap -rt codex -work $W -state $ST -codex-env-home $PWD/out-codex-sb/codex-home --"
# E8 + E3, OpenCode
$B/opencode-serve -bin ~/.opencode/bin/opencode -out out-oc-sb -mcp $(cat /tmp/mcp.url) \
  -wrap "$B/sbwrap -rt opencode -work $W -state $ST --"
# E4
$B/claude-stream -bin ~/.local/bin/claude -out m1 -scenario memory
$B/codex-appserver -out m2 -memory server;  $B/codex-appserver -out m3 -memory process
$B/opencode-serve -bin ~/.opencode/bin/opencode -out m4 -memory server
$B/opencode-serve -bin ~/.opencode/bin/opencode -out m5 -memory process
```

Each run keeps every line each process printed in its `-out` folder (`*.jsonl`, `*.log`,
`*.stderr`). The summaries from 2026-12-13 are in `results/`.

## E2: Claude Code, `claude -p --input-format stream-json`

Results: `results/claude-unsandboxed.txt`, `results/claude-sandboxed.txt`.

**Command** (the flags kolo passes today, with `-p` and no prompt argument):

```
claude -p --input-format stream-json --output-format stream-json --verbose \
  [--replay-user-messages] --session-id <uuid> | --resume <id> \
  --model haiku --append-system-prompt "…" --strict-mcp-config --mcp-config <file> \
  --permission-mode dontAsk --permission-prompts none --tools … --allowedTools …
```

**stdin, one JSON object per line:**

```json
{"type":"user","message":{"role":"user","content":"Remember the word tangerine. Reply with just: OK"}}
{"type":"control_request","request_id":"int-1","request":{"subtype":"interrupt"}}
```

`content` may be a string or the usual content-block array. No `initialize` control
request is needed; the session starts on the first line. `session_id` and
`parent_tool_use_id` are optional on input (the replay adds them).

**stdout, per turn:** `system/init` (again at **every** turn: `session_id`, `tools`,
`mcp_servers` with `status`, `model`, `permissionMode`, `capabilities`), with
`--replay-user-messages` a `user` line with `"isReplay":true` once the message is taken,
`assistant` lines, `rate_limit_event`, then

```json
{"type":"result","subtype":"success","is_error":false,"result":"OK","session_id":"…","num_turns":1,
 "result_index":1,"queued_turn_count":0,"terminal_reason":"completed","duration_ms":592,
 "usage":{"input_tokens":2,"cache_creation_input_tokens":1456,"cache_read_input_tokens":5834,"output_tokens":3,"iterations":[…]},
 "model_usage_since_last_result":{"claude-haiku-5-5":{"inputTokens":2,"outputTokens":3,"cacheReadInputTokens":5834,"cacheCreationInputTokens":1456,"costUSD":0.00035,…}},
 "modelUsage":{…session running total…},"total_cost_usd":0.00179}
```

**Findings:**

- **Three turns in one process:** work; the process **waits on stdin after `result`**
  (alive after 10 s idle) and keeps context ("tangerine" recalled).
- **Interrupt mid-turn:** the control request above. Answer:
  `{"type":"control_response","response":{"subtype":"success","request_id":"int-1","response":{"still_queued":[]}}}`,
  then the turn's `result` with `"subtype":"error_during_execution","is_error":true` within
  10-20 ms. The process and session survive: the next turn recalls the word. An interrupt
  while idle answers the same success and changes nothing. `system/init.capabilities` lists
  `interrupt_receipt_v1`, `interrupt_cancel_queued_v1`, `interrupt_send_now_v1`.
- **SIGINT is a stop, not an interrupt:** a `result` with `error_during_execution`, then
  the process exits 0 about 0.4 s later. Use the control request for Stop in a room.
- **A message during a turn is queued,** not injected: the running turn ends with its own
  `result`, then the queued message runs as the next turn (`result_index` 1). The replay
  line shows when it was taken. So a message during a turn needs no fallback in the
  adapter, but it is "next turn", not "steer".
- **`/compact` as a user message works:** `system/status` `compacting`, `system/status`
  with `compact_result: success`, `system/init`, `system/compact_boundary` with
  `compact_metadata` (`pre_tokens` 8258 → `post_tokens` 2070), two `user` lines, and a
  `result` `success` with an empty `result` and all-zero `usage`. 5-7 s on haiku. Context
  survives (word recalled).
- **stdin closed:** the process exits 0 in 0.2-0.3 s at a turn boundary.
- **`--resume <id>` in a new process:** context intact (word recalled after the compaction).
- **Per-turn usage, three turns, one process against three `-p --resume` runs:**
  identical tokens per turn (turns 2 and 3: 1456 / 5834 and 149 / 7227 cache write / read
  in both). With a warm cache (sandboxed run): live 6 in, 0 write, 20298 read, 13 out;
  one-shot the same. **Wall time: 0.6 s per live turn against 1.2-1.5 s per one-shot run,
  so about 0.6-0.7 s of start-up is saved per wake** (with an MCP server to connect).
  Tokens are not saved by keeping the process; the cache is.
- **`--permission-prompts none` over many turns:** a Read outside the working folder and a
  tool that isn't offered were refused at once (`permission_denials` empty: Seatbelt said
  EPERM, Bash simply isn't there); nothing waited.

**Gotchas for the adapter:**

- **`modelUsage` and `total_cost_usd` are the session's running totals, carried across
  `--resume`**: one-shot run 2 reported run 1 + run 2 (`results/claude-unsandboxed.txt`),
  and the live process's resume reported the whole session. For a turn use `usage` or
  `model_usage_since_last_result` (per model, subagents included). kolo's `claudeUsage`
  (`runner/usage.go:136`) sums `modelUsage` and takes `total_cost_usd`, so **today's
  resumed one-shot runs over-report tokens and cost** by everything earlier in the
  session. Fixed in 0185 (Codex `exec --json` had the same mistake).
- `system/init` comes at every turn, so code that treats it as "process started" must not
  reset per-process state on it.
- The `/compact` result has zero usage; the compaction's own tokens are not reported in it.

## E8: Codex, `codex app-server`

Results: `results/codex-stdio.txt`, `results/codex-unix-sandboxed.txt`. Schema:
`codex app-server generate-json-schema --experimental --out DIR` (45 files plus `v1/`,
`v2/`); the request, notification and server-request names below are from it.

**Transport.** Default `stdio://`: one JSON-RPC 2.0 object per line, both ways.
`--listen unix://PATH` creates the socket 0600 and speaks **WebSocket** over it (an HTTP
`Upgrade` answers `101`), one JSON-RPC message per text frame; Go's `coder/websocket`
(already in `go.mod`) dials it with a Unix-socket `DialContext`. Over the socket, closing
stdin does not stop the server (SIGTERM does, 1.6 s); over stdio, closing stdin exits it
in 0.4 s. `codex app-server proxy --sock` printed nothing in a quick try; not needed.
For kolo, which owns the child, stdio is simpler; the socket is for attaching later
(`codex --remote unix://…`).

**Handshake:**

```json
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"kolo","version":"…"},"capabilities":{"experimentalApi":true}}}
{"jsonrpc":"2.0","method":"initialized"}
```

**Thread** (answered in 0.4-0.7 s):

```json
{"jsonrpc":"2.0","id":2,"method":"thread/start","params":{
  "model":"gpt-6-luna","cwd":"/abs/work","approvalPolicy":"never","sandbox":"danger-full-access",
  "developerInstructions":"…kolo's system prompt…",
  "config":{"model_reasoning_effort":"low",
            "mcp_servers":{"agora":{"url":"http://127.0.0.1:PORT/mcp","bearer_token_env_var":"AGORA_RUN_TOKEN","default_tools_approval_mode":"approve"}}}}}
```

The result has `thread.id`, `approvalPolicy`, `sandbox` (`{"type":"dangerFullAccess"}` or
`{"type":"workspaceWrite",…}`), `model`, `reasoningEffort`. `config` takes the same keys as
`config.toml` (what kolo's per-run profile holds today), so `-c` and profiles aren't needed.
`mcpServer/startupStatus/updated` reports each MCP server `starting` then `ready`.

**Turns:**

```json
{"jsonrpc":"2.0","id":3,"method":"turn/start","params":{"threadId":"…","input":[{"type":"text","text":"…"}],"effort":"low"}}
{"jsonrpc":"2.0","id":9,"method":"turn/steer","params":{"threadId":"…","expectedTurnId":"<running turn>","input":[{"type":"text","text":"…"}]}}
{"jsonrpc":"2.0","id":10,"method":"turn/interrupt","params":{"threadId":"…","turnId":"…"}}
{"jsonrpc":"2.0","id":11,"method":"thread/compact/start","params":{"threadId":"…"}}
{"jsonrpc":"2.0","id":12,"method":"thread/resume","params":{"threadId":"…","model":"…","cwd":"…","approvalPolicy":"never","sandbox":"…","developerInstructions":"…","config":{…}}}
```

`turn/start` answers `{"turn":{"id":…,"status":"inProgress",…}}` at once. Notifications
per turn: `turn/started`, `item/started` / `item/completed` (`userMessage`,
`agentMessage`, `mcpToolCall`, `commandExecution`, `reasoning`, `contextCompaction`),
`item/agentMessage/delta`, `thread/tokenUsage/updated`, `thread/status/changed`,
`turn/moderationMetadata`, `account/rateLimits/updated`, and

```json
{"method":"turn/completed","params":{"threadId":"…","turn":{"id":"…","status":"completed","error":null,"durationMs":1858,"items":[{"type":"agentMessage","text":"OK","phase":"final_answer",…}],…}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"…","turnId":"…","tokenUsage":{
  "last":{"inputTokens":12046,"cachedInputTokens":9728,"cacheWriteInputTokens":0,"outputTokens":5,"reasoningOutputTokens":0,"totalTokens":12051},
  "total":{…thread running total…},"modelContextWindow":258400}}}
```

`turn.status` is one of `completed`, `interrupted`, `failed`, `inProgress`.

**Findings:**

- Three turns, the MCP tool through `config.mcp_servers` (tool called, word returned),
  `developerInstructions` applied, a shell command run: all work. **Zero server requests**
  (no `item/commandExecution/requestApproval`, `item/fileChange/requestApproval`,
  `mcpServer/elicitation/request`, `item/tool/requestUserInput`) with
  `approvalPolicy: "never"`, in both sandbox modes. The program declines any that come.
- `turn/steer` answers `{"turnId":"<same turn>"}` and the running turn takes the new input
  (it ended with "STEERED" instead of the list).
- `turn/interrupt` answers `{}`; `turn/completed` with `"status":"interrupted"` follows in
  ~10 ms. The thread survives (word recalled).
- `thread/compact/start` answers `{}` and runs as a turn of its own: `turn/started`,
  `item/started`/`item/completed` of type `contextCompaction`, a zero `tokenUsage`, then
  `turn/completed` (3 s). `thread/compacted` (deprecated) was not sent. Context survived.
- The server waits after `turn/completed` (alive after 10 s idle).
- `thread/resume` on a fresh server returned the thread with its 10 turns in 0.5-2 s and
  the next turn recalled the word.
- Base cost of a turn: ~12k input tokens (Codex's own prompt and tools), ~10-12k cached.

**Gotchas for the adapter:**

- **Per-turn usage:** `last` is the last model call, not the turn: a turn with a tool
  call sends two updates. Sum `last` over the updates with that `turnId`, or diff `total`.
- **Under kolo's outer sandbox use `"sandbox":"danger-full-access"`** (Codex's Seatbelt
  can't nest, as with `--dangerously-bypass-approvals-and-sandbox` today) and
  `"approvalPolicy":"never"`. Without the outer sandbox `workspace-write` works, and its
  shell could still read `~/.zshrc` (Codex's sandbox limits writes, not reads).
- A built-in MCP server **`codex_apps`** (ChatGPT apps) starts with every thread even with
  no such config; kolo's one-shot runs likely load it too. Turn it off in `config` if
  agents mustn't have it.
- `thread/resume` sends a `deprecationNotice`: "Full-history hydration is deprecated …;
  use `excludeTurns: true`". The adapter should pass `excludeTurns: true`.
- Over the socket the server ignores stdin; stop it with SIGTERM.
- Under the outer sandbox stderr logs `failed to scan skill path …/.agents/skills:
  Operation not permitted`: harmless.

## E8: OpenCode, `opencode serve`

Results: `results/opencode-sandboxed.txt`. Routes and event names are from the server's
own OpenAPI document, `GET /doc`.

**Start:** `OPENCODE_SERVER_PASSWORD=<secret> OPENCODE_CONFIG_CONTENT=<json> opencode serve
--hostname 127.0.0.1 --port <free port>`; it prints `opencode server listening on
http://127.0.0.1:PORT` (0.3-0.8 s). Every request uses basic auth, user `opencode`.

**Calls:**

```
POST /session                         {"title":"…"}                        → {"id":"ses_…",…}
POST /session/{id}/prompt_async       {"model":{"providerID":"opencode","modelID":"deepseek-v4.1-flash-free"},
                                       "parts":[{"type":"text","text":"…"}],
                                       "system":"…optional, this message only…",
                                       "tools":{"bash":false,"agora_agora_whisper":false}}   → 204
POST /session/{id}/abort                                                    → true
POST /session/{id}/summarize          {"providerID":"…","modelID":"…"}      → true (when done)
GET  /session/{id}/message            → [{"info":{"role","finish","cost","tokens":{"input","output","reasoning","cache":{"read","write"}},"error"},"parts":[…]}]
GET  /session/{id}
GET  /event                           (SSE: "data: {"type":"…","properties":{…}}")
```

Other body fields of `prompt_async`: `messageID`, `agent`, `noReply`, `format`,
`variant` (effort). MCP tools are named `<server>_<tool>` (`agora_agora_whisper`).

**Events** (filter on `properties.sessionID`, or `properties.info.sessionID` /
`properties.part.sessionID`): `server.connected`, `server.heartbeat`, `session.status`
(`{"status":{"type":"busy"|"idle"}}`), `session.idle`, `session.error`,
`session.compacted`, `session.updated`, `session.diff`, `message.updated`,
`message.part.updated`, `message.part.delta`, `permission.asked`, `question.asked`, and
more (the `session.next.*` family is listed in `/doc` but wasn't sent).

**Findings:**

- **Password:** `GET /session` without it is 401; with it 200.
- **Turn end:** `session.status` busy, then `session.idle`. Usage is per assistant message
  (one per model step) in `info.tokens`; a turn's usage is the sum over the assistant
  messages after its user message. `info.cost` was 0 on the free model.
- Three turns, the MCP tool from `OPENCODE_CONFIG_CONTENT` (called, word returned),
  instructions applied: work. **Zero `permission.asked` / `question.asked`** with kolo's
  workspace permission block.
- **Per-message `tools`:** `{"agora_agora_whisper":false}` hid the MCP tool for that turn
  ("NO TOOL", no call reached the stub); `{"bash":false}` hid bash ("NO BASH").
- **Per-message `system`:** applied to that message (the model answered the door code it
  held, "4417"); it is stored on the user message (`info.system`).
- **A second `prompt_async` during a turn** returns 204 and is queued: it runs after the
  first in the same busy period, with one `session.idle` at the end.
- **Abort:** `true`; `session.error` `{"error":{"name":"MessageAbortedError"}}`,
  `session.status` idle and **two** `session.idle` events within 10 ms. The session
  survives.
- **Summarize:** blocks until the summary is written (8-14 s on the free model), then
  `session.compacted`, idle. The summary is an assistant message with `summary: true`;
  context survived (word recalled).
- The server waits after `session.idle` (alive after 10 s).
- **A new server picks up the stored session:** `GET /session/{id}` 200 and the next turn
  recalled the word. Sessions live in `~/.local/share/opencode`, not in the server.

**Gotchas for the adapter:**

- **`--port 0` is not "any free port":** 1.19.5 listens on 4096, so a second server
  collides. Pick a free port and pass it.
- **kolo's env scrub removes `OPENCODE_SERVER_PASSWORD` and `OPENCODE_CONFIG_CONTENT`**
  (`runner/env.go:39`, `:52`). With the password scrubbed the server started **without
  auth** (`GET /session` 200 under `sbwrap` before `SBWRAP_PASS` was added). The adapter
  must set both after the scrub, as kolo already does for the config, and **check that an
  unauthenticated request gets 401 before using the server**.
- **`OPENCODE_CONFIG_CONTENT` is merged over the user's global config**
  (`~/.config/opencode/opencode.json`): its MCP servers (here Batty's), agents, plugins
  load too. In an unsandboxed run the model called Batty's tools. kolo's one-shot OpenCode
  runs have the same exposure today. Turn the user's MCP servers off in the config (as
  `codexUserMCPServers` does for Codex) or point OpenCode at a private config folder.
- **Changing `system` or `tools` per message breaks the prompt cache:** those turns read
  ~6-17k uncached input against ~100 normally. Rights per turn work, but cost a cache miss
  each time they change.
- **An aborted turn keeps its user message, and the aborted assistant message is empty**
  (partial text dropped). In all three runs the free model answered the aborted request on
  the next turn instead of the new question. The adapter may want to say in the next
  prompt that the previous request was stopped.
- Abort sends two `session.idle`: wait for `busy` before waiting for `idle`, or a stale
  idle ends the next turn early.

## E3: under kolo's Seatbelt profile and proxy

`sbwrap` builds the profile with kolo's `Jail.Seatbelt()` (workspace and state folders
read-write, CLI state per `cliState`, toolchains, workspace deny and write-protect
patterns, the login Keychain file for Claude, cross-session sockets closed), starts kolo's
`Proxy` with the runtime's provider hosts, adds the proxy variables and `NO_PROXY` for
localhost, and scrubs the environment with `CleanEnv`. The MCP stand-in on 127.0.0.1 is
reachable (the profile allows `localhost:*`; `NO_PROXY` keeps it off the proxy).

| | Result |
|---|---|
| Claude Code | Everything in E2 behaves the same inside (`results/claude-sandboxed.txt`). Read of `~/.zshrc`: EPERM, reported, no prompt. Proxy refused only `http-intake.logs.us5.datadoghq.com` (telemetry). Sign-in works through the Keychain file |
| Codex | Everything in E8 behaves the same inside, over the Unix socket (`results/codex-unix-sandboxed.txt`). `sandbox: danger-full-access` + `approvalPolicy: never`: no approval requests; the shell's read of `~/.zshrc` got "Access denied". Proxy refused nothing. The Unix socket in `$TMPDIR` works inside |
| OpenCode | Everything in E8 behaves the same inside (`results/opencode-sandboxed.txt`). bash read of `~/.zshrc` denied; a `webfetch` to example.com refused by the proxy. Needs the password and config passed after the scrub (above) |

No permission prompt, approval or question blocked in any run.

## E4: memory of idle sessions

Each session had one turn, then sat idle 5 s before measuring. Footprint is macOS's
physical footprint (Activity Monitor's Memory column); RSS counts shared pages of the
binary in each process, so footprint is the number to budget with.

Results: `results/memory.txt`. Footprint (RSS in brackets), total for all sessions:

| Sessions | Claude Code (a process each) | Codex, one server | Codex, a server each | OpenCode, one server | OpenCode, a server each |
|---|---|---|---|---|---|
| 0 (server only) | | 51 MB (96) | | 200 MB (283) | |
| 1 | 58 MB (208) | 79 MB (167) | 79 MB (167) | 366 MB (575) | 371 MB (627) |
| 4 | 224 MB (827) | 78 MB (167) | 254 MB (606) | 358 MB (590) | 1467 MB (2476) |
| 8 | 440 MB (1659) | 89 MB (183) | 493 MB (1196) | 359 MB (593) | 2933 MB (4937) |
| Per session at 8 | 55 MB | 11 MB | 62 MB | 45 MB | 367 MB |

- Every tool ran as one process per server or session; no child processes stayed up
  (no MCP servers with commands in these runs).
- **Codex and OpenCode should keep many sessions in one server**: an extra idle thread
  costs Codex ~1-2 MB, an extra OpenCode session nearly nothing, against 62 MB and 367 MB
  for a server each. One server per agent (or per runner) with a thread or session per
  room fits the plan's key better than a server per room. Claude Code has no such mode:
  one process per session, ~55 MB each.
- At the plan's warm cap of 12: Claude ~0.7 GB, Codex in one server ~0.1 GB, OpenCode in
  one server ~0.4 GB; OpenCode with a server each would be ~4.4 GB.
- OpenCode's numbers include the user's global config it merges (45 plugins were loaded;
  their MCP servers were turned off). A private config folder may lower them.
- Measured without the outer sandbox; `sandbox-exec` execs the CLI in place, so the
  sandbox adds only kolo's proxy, which lives in the runner.

## Not answered here

- Long runs: hours of idle, many compactions, the stability of Codex's experimental
  surface over releases. The scripts can be re-run per release.
- Subagents in a long-lived process (E10).
- Linux (bubblewrap). Only macOS Seatbelt was tried.
