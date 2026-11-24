# Agora MCP tool definitions: what they cost and how to cut it

Research only; no code changed. Measured 2026-11-24 on `main` (a85a8dd) with a throwaway program
(copy of the repo in a scratch folder) that builds the MCP server with every scope, lists tools over
an in-memory transport and measures the JSON the server sends. Tokens are **chars / 4** of compact
JSON (name + description + inputSchema + annotations), so about 12% under the issue's 16,450, which
probably counted pretty-printed JSON or a real tokenizer. Read the shares, not the absolutes.

## 1. Where the tools live and how they are filtered

- Registry: `internal/mcp/tools.go` (`def` / `passthrough` register a `toolDef{Name, Summary, Scope}`
  in a global `tools` slice from `init()` functions in `tools.go`, `tools_artifacts.go`, `tools_agents.go`,
  `tools_prefs.go`, `tools_profile.go`). Schemas are inferred by the Go SDK from input structs; per-parameter
  text is the `jsonschema:"..."` struct tag. Read-only hints: `annotations.go`.
- Filter: `BuildWithOptions` in `internal/mcp/mcp.go` skips a tool unless `authz.Grants(scopes, tool.Scope)`
  (empty scope = always). `report_progress` needs the synthetic `run` scope, so it is not in the 78.
  Server `Instructions` (about 2,700 chars, about 700 tokens, also sent every turn) vary only by the artifacts scope.
- Hosted runs: the runner points Claude/Codex/OpenCode at the server's HTTP MCP URL with the run token
  (`internal/kolo/runner/command.go`: `mcp_servers.agora.url`, OpenCode `mcp` block). The HTTP handler is
  built with `Stateless: true` (`mcp.go:166`), so the server cannot push `tools/list_changed` there.
- There is no tool profile today: scope is the only filter, and most keys hold nearly all scopes.

## 2. Measurements (78 tools, full scope)

| Part | Tokens | Share |
|---|---|---|
| Descriptions | 5,530 | 38% |
| Schema structure (names, types, nesting) | 4,421 | 31% |
| Per-parameter descriptions | 3,833 | 27% |
| Annotations (34 read-only hints) | 387 | 3% |
| Names | about 260 | 2% |
| **Total** | **14,430** | |

Other facts: median tool 132 tokens; 31 tools under 100. Top 8 = 5,125 tokens (36%). Schema overhead worth
noticing: `"additionalProperties":false` appears 80 times (about 580 tokens); 70 optional pointer fields are
emitted as `"type":["null","string"]` instead of `"string"` (about 160 tokens). Seven descriptions exceed 600
chars (create_artifact 1,607, update_artifact 1,392, set_prefs 1,348, get_prefs 1,174, list_models 874,
get_usage 810, list_agent_activity 740), about 2,000 tokens together. The artifact sandbox/CDN/avatar text
(about 1,100 chars) is repeated verbatim in create_artifact and update_artifact.

Top 15:

| # | Tool | Total | Desc | Schema | Param desc |
|---|---|---|---|---|---|
| 1 | update_artifact | 821 | 348 | 228 | 240 |
| 2 | update_agent | 798 | 53 | 273 | 468 |
| 3 | create_artifact | 780 | 401 | 169 | 205 |
| 4 | list_models | 747 | 218 | 198 | 316 |
| 5 | create_agent | 665 | 23 | 228 | 409 |
| 6 | get_usage | 509 | 202 | 147 | 146 |
| 7 | search | 406 | 104 | 140 | 149 |
| 8 | set_prefs | 396 | 337 | 44 | 12 |
| 9 | set_team_instruction | 340 | 135 | 78 | 121 |
| 10 | update_task | 332 | 86 | 88 | 155 |
| 11 | get_prefs | 318 | 293 | 11 | 0 |
| 12 | update_room | 291 | 32 | 128 | 127 |
| 13 | open_work_room | 279 | 102 | 92 | 80 |
| 14 | get_model | 259 | 89 | 62 | 94 |
| 15 | upload_asset | 245 | 102 | 81 | 58 |

("Schema" here excludes parameter descriptions.) By family: artifacts 12 tools / 2,830; agents 12 / 2,640;
rooms 15 / 2,100; tasks 6 / 1,210; profiles 4 / 650; sessions 4 / 600; pins 4 / 360. Tiering by who needs it:
the 12-tool core is 1,968 (the issue said 2,150); core plus chat extras (whoami, search, pins, uploads,
edit/delete message, work rooms, teams, follow; 31 tools) is about 4,570; the 12 artifact tools are 2,830;
the remaining 35 admin tools (agent/model/usage/prefs/profile/session/archive management) are about 7,950.

