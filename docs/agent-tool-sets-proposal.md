# Proposal: per-agent tool sets, skills and delegation

Status: **proposal**, 2026-11-30. Nothing built. Follows [#0117](../issues/0117.md) (tool profiles), which is resolved.

## Why

Every model turn of a run resends the tool definitions, the skill list and the CLI's own system prompt. #0117 cut Agora's share by giving each run a *profile* of tools, but the profile is chosen by the runner and the kind of run, not by the agent. Most agents need far less than their profile:

- Elliot and Darlene (moving to Agora in [#0127](../issues/0127.md)) only read facts through the broker and answer. The runner posts the CLI's final answer as the agent ([hosted-agents.md](hosted-agents.md)), so they need **no** Agora MCP tool at all, only `run_authorized`. Today a mention run gives them `chat`: about 3,400 tokens of tools per turn.
- A translator or list-keeper needs two or three tools.
- A coder needs `work`; only a manager needs `manager`.

The goal: an agent's run carries only what that agent is allowed and expected to use, so smaller, cheaper models do more of the work and every run costs less.

## What exists (from #0117)

| Profile | Tools | About |
|---|---|---|
| `core` | messages, replies, inbox, threads, `fetch_file`, tasks, `report_progress` | 2,100 tokens |
| `chat` | core + rooms, members, pins, search, files, `whoami`, `get_agent_guide` | 3,400 |
| `work` | chat + artifacts, task moves, work rooms, git status, sessions, teams | 7,100 |
| `manager`, `full` | everything | 12,500 |

- The list carries only tools the run token's **scopes** allow; a profile only narrows (`internal/mcp/profile.go`).
- `agora_read` / `agora_call` reach any tool outside the profile that the scopes allow.
- `kolo runner --tool-profile auto`: `core` for local models, `work` for task runs, `chat` otherwise.
- Measured first prompt of a one-turn run: Claude (Opus) 32.7k → 22.0k, DeepSeek V4.1 Flash 22.6k → 15.2k, Codex 20.6k → 20.3k (unchanged).

What's left in those 15–22k is mostly not Agora's tools: the CLI's own system prompt and built-in tools, the skills the run loads (hosted Claude runs load the owner's `~/.claude/skills` via `--plugin-dir`), the agent's instructions and the room context.

## Proposal

### 1. Tool sets per agent

Add to each agent (and so to the run claim):

- **`tool_profile`**: `none`, `core`, `chat`, `work`, `manager`, `full` or `auto` (default `auto`: today's behaviour). `none` is new: no Agora tools, only what the runner itself adds (the broker's `list_authorized`/`run_authorized`).
- **`tools`**: an optional exact list of tool names, on top of the profile (`tool_profile: none, tools: [read_room]`). Unknown names are refused when saved.
- **`tool_fallback`**: `on` (default) keeps `agora_read`/`agora_call`; `off` is strict: the agent can't reach past its list. Strict suits narrow, cheap-model agents that should never wander.

Rules:

- **Scopes stay the ceiling.** The tool set narrows what the key's scopes allow; it never grants a tool. A tool in `tools` that the scopes don't allow is left out and the agent's page says so.
- **The agent's setting beats the runner's `--tool-profile`**, except that a runner may cap it lower (a runner for local models can stay at `core`). The runner log names the profile, the extras and whether fallback is on, as it names the profile today.
- **Task runs** keep `work` unless the agent says otherwise, since the pipeline's tools are there.
- Settable on the agent's page, `PATCH /api/v1/agents/{agent}` `{tool_profile, tools, tool_fallback}` and `kolo agents tools <agent> --profile none --add read_room --no-fallback`. Audited as `agent.tools.update`.
- **Doctor and the agent page show the cost:** the token size of the agent's tool list for its runtime (the `TestToolListBudget` measure), so the owner sees what a choice costs.

### 2. Skills per agent

Settles #0117's undecided item 5. Today a hosted Claude run loads every skill in the owner's `~/.claude/skills` (16 on Brennan's Mac); each skill's description is in every prompt, whatever the agent does.

- Add **`skills`** to the agent: `owner` (today's behaviour), `none`, or a list of skill names. The runner builds the `--plugin-dir` from just those (Codex and OpenCode: their equivalent, or nothing).
- Default `owner` for existing agents, so nothing changes until someone narrows it; new agents created from the web default to `none` plus the Agora skill.

### 3. Find out where Codex's tokens go

Codex's first prompt didn't move in #0117 (20.3k with every profile) and its per-turn input rose. Before tuning further, measure a Codex run with no Agora MCP server at all and with `none`, and record what the fixed part is (its system prompt, its own tools, lazy MCP loading). The answer decides whether `none` helps Codex agents at all.

### 4. Delegation instead of one wide agent

Tool sets make narrow agents cheap. The other half is letting a narrow agent hand part of a job to another agent and get the answer back, instead of one agent carrying every tool:

- **Inside a run:** the CLI's own subagents (Claude Code's Agent tool) work at `full` access only; `chat` and `workspace` leave the Agent tool off the runner's tool list ([teams.md](teams.md#subagents-in-a-hosted-run)). Offer it per agent at `workspace` (`subagents: on`). Cheap to add; a subagent shares the parent's tools and sandbox, so it saves no tool tokens, only parent context.
- **Across agents:** a `delegate {agent, prompt}` tool that starts a child run of another agent linked to the parent (`parent_run_id`), and resumes the parent with the child's answer, as task continue-runs do. The child has *its own* tool set, model and runner, so a planner on Opus can hand bulk steps to a DeepSeek agent with `core` tools. Limits: the hop limit, the room budget and daily runs apply; an agent can't delegate to itself; a busy child queues (one run per agent).

Delegation is larger work and should follow 1–3; it's here because it's what makes narrow tool sets usable for complex jobs.

## Order and measuring

1. Tool sets (1) and the Codex measurement (3), measured with the #0117 harness ([0117/run.py](../issues/0117/run.py)): first-prompt tokens and per-turn input for `none`, `core` and a two-tool list, on Claude, Codex, DeepSeek and a local model, plus scenario pass rates.
2. Skills (2), measured the same way on Claude.
3. Elliot and Darlene go live in #0127 with `tool_profile: none`, `tool_fallback: off`, `skills: none`. Their runs' usage (`get_usage group_by=agent`) is the real-world check.
4. Delegation (4), as its own issue once 1–3 have numbers.

## Open questions

- Is `none` too strict as a name for "only the runner's own tools"? (`broker`, `answer-only`)
- Should `tool_fallback: off` also hide `get_agent_guide`, or keep it as the one way to learn more?
- Should a team's duty (coder, reviewer, lead) imply a tool set, so the roster sets it?
