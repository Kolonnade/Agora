# 0018: first pipeline run

Status: **harness run done; the live run with real models is a follow-up for the owner** (issue 0049).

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
| PM wakes | 0 (no PM in the harness; free checks are tested in `TestFreeCoderWakesPM`) |

What it confirmed:

- Each coder's CLI ran in its own task worktree (`<dir>/worktrees/github.com_acme_demo/<task>`), never the workspace; the reviewer ran in its own work directory.
- Builds of two tasks ran side by side; merges ran one at a time (the server held the second merge while the first ran).
- main in the owner's checkout ended with both changes, the conflict resolved, issue 0001 marked resolved with the code commit in a `#0001 Resolve: …` commit, and a clean working tree; the worktrees, `refs/agora/*` and build worktrees were gone.
- `scripts/pipeline-metrics.sql` runs against the schema (the test runs its queries and logs the rows).

### 2. The live run: not done here

The live run needs real CLIs signed in. Claude Code with a temporary `HOME` has no login, and copying the owner's credentials into a scratch home is not something to do unattended, so this run is left for the owner (issue 0049). Everything it needs is in place:

**Runbook** (a local server and a scratch database only; never the production server or a real runner directory):

1. `createdb agora_exp_0018`; `DATABASE_URL=postgres:///agora_exp_0018?host=/tmp PORT=8099 ENV_FILE=.env.exp scripts/dev-env.sh`, then run the server with that env file (as `scripts/dev-run.sh` does) in a Batty server pane.
2. Sign up an owner with the embedded Portiko (password), make a room and a team from it, and **Create this team** on the team page (prefix `exp`, 2 coders, planner on). For the cheap first run, set every role's runtime to Claude Code with `haiku` (`kolo team create exp --roster --runtime pm=claude:haiku --runtime planner=claude:haiku --runtime coder=claude:haiku --runtime reviewer=claude:haiku`), then a second run with the reviewer on Codex.
3. A scratch repository with 3 trivial issues (`issues/0001.md` … `0003.md`, e.g. "add a `--version` flag", "fix the off-by-one in `count.sh`", "add a test for `slug.sh`"), a `scripts/verify.sh` that runs its tests, and `.agora/config.json` listing it as `verify`. `git remote add origin https://github.com/you/exp-0018.git` (never pushed). `kolo broker allow` in it.
4. Link the room to that remote (room settings → Repository); `kolo config set --repo-path github.com/you/exp-0018=<checkout>`.
5. `kolo runner --dir /tmp/exp-runner --pipeline --workspace <parent of the checkout>` (a runner directory of its own; the CLIs use your normal login).
6. `kolo task issues --team exp <checkout>`: three tasks. The free check wakes the PM, which assigns them.
7. When all are `done` (or after an hour), `psql "postgres:///agora_exp_0018?host=/tmp" -v team=exp -f scripts/pipeline-metrics.sql`, and token use from the CLIs' session logs (`~/.claude/projects/…`, Codex's `~/.codex/sessions`), by run id from `agent_runs`.

**Metrics to record**, per the issue: time per issue and time in each status (velocity); minutes waiting without an owner, PM wakes by check and held wakes (stalls); failed builds, review rounds and bugs found after merge (quality); runs and tokens per issue, per role and runtime (cost). Then compare: haiku everywhere vs. a Codex reviewer, one coder vs. two, with and without the planner.

## Tuning so far

From the harness and the design review, before any live run:

- **Jobs before runs in a claim**: a runner hands out a waiting build or merge before an agent run, so a coder's `needs_build` is acted on at once and a long agent run never delays a merge.
- **Builds in parallel, merges one at a time** (per team on the server, per repository on the runner).
- **Every return to the coder is a review round**, so a build that keeps failing is held for a person after the review-round limit (3) instead of looping, the same as review ping-pong.
- **The coder stops being "busy" at `needs_build`**: it is free for the next task while its build and review run (free checks), and is woken back on its first task only if that task comes back.
- **A runner error blocks the task** with the reason in its status note (rather than retrying silently), so the PM's lull check and a person see it.
