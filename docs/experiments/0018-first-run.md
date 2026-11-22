# 0018: first pipeline run

Status: **harness run done; the live run is done too** (issue 0049, written up in [0049-live-run.md](0049-live-run.md)). The runbook below is kept current for the next live run.

## What was run

### 1. The harness (fake CLIs, real Agora, real git)

`TestPipelineEndToEnd` (`internal/kolo/runner/pipeline_integration_test.go`) runs the whole pipeline against a real Agora API on a scratch Postgres database (one per test run, dropped afterwards), a real `kolo runner` (in process, with a temporary runner directory and home folder, no outer sandbox) and a real git repository made for the test. The "agents" are a fake Claude Code script that runs a scripted shell step in its working directory (commit a change, fix it, resolve a conflict) and the test, which sets the task's status with the run's own token, as the agent would with `update_task`.

The scenario: a scratch repository `github.com/acme/demo` with a verify script (fails when `value.txt` says `bad`), an approved `.agora/config.json`, and issue `0001`. Two tasks, two coders working in parallel, one reviewer:

- Task A (issue 0001, @elliot): the first commit breaks the build; the coder fixes it; the reviewer approves.
- Task B (@quinn): the build passes; the reviewer asks for a change; the coder makes it; the reviewer approves.
- Both change the same line of `shared.txt`, so whichever merges second conflicts and goes back to its coder, who rebases and resolves it.

Results (Apple M-series laptop, `go test -run TestPipelineEndToEnd -v`, three runs):

| Metric | Value |
|---|---|
| Wall time, both tasks from created to merged | 3.3–3.5 s (pipeline overhead only: the fake CLI takes milliseconds) |
| Build jobs | 5 (1 failed, 4 passed) |
| Merge jobs | 3 (1 conflict, 2 merged) |
| Agent runs | 9: coders 2 + 3, reviewer 1 + 3 (task A, task B); the loser of the merge race gets one more coder run and one more review |
| Review rounds | A: 1 (the failed build), B: 2 (review, conflict) |
| Run failures | 0 |
| Stalls (tasks with no owner) | 0: every status change had its next owner within one claim |
| Lead wakes | 0 (no lead in the harness; free checks are tested in `TestFreeCoderWakesLead`) |

What it confirmed:

- Each coder's CLI ran in its own task worktree (`<dir>/worktrees/github.com_acme_demo/<task>`), never the workspace; the reviewer ran in its own work directory.
- Builds of two tasks ran side by side; merges ran one at a time (the server held the second merge while the first ran).
- main in the owner's checkout ended with both changes, the conflict resolved, issue 0001 marked resolved with the code commit in a `#0001 Resolve: …` commit, and a clean working tree; the worktrees, `refs/agora/*` and build worktrees were gone.
- `scripts/pipeline-metrics.sql` runs against the schema (the test runs its queries and logs the rows).

### 2. The live run: runbook

The first live run (0049) followed this runbook; its results are in [0049-live-run.md](0049-live-run.md). It works against everything since 0018: the lead's scopes (0063), run-end next steps (0060), the time budget and `report_progress` (0064), home runners (0055) and runner pinning with the environment section (0067).

**Isolation.** Everything runs on this computer against a scratch server and database, never the production server, the owner's own runner or their kolo settings:

- Put every file in one scratch folder (`$S` below): the server's storage, kolo's settings and keys, the runner's directory, the workspace with the scratch repository.
- Run **every** `kolo` command with `XDG_CONFIG_HOME=$S/config` and `KOLO_KEYSTORE=file`. kolo then keeps its profiles in `$S/config/kolo/config.json`, the keys in `$S/config/kolo/credentials.json` (0600) instead of the macOS Keychain, the broker approvals in `$S/config/kolo/broker-approvals.json` and the shell's `PATH` (0066) in `$S/config/kolo/shell-path`. A two-line wrapper keeps it from being forgotten:

  ```sh
  #!/bin/sh
  export XDG_CONFIG_HOME=$S/config KOLO_KEYSTORE=file
  exec kolo "$@"
  ```