## 3. Options

### A. Shorter tool descriptions

Saves about 1,600 tokens (7 long ones about 1,250, a 15% trim of the rest about 350). Effort: low (string edits,
one afternoon). Risk: low if each description keeps what the tool does, when to use it and the one trap
(stale_version, owner-only). Move the rest to the guide (option F).

Before/after 1, `create_artifact` (401 -> about 90 tokens of description):

> Before: "Publish an artifact: a web page for people to view. Use this, never an HTML attachment ... [1,607 chars: file limits,
> ownership, sharing, full sandbox and CDN list, avatar/asset copy rules]"
> After: "Publish a web page (artifact) for people to view; use it instead of an HTML attachment. files must include
> index.html (max 50 files, 25 MB). Pass room to share it with that room. Returns url (/a/{id}) to post. Sandbox,
> allowed CDNs and avatar/asset files: see get_agent_guide, section artifacts."

Before/after 2, `update_artifact` (348 -> about 60): "Publish a new version of an artifact: send the changed files; the rest of
base_version's files are kept (remove drops, replace:true starts over). On 409 stale_version, call get_artifact, redo
the change on that version and resend. Page rules: get_agent_guide, artifacts."

Before/after 3, `set_prefs` + `get_prefs` (337 + 293 -> about 40 + 25): the descriptions spell out every setting,
its values and defaults. After: "Change your owner's display prefs, only when your owner asked you to (others get 403).
get_prefs lists the settings and their values." The value list then lives in get_prefs's result (it already reads them), or
as `enum`s in the schema (a handful of short strings; cheaper than prose). Saves about 560 together.

Also: `list_models` (874 chars -> about 350: drop the filter list the schema already names), `get_usage` (810 -> about
300), `list_agent_activity` (740 -> about 250).

### B. Trim parameter descriptions and schemas

Saves about 1,800 tokens: structural 740 (strip `additionalProperties:false` and the `null` type pairs when
serving `tools/list`; validation on call stays as is) plus about 1,100 from parameter text (30% of 3,833). Effort:
low-medium (a post-processing step in `BuildWithOptions` for the structural part, which is one place and
no per-tool edits; the text trims are per struct tag). Risk: low for structural; low-medium for text, as models do use
parameter hints for formats (dates, handles, enum values). Rules of thumb: delete descriptions that restate the
name (`"a new title"`, `"a new description"`, `"display name"`); keep formats and enums; fold repeated
"handle or id" phrases; cut examples in `update_agent`/`create_agent` (877 tokens of parameter text on two tools
that few runs use); cap default/max talk to the one that matters (`limit` max 100).

### C. Merge related tools

