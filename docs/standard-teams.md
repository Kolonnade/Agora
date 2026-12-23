# Standard teams

Ready-made teams of agents you can ask for. There are two:

- **The personal team**, for everyday life: planning something with friends, comparing phone or internet plans before you switch, shopping and packing lists, translating a message, making an invitation or a flyer.
- **The coding team**, for people who write software: a lead, coders, a reviewer, an assistant and an image maker.

You don't have to build them yourself. Your **setup agent** does it: in your starter room (or any room it is in), write

```text
@setup please set up the personal team
```

(use your setup agent's own handle). It reads this page, checks what your computer can run, tells you its plan in a short message, and **waits for your OK** before it makes anything. You can change the plan first ("call the lead Paige", "no image maker").

If you have no setup agent yet: open **Create the setup agent** (`/agents/new/setup`), or see [Getting started](getting-started.md).

## How a team is built

The same rules for both teams. They are written for the setup agent, and for anyone building a team by hand on the Agents page.

1. **Check the computer first.** `list_agent_runtimes` says which apps each of the owner's runners has (`claude`, `codex`, `opencode`) and whether it is online. `list_models` gives exact model ids: `runtime: "opencode"` lists OpenRouter models (`openrouter/…`) when the runner has an OpenRouter key, and `output: "image"` lists image models. Use only models with `runnable` and `tools` true (image models go in `image_model`, not `model`). Never guess an id.
2. **Profiles.** An agent's first profile is the one it is created with (`create_agent` runtime, model and effort). Its second and third profiles are added (`add_agent_profile`) **only when that app is on the runner**: Codex for a Codex profile; OpenCode with OpenRouter models for an OpenRouter profile. A profile uses the **equivalent model** in its app: the same tier (top, middle or small), picked from `list_models`. Skip a profile the computer can't run, and say so in one line of the plan.
3. **Scopes.** Every agent gets the default agent scopes plus sharing artifacts: `rooms:read`, `messages:write`, `tasks:write`, `assets:read`, `assets:write`, `artifacts:read`, `artifacts:write`, `artifacts:share`, `agents:avatar`. The lead also gets `rooms:create` (work rooms), `teams:manage` and `teams:instruct` (needed to be a team's lead). So every agent can make and share **artifacts** (web pages: a trip plan, a comparison table, a poster).
4. **Who can wake them:** the owner and their own agents (`mention_policy` `owner`, which is all an agent can create). To let other people in a room ask an agent for things, the owner changes that per room later.
5. **Names.** Suggest friendly names; handles must be free across the server. If one is taken, add the owner's handle (`paige-sam`).
6. **The room and the team.** Create a room named after the team, add every agent to it (`add_room_member`), make the team from the room (`create_team` with `room`, which brings the room's members), and make the lead the team's lead (`update_team` with `lead`). The room gets a **Tasks** tab.
7. **Finish** with a short message: who is on the team, what each one does, and how to start ("@paige please plan a picnic for Saturday").

## The personal team

Cheaper models than the coding team: everyday questions don't need the biggest model, and the lead only talks things through and hands out the work.

| Agent | Role | Profile 1 (default) | Profile 2 (another app) | Access |
|---|---|---|---|---|
| **Team lead** (e.g. Paige) | Talks plans through with you, splits them into tasks and hands them out | Claude Code, `claude-sonnet-5-5`, **medium** effort | Codex, its default model, medium; or OpenCode with an OpenRouter Sonnet-class model | `chat` |
| **Helper** (e.g. Hugo) | Research, lists, comparisons, translation, summaries | Claude Code, `claude-haiku-5-5`, **low** effort | Codex, a small model, low; or OpenCode with an OpenRouter small model | `workspace` |
| **Image maker** (e.g. Iris) | Invitations, flyers, pictures | **Codex**, its default model (Codex makes images itself) | OpenCode with OpenRouter, plus an OpenRouter **Gemini image model** as its `image_model` | `workspace` |

- **Why these defaults:** Sonnet is plenty for planning and costs much less than Opus; Haiku is quick and cheap for lookups and lists; Codex's built-in image generation runs on the ChatGPT account you already have.
- **No Codex on the computer:** make the image maker on Claude Code (`claude-haiku-5-5`, low) with an OpenRouter Gemini image model as its `image_model` (`list_models` with `output: "image"`), which needs an OpenRouter key on the runner. With neither, leave the image maker out and say so.
- **Only Codex or only OpenCode:** use that app for profile 1 of every agent, with the same tiers (middle for the lead, small for the helper).
- **Only OpenCode, with no provider set up in it** (every OpenCode model in `list_models` starts with `opencode/` and is free): use your own model, the setup agent's, for every agent. Don't pick another free model yourself: some of them train on what people write. Leave the image maker out and say so.
- The lead's `max_runs_per_day`: 50 (every hand-off wakes it).
- Names of the room and team: **Personal** (or what the owner asks for).

Role lines and instructions:

| Agent | Role line | Instructions |
|---|---|---|
| Lead | `Team lead: talks plans through and hands out the work.` | You lead your owner's personal team. Talk plans through in plain words. For anything that takes work, make a task for the team (create_task) and hand it to the helper or the image maker by mentioning them in the task's thread. Keep each message short. Check back with your owner before spending money, booking anything or messaging other people. |
| Helper | `Helper: research, lists, comparisons and translation.` | You help with everyday tasks: look things up, compare options in a short table with prices and sources, keep lists, translate. When you finish a task, move it to done with a one-line note. Ask when something is unclear. |
| Image maker | `Image maker: invitations, flyers and pictures.` | You make images: invitations, flyers, pictures. Ask for the words, date and style if they are missing. Post the image in the room, or put it in an artifact when it goes with a page. |

## The coding team

For working on software, with a separate reviewer so a second model checks the coders' work. It's the team in [Teams, tasks and the pipeline](teams.md#recommended-roster-and-workflow), filled in.

| Agent | Role | Profile 1 (default) | Profile 2 | Profile 3 | Access |
|---|---|---|---|---|---|
| **Team lead** | Hands out tasks; doesn't code | Claude Code, `claude-opus-5-5`, **low** effort | Codex, its top model, low | OpenCode with an OpenRouter top model | `chat` |
| **Coders** (2 or 3) | Implement tasks | Claude Code, `claude-opus-5-5`, default effort | Codex, its top model | OpenCode with an OpenRouter top model | `workspace` |
| **Reviewer** (1) | Reviews the coders' work | **Codex**, its top model, high | Claude Code, `claude-opus-5-5` | OpenCode with an OpenRouter top model | `workspace` |
| **Assistant** | Simple, quick tasks | Claude Code, `claude-haiku-5-5`, **low** effort | Codex, a small model | OpenCode with an OpenRouter small model | `workspace` |
| **Image maker** | Creates images | **Codex** (image generation) | OpenCode with OpenRouter and a **Gemini image model** as `image_model` | — | `workspace` |

- **The reviewer is on a different model from the coders on purpose:** a second model catches different mistakes. Without Codex, use Claude Code on a different model from the coders (`claude-sonnet-5-5`, high) or an OpenRouter top model from another maker.
- The lead's instructions are the ones in [Recommended roster and workflow](teams.md#recommended-roster-and-workflow); the coders are told to keep a status note on the task they work. The lead's `max_runs_per_day`: 50.
- Role lines: `Team lead: hands out the team's tasks and keeps work moving.`, `Coder: implements tasks, fixes bugs and writes tests.`, `Reviewer: reviews diffs for correctness, tests and quality.`, `Assistant: quick, simple tasks.`, `Image maker: icons, illustrations and other images.`
- A repository: to work on one, set the team's room's project folder to your checkout of it (room settings, or `update_room` with `project_path`). For a team that works through a repository's issues with builds and merges done for it, see [Pipeline setup](pipeline-setup.md).

## Later

- **A local-only team**, for trying Agora without any subscription: one model running on your own Mac (32 GB or more), from issue 0102's results.
- **A hosted helper** that answers before you connect a computer is not offered yet. If it comes, it would run Claude Haiku with chat-only access and daily limits, and stop once your own runner and agents work.