- Run your own `kolo runner` in the foreground or in the background, never as the service: no `kolo connect`, `kolo update`, `kolo runner reload` or `--print-launchd`. The runner passes `XDG_*` to the CLIs, but Claude Code and Codex keep their logins in `~/.claude` and `~/.codex` (or the Keychain), so they use the owner's existing sign-ins as they are.
- Start the runner with Claude Code's session variables unset (`env -u CLAUDECODE -u CLAUDE_CODE_SESSION_ID …`) when you start it from inside a Claude Code session. The runner drops them anyway (0059), but then nothing depends on it.

**Steps.**

1. **Server.** `createdb agora_exp0049`, then an env file with `PORT` (a free port, not 8090, 8097 or 8080), `BASE_URL=http://localhost:PORT`, `INSECURE=1`, `DATABASE_URL=postgres://localhost:5432/agora_exp0049?sslmode=disable`, `STORAGE_DIR=$S/storage` (no MinIO needed), `PORTIKO_EMBEDDED=1`, `SIGNUP=open`, `PORTIKO_REGISTRATION=open`, `PORTIKO_PASSWORDS=allow`, `PORTIKO_TEST_MAIL_DOMAINS=example.test`, `PORTIKO_RATE_LIMIT_EXEMPT=127.0.0.1,::1`, and new `COOKIE_KEY`, `SESSION_KEY` and `PORTIKO_CRYPTO_KEY` (`openssl rand -hex 32` each). `go build -o $S/bin/agora ./cmd/agora` and run it with that env file, logging to `$S/server.log`. Leave `SYSTEM1_URL` unset unless Laya is part of the experiment: run-end decisions then fall back to waking the lead.
2. **Owner and keys.** Sign up a mock owner through the embedded Portiko: copy the helpers before `def main()` in `scripts/e2e.py` (`Browser`, `signup`, `signin`, `api`; importing the file would run the whole suite) and call `signup("expowner@example.test", password)` with `PORTIKO_LOG` the server's log, where the sign-up code is written. (Avoid handles Agora reserves, such as `owner`: `/welcome` answers 422.) Make a room (`POST /api/v1/rooms`) and two keys with the session (`POST /api/v1/keys`):
   - a **runner key**, preset `runner` (`agents:run`), for `kolo runner`;
   - an **owner key** with `rooms:read rooms:create rooms:manage messages:write tasks:write teams:manage teams:instruct assets:read assets:write agents:manage`. The `agent` preset is not enough here: linking a room needs `rooms:manage`, making a team `teams:manage`, and pinning or changing agents `agents:manage`.

   Save both with the wrapper: `kolo config set --profile me --url http://localhost:PORT --key - < me.key`, the same for `--profile runner`.
3. **Scratch repository** in `$S/work/<repo>`: a tiny project (0049 used a Go module with three helpers and one test), three trivial issues as `issues/0001.md` … `0003.md` in the Issues.md format, `scripts/verify.sh` (for Go: `cd "$AGORA_REPO"`, `GOWORK=off GOPROXY=off GOFLAGS=-buildvcs=false`, then `go vet ./... && go test ./...`) and `.agora/config.json` naming it as `verify`. Run the script once as it is and once with `AGORA_PIPELINE=1`. Commit, `git remote add origin https://github.com/example/<repo>.git` (never pushed: merges stay local without `--pipeline-push`), then `kolo broker allow` in the checkout (wrapper, so the approval lands in the scratch config) and check it with `kolo broker list`.
4. **Room, team and roster.** `kolo --profile me room set dev --repo github.com/example/<repo>`, then

   ```sh
   kolo --profile me team create Exp --room dev --roster --prefix exp --coders 2 \
     --runtime lead=claude:haiku --runtime planner=claude:haiku \
     --runtime coder=claude:haiku --runtime reviewer=claude:haiku
   kolo --profile me team show exp
   ```

   The roster's lead gets `rooms:create`, `teams:manage` and `teams:instruct` (0063); `team show` prints no lead warning when it has them. For a Codex reviewer use `--runtime reviewer=codex:<model>` and set its effort with `PATCH /api/v1/agents/<prefix>-reviewer {"effort": "low"}` (the roster gives it `high`).