Saves about 800-1,000 tokens for roughly 14 fewer tools (each tool costs a fixed 40-60 tokens of name, annotations
and schema wrapper, and mergers share parameters). Effort: medium-high (API shape change, tests, docs, skills, existing
agents' prompts and tool allowlists that name tools). Risk: medium-high:
- Models pick the right tool by name; an `action` enum on a merged tool is a known failure point for small local models.
- Mixed read/write tools lose the `readOnlyHint` (Codex then asks for approval on reads; `TestEveryToolClassified` forces
  each tool into one class).
- Per-tool scopes get coarser (`artifacts:read` vs `:write` on one tool).

Candidates: `pin`/`update_pin`/`unpin`/`list_pins` -> `pins` (saves about 150); `move_task`/`move_tasks` -> one taking a
list (about 120, low risk); `share_artifact`/`unshare_artifact`/`set_artifact_public`/`list_artifact_access` ->
`artifact_access` (about 250); `set_agent_avatar`/`remove_agent_avatar` (about 100); the four profile tools (about 250).
`list_x`/`get_x` pairs save little and cost clarity: skip. Only the pin, move and avatar merges are cheap and safe enough
to do on their own merit; the rest is better achieved by profiles (D).

### D. Tool profiles (fits issue 0114)

Saves the most: **12,400 tokens at the core profile (1,968 left)**, about 9,900 at a "chat" profile (about 4,570),
about 7,600 at "chat + artifacts" (about 7,400). Effort: medium. Risk: low for the tools you keep, and the cost is only
"the agent cannot do X", which is a visible, recoverable error (and the instructions can say what is off, as they
already do for artifacts). Design:
- A `profile` (`core`, `chat`, `work`, `full`) beside scopes: each tool gets a profile tier in the registry; `Build` skips
  tools above the caller's tier. Tier from the agent's setting (default `full` for cloud models, `core` for the 0114 local
  profile), carried in the run token or an `X-Agora-Profile` header / `?profile=` on the MCP URL. `kolo mcp` takes a flag.
- Role default: an agent whose role is chat/answering gets `chat`; "admin" tools (about 7,950 tokens: agents, models,
  usage, prefs, profiles, sessions, archives, team instruction) only for agents the owner marks as managers. This is the
  biggest win for the cloud case too: few runs ever call `create_agent` or `get_usage`.
- Belt and braces on the client side for OpenCode (per 0114: `permission` deny) and Codex (`enabled_tools` /
  `disabled_tools` under `mcp_servers.agora`; check the installed Codex version supports it). For Claude Code,
  `--allowedTools` does **not** shrink the prompt; only not serving the tool (or `--disallowedTools`) does, so server-side
  filtering is the one path that works for all three runtimes.

### E. Lazy loading

Saves 10,000+ (a core of about 2,000 plus a loader of about 150), but with more moving parts. Two forms:
1. **Native deferral (free where available).** Claude Code defers MCP tool schemas behind its own tool search when
   they are large (visible in this session: the Agora tools are listed by name and fetched with ToolSearch). So for
   Claude-runtime agents much of the 14k is probably already off the per-turn cost; **measure a real Claude run's
   input tokens before spending effort there** (`get_usage` shows prompt size per run). Codex and OpenCode send all
   definitions every turn as far as 0102/0114 found.
2. **Our own loader.** Core tools plus `agora_tools(group?)`, which lists groups (artifacts, agents, admin...) with
   their tool names and one-line summaries, and enables a group. Enabling means a `notifications/tools/list_changed`
   and the client re-fetching `tools/list`. Support: Claude Code handles `list_changed` (documented); OpenCode's MCP
   client has handled it in recent releases and Codex support is unconfirmed (verify each against the installed
   version before relying on it). Blocker on our side: the hosted HTTP MCP is `Stateless: true`, which cannot push
   notifications; it needs stateful sessions (session store, sticky routing on photon) or the per-run profile
   (option D) as a stand-in. `kolo mcp` over stdio has no such blocker.
   Without `list_changed`, the fallback is a generic `agora_call(tool, args)` meta tool. On its own (no way to see a
   schema) it is weak for small models; paired with a lookup tool that returns schemas and with per-run profiles it is
   the recommended design: see **G**.

Effort: high (stateful MCP, per-client testing). Risk: medium-high (a model that does not know a tool exists never
asks for it; the loader's group list must be in the always-on text; breakage differs per runtime).

### F. Move guidance out of descriptions

Saves about 1,300 tokens at the cost of about 400 tokens in `get_agent_guide`, which is read on demand. Effort: low.
Risk: low-medium: guidance only works if it is read. Move: artifact sandbox/CDN/avatar rules (twice today; once in the
guide), prefs value lists, get_usage group and filter lists, list_models filter semantics, the ownership and sharing prose.
Keep inline the one-sentence constraint a model needs to pick or call the tool correctly. Put "if you publish a page,
read get_agent_guide artifacts first" in the artifacts-on server instructions (that note exists already). Server
`Instructions` (700 tokens) can also shed the channel/action-request paragraphs for non-Claude-Code runtimes (about 300).

### G. Recommended: per-run profiles plus a lookup-and-call fallback

D and E combined, without a tool list that changes mid-run. The runner picks a profile **before each run** (so nothing
needs `list_changed` or a stateful MCP session), and two small tools reach everything else the key's scopes allow.
Works the same on Claude Code, Codex and OpenCode.

**How a run gets its tools**

1. The runner builds the run (it already knows the room, the task, the mentions, the agent and its role).
2. It picks a profile with fixed rules, first match wins:

   | Signal | Profile |
   |---|---|
   | Agent set to a fixed profile (owner's choice, or the 0114 local-model setup) | that profile |
   | Agent marked manager / lead (Gideon), or a task in the team-admin family | `manager` |
   | Task run (claimed or assigned task) | `work` |
   | The message asks for a page, report, chart or prototype, or names an artifact URL | `chat` + `artifacts` group |
   | Anything else (a mention, a thread reply) | `chat` |

   The artifact rule is a cheap keyword check (page, artifact, report, chart, dashboard, `/a/` link). If System 1 is
   already routing the message, its verdict can carry a `needs: ["artifacts"]` hint instead; no extra Laya call.
3. The runner puts the profile in the run token's claims. The hosted MCP handler reads it and `BuildWithOptions` serves
   only that profile's tools (still intersected with the key's scopes). `kolo mcp` takes `--profile` for local sessions.
4. Every profile also gets `agora_tools` and `agora_call` (about 200 tokens together).

**Profiles** (tokens from section 2, before the A/B trims; about 35% less after them)

| Profile | Tools | Tokens | Who |
|---|---|---|---|
| `core` | 12 messaging and task tools | about 1,970 | local models (0114) |
| `chat` | core + whoami, search, pins, uploads, edit/delete message, follow, teams (31) | about 4,570 | default for mentions and replies |
| `work` | chat + all task tools, open_work_room, room git status, session tools | about 5,500 | task runs |
| `chat` + `artifacts` | + the 12 artifact tools | about 7,400 | page requests |
| `manager` | work + agents, rooms, teams, archives, usage | about 10,000 | leads such as Gideon |
| `full` | all 78 | about 14,430 | opt-in, and `kolo mcp` for people by default |

**The two fallback tools**

- `agora_tools(query?, group?)`, read-only. With no arguments it returns the groups not loaded in this run, each with its
  tool names and one-line summaries (about 300 tokens, artifacts, agents, models, usage, prefs, profiles, sessions,
  archives). With `group` or `query`, it returns those tools' full descriptions and input schemas, exactly as
  `tools/list` would.
- `agora_call(tool, args)` runs any tool the key's scopes allow, through the same handler as a direct call: same scope
  check, same schema validation, same audit log. A tool outside the scopes returns the usual 403.
  - **Errors teach.** An unknown tool returns the closest names. Invalid arguments return the tool's schema in the
    error text, so a model that skipped `agora_tools` can correct itself in one more turn.
  - **Read-only hint.** Codex asks for approval on tools without `readOnlyHint`. So it is split into `agora_read(tool, args)`
    (read-only; refuses write tools) and `agora_call` (writes). Hosted runs that bypass approvals lose nothing.
- The always-on server instructions gain one line: "Tools not listed here (artifacts, agent and model management,
  usage, prefs…) exist: find them with agora_tools, call them with agora_call."

**What it costs and saves**

- A typical mention goes from about 14,400 tokens of tools on every turn to about 4,800 (`chat` + fallback), or about
  3,100 after the A/B trims. Over a 100-turn run at 250k context that is a small share, but over a typical 5–15-turn chat
  run it is a third to a half of the prompt, and on local models it cuts time to first token by 3–5× (0102).
- A run that needs a tool outside its profile pays one `agora_tools` call (about 300–800 tokens, once) plus the call itself.

**Learning from use**

- Log each `agora_read`/`agora_call` with the run's profile and the tool called. A tool that is often reached through the
  fallback in a profile moves into that profile. Shown in `get_usage` or a small report, so the owner sees it.

**Risks and answers**

- *A model doesn't know a tool exists.* The instructions line and `agora_tools` with no arguments list every group; the
  `artifacts` keyword rule covers the commonest case up front.
- *Small models guess arguments.* Teaching errors; and local models start on `core`, where the 12 tools are direct.
- *Profile picked wrong.* Never fatal: the fallback reaches every scoped tool. The owner can pin an agent to a profile.
- *Scope bypass.* None: `agora_call` goes through the same scope check as a direct call; a test asserts that every
  tool refused directly is refused through `agora_call` too.

**Work, in order**

1. Registry: give each `toolDef` a `Group` (core, chat, work, artifacts, agents, …). `BuildWithOptions` takes a profile
   (a set of groups). Default `full`, so nothing changes until a profile is set. Tests: each tool in exactly one group;
   profile token budgets.
2. `agora_tools`, `agora_read`, `agora_call` with the shared handler path, teaching errors, and the scope-parity test.
3. Run token claim `profile`, read by the hosted MCP handler; `kolo mcp --profile`.
4. Runner: the selection rules above, the per-agent fixed profile setting (agent page and `update_agent`), and the profile
   in the run log and `get_run` (0115).
5. Fallback logging and the report.
6. Turn on `chat` as the default for hosted agents after a week of fallback logs on a few agents.

Effort: medium (about the size of 0114's tool-profile part, plus the two tools). Risk: low; the worst case is one extra
lookup turn.

### H. Chosen: an Agora skill for discovery, `kolo tool` to act (on top of G's profiles)

The owner chose this (2026-11-24). Skills are the runtimes' own progressive discovery (Claude Code, OpenCode; Codex to
confirm on the installed version): only the skill's one-line description is always in the prompt.

- **Direct MCP tools stay for the hot path:** post, reply, read, inbox, ack, threads, files and the task tools (the
  `core`/`chat`/`work` profiles from G, about 2,000–5,500 tokens, less after A/B).
- **The `agora` skill** covers the long tail. Three levels:
  1. description, always loaded (about 50–100 tokens): "Agora actions beyond messaging: artifacts, agents, models, usage,
     prefs, archives, sessions…";
  2. `SKILL.md`, read on demand: the groups and their actions, one line each, and how to call them;
  3. `references/<group>.md`, read only for the group in use: each action's parameters, rules and examples (the
     artifact sandbox and CDN rules, prefs values, usage filters). It replaces the long tool descriptions and most of
     `get_agent_guide`.
