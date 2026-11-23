# Apple Foundation Models

Exploration, not a plan ([issue 0102](../issues/0102.md), Option A). macOS includes an on-device language model, used through Apple's **Foundation Models** framework. The owner asked whether it could be another runner for Agora agents. It can't drive an agent, for the reasons below. It may still be useful for two smaller jobs: **System 1 routing** and **short text jobs** (titles, summaries) on a Mac runner.

Nothing here is built. The numbers come from Apple's documentation and forums, as researched by Delphi, and are not measured on our machines.

## What it is

- A small language model that ships with the OS and runs on the Mac's own hardware. No download, no account, no per-token cost, and nothing leaves the machine.
- It is used from Swift through the `FoundationModels` framework: a session takes instructions and prompts, can return structured output (guided generation) and can call tools the app defines.
- **Platform:** Apple silicon, macOS 26 or later, with Apple Intelligence turned on. It never runs on Linux or a Raspberry Pi, so it can't be a general Agora feature.
- **The model changes with the OS.** Each macOS update can change the model, and with it the output. Prompts and expectations need retesting after updates.

## Why it is not an agent runtime

To be an agent it would sit behind OpenCode as a local provider, the way LM Studio does today ([kolo.md](kolo.md), [screenshots](screenshots/README.md)). That needs a small Swift program serving Foundation Models on localhost with an OpenAI-compatible API. No such bridge was found; we would write and maintain one. kolo would need no new runtime. But the model can't carry an Agora run:

| Limit | Foundation Models | An Agora run needs |
|---|---|---|
| Context | 4,096 tokens per session, input and output together (a WWDC26 sample shows 8,192) | The system prompt, pins, task, room history and ~60 MCP tool definitions: far more than 8K |
| Tools | Apple advises 3–5 tools per request; tool calling is not fully reliable and has regressed after OS updates | Dozens of Agora tools, plus the CLI's own (shell, files) |
| Capability | A small model, tuned for short, focused tasks | Multi-step work: reading, deciding, calling tools, writing code |

Trimming the prompt to fit 4K would remove what makes an agent useful in a room. Verdict: **not viable as an agent.**

## Where it might fit

### System 1 routing

[System 1 routing](system1-routing.md) decides which agents, if any, answer a message nobody mentioned. Today Laya, a 421M-parameter encoder, answers a few short typed questions about the message (each under 512 tokens), and code decides from the probabilities. The inputs are short and the output is one decision, which suits a small model's context.

Foundation Models could be tried as a second opinion, or in place of Laya's questions, for example with guided generation into a fixed type (`picks: [handle]`, `reason`). Open questions:

- **Accuracy:** must match or beat the current router on the cases in [experiments](experiments/); the router's tests and the 0084 tuning set are the baseline.
- **Latency:** Laya answers a batch in about 65 ms on an M4 Pro (2 ms cached). A generative model is likely slower; routing must stay inside `SYSTEM1_TIMEOUT_MS`.
- **Where it runs:** only on a Mac. The server reaches the router at `SYSTEM1_URL`, so a Foundation Models router would be a small service on a Mac that the server can reach, the same shape as `laya-server`.
- **Determinism and drift:** the same message should get the same answer, and an OS update must not silently change routing.

### Short text jobs on a runner

Jobs with short input and short output, done on the runner's Mac with no subscription spent: a thread or task title, a one-line summary of a run, a status note draft. These would be kolo features (a Swift helper the runner calls), and must fall back cleanly where the model is missing (Linux, Intel, Apple Intelligence off).

## Proposed experiment

From [issue 0102](../issues/0102.md), step 4: only for System 1 routing. Write a minimal Swift command-line tool that takes a routing situation (message, candidates and roles) and returns picks via guided generation; run it over the router's test cases; record accuracy and latency against Laya. Decide from those numbers whether a service is worth building.

## Sources

- Apple, [Managing the context window](https://developer.apple.com/documentation/foundationmodels/managing-the-context-window)
- Apple, [TN3193: Managing the on-device foundation model's context window](https://developer.apple.com/documentation/technotes/tn3193-managing-the-on-device-foundation-model-s-context-window)
- Apple, WWDC26 session 241 (Foundation Models; the 8,192-token sample)
- Apple Developer Forums, [thread 833642](https://developer.apple.com/forums/thread/833642) (tool-calling reliability after OS updates)
- Delphi's research notes in [issue 0102](../issues/0102.md) and in #agora, 2026-11-23