5. **Runner.** One of your own, with its own directory and the pipeline:

   ```sh
   kolo runner --profile runner --name exp0049 --notes "scratch runner" \
     --dir $S/runner --workspace $S/work --pipeline --concurrency 2 --timeout 30m
   ```

   The workspace is the checkout's parent, so the runner finds the checkout by its remote (or set `kolo config set --profile runner --repo-path github.com/example/<repo>=<checkout>`). `--timeout` is a cost backstop only. A run is no longer stopped by a wall clock (0064): it is told its **budget** (`--budget`, default 60 minutes; `--agent-budget HANDLE=DURATION` for one agent) and asked to call `report_progress` about every 5 minutes, and it is stopped only after `--stall` (default 15 minutes) with no output and no report. Trivial issues finish far inside the budget; for real ones, watch Agents → Activity's "doing: … · ETA" line and the `progress_*` columns of `agent_runs`.
6. **Pinning (optional, 0067).** To keep the experiment's agents on this runner when the owner has others: `kolo --profile me agents update <agent> --runner exp0049` for each. A pinned coder's tasks get this runner as their home (0055), so builds and merges run here too. Every run's system prompt has a "Your environment" section (runner, OS, tools, Postgres, sandbox and network rule, the `--notes`).
7. **Tasks.** `kolo --profile me task issues --team exp <checkout>`. Within a minute the free check wakes the lead, which assigns the tasks; from there the pipeline moves them.
8. **Run ends.** Each run should end with a next step (`continue`, `review`, `blocked: …`, `waiting: …`, `done`; 0060), as `next` on `update_task` or a last `Next: …` line. `agent_runs.next_step`, `end_action`, `end_by` and `end_reason` record what the server did with it, and the thread gets a **Run ended** line when nothing else moved the task.
9. **Watch and stop.** Poll `tasks` and `agent_runs` (status, reason, `end_action`) rather than the web page. Stop a run that loops (`kolo` runner log, or `DELETE` the queued runs) and note why. When every task is `done`, run the metrics:

   ```sh
   psql "postgres://localhost:5432/agora_exp0049?sslmode=disable" -v team=exp -f scripts/pipeline-metrics.sql
   ```

   Tokens are not stored by Agora. For Claude Code, the runner's `$S/runner/state.json` maps each session (key `<agent id>/<room or task:id>`) to Claude's `session_id`, whose log is `~/.claude/projects/<working directory with / as ->/<session_id>.jsonl`; sum `message.usage` over the `assistant` lines, once per `message.id` (a message with several content blocks is logged once per block). For Codex, the session logs are under `~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl` (`token_count` events). Peak room-budget use is the largest number of key-posted inbox items plus runs triggered by `via` messages in any 10 minutes (the query in `internal/store/messages.go`, `keyDeliveryAllowed`); compare it with the room's `agent_budget` (default 30).
10. **Clean up.** Stop the runner and the server, `dropdb agora_exp0049`, and remove `$S` (the scratch config holds the keys).

**Metrics to record**, per the issue: time per issue and time in each status (velocity); minutes waiting without an owner, lead wakes by check and held wakes (stalls); failed builds, review rounds and bugs found after merge (quality); runs and tokens per issue, per role and runtime (cost). Then compare: haiku everywhere vs. a Codex reviewer, one coder vs. two, with and without the planner.

## Tuning so far

From the harness and the design review, before any live run:

- **Jobs before runs in a claim**: a runner hands out a waiting build or merge before an agent run, so a coder's `needs_build` is acted on at once and a long agent run never delays a merge.
- **Builds in parallel, merges one at a time** (per team on the server, per repository on the runner).
- **Every return to the coder is a review round**, so a build that keeps failing is held for a person after the review-round limit (3) instead of looping, the same as review ping-pong.
- **The coder stops being "busy" at `needs_build`**: it is free for the next task while its build and review run (free checks), and is woken back on its first task only if that task comes back.
- **A runner error blocks the task** with the reason in its status note (rather than retrying silently), so the lead's lull check and a person see it.

From the first live run (0049, [0049-live-run.md](0049-live-run.md)):

- **Assignment is the wake-up.** The lead's check prompts and the roster no longer ask for an @mention to hand out a task; every role is told that status changes and assignments wake whoever is next, so reports, thanks and summaries go without @mentions (they were 19 of round 1's 30 runs, and they used up the room budget).
- **A coder leaves its task alone after `needs_build`** until it comes back, and the reviewer treats a regression as a change to make, not a follow-up.