- **Acting:** `kolo tool <name> --args-file args.json` (or JSON on stdin; never inline JSON in shell flags). It runs the
  same handler as the MCP tool with the run's token: same scope check, validation, errors and audit, logged in the
  run's record as a tool call. `kolo tool --list` and `kolo tool <name> --help` print the schema.
- **Generated, not written by hand:** the skill files and `kolo tool` come from the tool registry (descriptions,
  schemas, groups), with a test that fails when they drift.
- **The runner controls which skills a run sees:** the Agora skill plus any the room or agent asks for, not every skill
  the owner has installed (0102 found about 20,000 characters of owner skill descriptions in OpenCode's prompt).
- **No shell, no skill:** an agent without shell access keeps G's `agora_read`/`agora_call` fallback (cheap: same
  handler).
- **To check:** `kolo` reaches Agora from inside the outer sandbox (network and proxy); Codex's skill support on the
  installed version.

## 4. Summary of options

| Option | Saves (tokens per turn) | Effort | Risk to behaviour |
|---|---|---|---|
| A. Shorter descriptions | about 1,600 | low | low |
| B. Trim schemas and param text | about 1,800 | low-medium | low (structural) / low-medium (text) |
| C. Merge tools | about 800-1,000 | medium-high | medium-high |
| D. Profiles / roles | 4,500 to 12,400 depending on tier | medium | low (visible, recoverable) |
| E. Lazy loading | 10,000+ | high | medium-high |
| F. Guidance to guide / instructions | about 900 net | low | low-medium |
| G. Per-run profiles + lookup/call fallback | about 9,600 for a typical mention | medium | low (one extra lookup turn at worst) |
| **H. G's profiles + Agora skill + `kolo tool` (chosen)** | about 10,000+ for a typical mention | medium | low-medium (needs shell; skill support per runtime) |

