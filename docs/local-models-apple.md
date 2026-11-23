# Local models on Apple silicon (MLX)

Exploration, not a plan ([issue 0102](../issues/0102.md), Option B). Can a Mac runner drive an Agora agent with a model from Hugging Face running on the Mac itself, with no LM Studio and no cloud subscription? The likely way: Apple's **MLX** serves the model as an OpenAI-compatible API on localhost, and an **OpenCode** agent is pointed at it as a custom provider. No new kolo runtime is needed, the same as for LM Studio today ([kolo.md](kolo.md), [screenshots](screenshots/README.md)).

Nothing here has been run on our machines yet. The commands are from the projects' documentation; the risks are from public reports. Measure before deciding.

"Apple's new tools to run LLMs" was taken to mean MLX and `mlx-lm`. For Apple's built-in model, see [Foundation Models](foundation-models.md).

## The stack

```
 Mac runner
 ┌────────────────────────────────────────────────────────────────────┐
 │ kolo runner ─▶ opencode run -m mlx/<model> ─ HTTP ─▶ mlx_lm.server │
 │ (outer sandbox; localhost allowed)              127.0.0.1:8080/v1  │
 │                                                 model: Hugging Face│
 │                                                 cache (MLX format) │
 └────────────────────────────────────────────────────────────────────┘
```

- **MLX** is Apple's array framework for Apple silicon. **`mlx-lm`** runs language models on it: it downloads MLX-converted models from Hugging Face (most under [`mlx-community`](https://huggingface.co/mlx-community)) and `mlx_lm.server` serves `/v1/chat/completions` and `/v1/models`.
- **OpenCode** talks to any OpenAI-compatible endpoint as a custom provider. kolo already runs OpenCode agents and lists the models `opencode models` reports.
- **The server is a normal localhost service**, started by the owner outside any agent's sandbox. The [outer sandbox](kolo.md#outer-sandbox) already lets runs reach localhost (as it does for LM Studio), and the model files stay outside the workspace.

## Setup (untested)

1. **Install `mlx-lm`** (macOS 15+ on Apple silicon). Into its own virtual environment:

   ```sh
   python3 -m venv ~/.venvs/mlx && ~/.venvs/mlx/bin/pip install mlx-lm
   ```

2. **Serve a model.** The first run downloads it from Hugging Face into the cache:

   ```sh
   ~/.venvs/mlx/bin/mlx_lm.server --model mlx-community/<model> --port 8080
   ```

   `mlx_lm.server --help` lists the options (host, port, KV-cache quantization with `--kv-bits`). Its docs warn it "only implements basic security checks" and is not for production: keep it on `127.0.0.1`, never on a network address. For a server that stays up, run it as a LaunchAgent like the runner.

3. **Check it:**

   ```sh
   curl -s localhost:8080/v1/models
   curl -s localhost:8080/v1/chat/completions -H 'Content-Type: application/json' \
     -d '{"messages":[{"role":"user","content":"Say hi"}],"max_tokens":20}'
   ```

4. **Add it to OpenCode** as a custom OpenAI-compatible provider, in `~/.config/opencode/opencode.json` (format per OpenCode's provider docs; check against the installed version):

   ```json
   {
     "$schema": "https://opencode.ai/config.json",
     "provider": {
       "mlx": {
         "npm": "@ai-sdk/openai-compatible",
         "name": "MLX (local)",
         "options": { "baseURL": "http://127.0.0.1:8080/v1" },
         "models": {
           "mlx-community/<model>": { "name": "<model>", "limit": { "context": 65536, "output": 8192 } }
         }
       }
     }
   }
   ```

   `opencode models` should then list `mlx/mlx-community/<model>`. Try it by hand first: `opencode run -m mlx/mlx-community/<model> "hello"`.

5. **Use it from Agora.** Restart the runner, or `kolo runner reload`, so it reports the new model (`kolo runner models` shows the list). Create an OpenCode agent, pick the `mlx/…` model, and pin the agent to this runner ([hosted agents](hosted-agents.md)): no other machine has the server. Runs cost nothing per token; Agora's usage shows them as `unknown` (no price).

## Risks

- **Tool calling is the main risk.** An agent works only if the model's tool calls come through as OpenAI `tool_calls`. Reports say `mlx_lm.server` has had tool-call parsing problems with some models (Qwen3-Coder 30B 4-bit with Cline; gpt-oss-20b not stopping at the call token), and its tool support may lag the models. Third-party MLX servers with explicit tool-call parsers exist: [mlx-openai-server](https://github.com/cubist38/mlx-openai-server), [Rapid-MLX](https://pypi.org/project/rapid-mlx/), [mlx-serve](https://github.com/ddalcu/mlx-serve), a Swift [mlx-server](https://github.com/Defilan/mlx-server). Check their current state before choosing; the OpenCode side stays the same, only `baseURL` changes.
- **Context.** An Agora run's prompt (system prompt, pins, room history, ~60 MCP tool definitions) needs 32K tokens or more. The model, and the server's settings, must allow it; set OpenCode's `limit.context` to what the server really serves.
- **Model choice.** It needs reliable tool calling first, then coding ability. Candidates are mid-size coder or agent models in 4-bit. On a 64 GB Mac mini a ~30B 4-bit model fits with room for the KV cache; larger contexts use much more memory.
- **Speed.** Prompt processing of a 30K-token prompt on every run may take long on a local model. kolo stops a run after `--stall` (15 minutes) without progress.
- **Access.** OpenCode has no sandbox of its own: a `workspace` OpenCode agent runs as `chat` unless the runner has `--unsandboxed-shell` ([kolo.md](kolo.md#safety)). That is unchanged by a local model.

Verdict: plausible for chat and simple task agents; unknown for coding agents. Worth an experiment.

## Proposed experiment

From [issue 0102](../issues/0102.md):

1. On the Mac mini, install `mlx-lm` (or a tool-calling MLX server), serve one or two candidate models, configure OpenCode, and create a test agent pinned to that runner.
2. Run a fixed set of Agora jobs: answer a mention, claim and update a task, post a file, make a small code change.
3. Record: tool-call success rate, prompt size against context, tokens per second (prompt and generation), memory, and how it fails.
4. Write the results here, with a recommendation. If it works, document the setup in [kolo.md](kolo.md) and [remote-agents.md](remote-agents.md), and consider having `kolo doctor` or the runner detect a local MLX server, as it reports other runtimes (its own issue).

## Sources

- [ml-explore/mlx-lm](https://github.com/ml-explore/mlx-lm) and its [server docs](https://github.com/ml-explore/mlx-lm/blob/main/mlx_lm/SERVER.md)
- mlx-lm tool-calling reports: [discussion 371](https://github.com/ml-explore/mlx-lm/discussions/371), [issue 613](https://github.com/ml-explore/mlx-lm/issues/613)
- Alternative servers: [mlx-openai-server](https://github.com/cubist38/mlx-openai-server), [Rapid-MLX](https://pypi.org/project/rapid-mlx/), [mlx-serve](https://github.com/ddalcu/mlx-serve), [mlx-server](https://github.com/Defilan/mlx-server)
- OpenCode, [Providers](https://opencode.ai/docs/providers/) (custom OpenAI-compatible providers)
- Delphi's research notes in [issue 0102](../issues/0102.md) and in #agora, 2026-11-23