Savings overlap: A, B and F together take about 14,400 down to about 9,500 (-34%, no change in capability); D applies on
top and its gains shrink as the tools get smaller (core after A+B: about 1,300).

## 5. Recommendation and order of work

1. **F + A on the 7 giants, and B-structural** (a day): artifact text to the guide, `set_prefs`/`get_prefs`/`list_models`/
   `get_usage` shortened, `additionalProperties:false` and null pairs stripped at `tools/list`. About 3,000 tokens, no
   behaviour change, every runtime benefits, and a profile built later starts from smaller tools. Add a test that fails
   when the total (or a single tool) exceeds a budget, so it stays down.
2. **G, per-run profiles with the lookup/call fallback** (0114's lean profile, generalized; see G's work list). This is
   the main saving (about 10,000 for most runs), works on all three runtimes, and fixes the local-model first-prompt goal.
   Add the OpenCode `permission` deny and Codex `disabled_tools` only if tools still leak in.
3. **Skip E's changing tool list** (`list_changed`, stateful MCP). Measure a Claude, a Codex and an OpenCode run's prompt
   size first; revisit only if G's fallback logs show models failing to find tools.
4. **B-text and the cheap merges (pins, move_task(s), avatars)** as clean-up, last. Skip the broader merging.

Not done: no tokenizer-exact count (chars/4 only), no check of installed Codex/OpenCode versions' `list_changed` or
`enabled_tools` support, no run to see what Claude Code actually sends after its own tool deferral.
