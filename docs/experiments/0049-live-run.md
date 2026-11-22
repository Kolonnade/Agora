# 0049: first live pipeline run

The first run of the issue-to-merge pipeline with real models, on 2026-11-22, following the runbook in [0018-first-run.md](0018-first-run.md#2-the-live-run-runbook). Two rounds of three trivial issues each, on a scratch server and repository on one Mac:

- **Round 1:** every role on Claude Code with `haiku` (`claude-haiku-5-5`), the roster's instructions as of `300d973`.
- **Round 2:** the reviewer on Codex with its cheapest current model, `gpt-6-luna`, effort `low`; everything else on haiku. The server and kolo were rebuilt with the first tuning below (round 1's findings) before this round, so round 2 measures both changes at once. Every agent of the round was pinned to the scratch runner (0067).

Then two one-message probes of the subagent question. Total model spend: about **$0.16** of Claude usage at API prices (on the owner's Claude Code sign-in, so no API bill) and about **680k Codex tokens**, 89% of them cached, on the owner's ChatGPT sign-in.

## Setup

| | |
|---|---|
| Server | Agora from `main` (`300d973`, then the round 2 build), port 8149, database `agora_exp0049`, `PORTIKO_EMBEDDED=1`, `INSECURE=1`, `STORAGE_DIR` in the scratch folder, Laya off (`SYSTEM1_URL` unset) |
| kolo | Same build; every command with `XDG_CONFIG_HOME=<scratch>/config` and `KOLO_KEYSTORE=file` |
| Runner | `kolo runner --profile runner --dir <scratch>/runner --workspace <scratch>/work --pipeline --concurrency 2 --timeout 30m`, in the background, defaults otherwise (budget 60m, stall 15m) |
| Team | `kolo team create --roster --prefix exp --coders 2` (lead, planner, two coders, reviewer), runtimes overridden as above |
| Repository | A Go module with three helpers (`CountWords`, `Slug`, `LastN`) and one test; `scripts/verify.sh` = `go vet ./... && go test ./...`; approved with `kolo broker allow` into the scratch config; `origin` never pushed |
| Issues | Round 1: 0001 `LastN` off by one, 0002 `Slug` has no tests, 0003 no `Version` constant. Round 2: 0004 `Slug` keeps punctuation, 0005 no `Reverse` helper, 0006 `LastN` panics on a negative n (the bug round 1 merged) |

## Results

### Velocity

| Issue | Created → claimed | → first `needs_build` | → done | Total |
|---|---|---|---|---|
| 0001 | 58 s | 11 s | 2 min 32 s | **3 min 40 s** |
| 0002 | 59 s | 9 s | 43 s | **1 min 50 s** |
| 0003 | 1 min 59 s (waited for a free coder) | 7 s | 44 s | **2 min 49 s** |
| 0004 | 34 s | 17 s | 51 s | **1 min 41 s** |
| 0005 | 36 s | 10 s | 28 s | **1 min 13 s** |
| 0006 | 1 min 33 s (waited for a free coder) | 11 s | 24 s | **2 min 8 s** |

Round 1 finished its three issues in 3 min 41 s (49 done per hour), round 2 in 2 min 8 s (84 per hour). Time in each status, summed over the round's tasks (`scripts/pipeline-metrics.sql`):

| Status | Round 1 (min) | Round 2 (min) |
|---|---|---|
| open | 3.9 | 2.7 |
| in_review | 3.1 | 1.5 |
| changes_requested | 0.5 | — |
| claimed | 0.4 | 0.6 |
| approved | 0.2 | 0.1 |
| needs_build | 0.2 | 0.1 |

`open` is mostly the free check's one-minute cadence (the lead was first woken 52 s and 28 s after the tasks were made) and the third task of each round waiting for one of the two coders. Builds and merges took about a second each (`avg_s` 0.3–0.8, queued 1–3 s). `in_review` in round 1 is inflated by the reviewer's queue: it ran one run at a time and most of its 11 runs were not reviews (below).

### Stalls and failures

- **No task waited without an owner** apart from the free check's cadence and the expected wait for a free coder. No idle or lull checks fired. No run failed, stalled or hit the budget; the longest run took 36 s, so nobody called `report_progress` (the 5-minute cadence was never reached) and the 60-minute budget and 15-minute stall window were not exercised.
- **Failed builds: 0** of 8. **Merge conflicts: 1** (round 1: 0001 and 0002 both appended a test to the end of `count_test.go`); it went back to the coder, which rebased and resolved it in 33 s.
- **Held wakes: 1** in the pipeline (round 1's room budget, below), plus the owner's own two probe messages six minutes after round 1, held by the same budget.

### Quality

| | Round 1 | Round 2 |
|---|---|---|
| Review rounds | 1 (0001, the merge conflict) | 0 |
| Builds per task | 0001: 3, others 1 | 1 each |
| Bugs found after merge | **1**: since 0001's fix, `LastN(xs, -1)` panics (it returned an empty slice before) | 0 found (code read, tests run, edge cases checked) |

The round 1 bug was **seen and let through by the reviewer**: haiku approved 0001 with "Non-blocking follow-up: n=-1 now panics (old code returned empty); worth a guard in a later task." It became issue 0006 in round 2 and was fixed there. 0001's third build was waste: after the conflict was fixed and the task was back in review, a coder run woken by a stray @mention rebased it again onto a main that had moved and set `needs_build`, which pulled it out of review (the reviewer's approval then failed with 409).

The Codex reviewer's notes were short and specific ("Reviewed commit 6502599: Reverse allocates a separate result and correctly reverses elements; tests cover nil, empty, and non-empty inputs plus input preservation. No issues found."). With three easy, correct changes it approved all three, so this round says nothing about whether it would have caught 0001's regression.

### Cost: runs and tokens per role

| Role | Round 1 runs (run time) | Round 2 runs (run time) |
|---|---|---|
| Lead | 5 (21 s) | 2 (9 s) |
| Coders | 14 (190 s) | 7 (72 s) |
| Reviewer | 11 (120 s) | 3 (72 s, Codex) |
| **Total** | **30** | **12** |

Why each run started (`agent_runs.reason` and the triggering message's `via`):

| Trigger | Round 1 | Round 2 |
|---|---|---|
| Free check (lead) | 2 | 2 |
| Lead's assignment (coder) | 3 | 3 |
| Pipeline hand-off (reviewer, or back to the coder) | 6 | 3 |
| **@mention in an agent's message** | **19** | **4** |

So in round 1 **19 of 30 runs (63%) were agents waking agents with @mentions** of things the woken agent already had: the lead assigned each task *and* @mentioned the coder in its thread *and* posted a summary @mentioning both coders; coders and the reviewer ended runs with "@exp-pm: …" status reports and "@exp-reviewer …" notes; the lead answered "@exp-coder-2 Thanks". Most of those runs answered "nothing to do" in a few seconds, but each one queued behind real work for the same agent (one run per agent at a time), and one did harm (the rebase above).

Tokens, from the CLIs' session logs (Claude Code: `message.usage` per assistant message in `~/.claude/projects/…/<session>.jsonl`, found through the runner's `state.json`; Codex: the last `token_count` of each `~/.codex/sessions/…/rollout-*.jsonl`):

| Role | Round 1 output / cache read / cache write | Round 2 |
|---|---|---|
| Lead (haiku) | 2.4k / 216k / 53k | 1.1k / 133k / 19k |
| Coders (haiku) | 32.2k / 3.01M / 216k | 13.2k / 788k / 102k |
| Reviewer | haiku: 19.5k / 1.62M / 114k | Codex `gpt-6-luna`: 2.4k output, 677k input of which 600k cached |
| Claude at API prices | **$0.12** | **$0.03** (Claude roles only) |

Uncached input was under 100 tokens per role: Claude Code caches nearly the whole prompt, so cache reads dominate. Per review, the haiku reviewer used about 3.9k output tokens and the Codex one about 0.8k, but Codex read about 225k input tokens per review (it reads more files around the diff); haiku read about 325k per real review including its chatter runs.

### Room budget

The room budget counts key-posted messages' inbox items plus runs started by any `via` message in the last 10 minutes (default 30).

- **Round 1 hit it: 30 of 30**, all within four minutes. Of the 30 deliveries, 6 were pipeline hand-offs, 2 free checks and **22 agents' messages** (3 assignments and the 19 @mention wakes). The one wake it held was harmless chatter (the reviewer telling a coder, after the merge, that the review was done), so here the budget did its job. But it kept holding for 10 minutes: the owner's two messages posted with their own key six minutes later were held too.
- **Round 2 peaked at 12 of 30.**
- **Should `via pipeline` hand-offs be exempt?** Not on this evidence: they were 6 of 30 and 3 of 12. A task needs about three budgeted deliveries when nothing goes wrong (the lead's assignment, the reviewer's hand-off, and the free check it shares with others), so the default 30 allows roughly ten tasks per room per 10 minutes once chatter is gone. A larger team with fast tasks could reach that; revisit with a real repository and more coders before exempting anything.

### Run ends (0060)

Of the 44 runs (both rounds and the probes), 14 gave a next step: `review` 10 times, `done` 4 times. Coders gave `review` after setting `needs_build` themselves, so the server only posted "Run ended … Its next step: ready for review; the task is already needs_build" (or `in_review`) lines, 5 of them; the other steps needed nothing because another run was queued or the task had moved on. No run needed a lead wake or an owner's attention. The 30 runs without a step were the chatter runs, the lead's checks and the probes, which aren't task work.

### The planner

The haiku lead never used the planner in either round: it assigned every task straight to a coder, although the roster's lead instructions say to send unplanned tasks to the planner first. The free check's own message told it to "give each free coder one task", which pulled the other way; it now mentions the planner (below). So "with and without the planner" could not be compared, and neither could one coder against two.

### Subagents in a hosted run

Asked in a room to start one subagent with Claude Code's Task (Agent) tool:

- A **workspace-access** agent (the roster's planner, coders and reviewer have workspace access) has no Agent tool: the runner passes `--tools` with its own list. It said so and listed its tools.
- A **full-access** agent started one with the Agent tool. The subagent ran `ls` in the run's working directory, inside the same outer sandbox, and returned the result; Claude Code logged it under `<session>/subagents/`. In a coder's task run that directory is the task's worktree.

So subagents work in hosted runs only at full access today. See [Teams: Subagents in a hosted run](../teams.md#subagents-in-a-hosted-run).

## Tuning

Made only where the run showed a problem; each has a test.

| Problem seen | Change | Where |
|---|---|---|
| The lead @mentioned each coder after assigning it and posted a summary @mentioning them all: 2–3 runs per coder per task. The lull/free check prompt told it to "@mention it in the task's thread asking it to claim", contradicting the roster's "update_task with assignee (that wakes it)". | The check prompt and the free check's message say to assign with `update_task` (which wakes the agent), not to @mention it as well, to post no summary, and to answer exactly `NO_REPLY` when all it did was assign. The free check's message also says to give an unplanned task to the planner when the team has one. | `internal/kolo/runner/prompt.go` (lull check section), `internal/system1/free.go` (`FreeBody`) |
| Same, and the lead thanked agents by @mention. | `PMInstructions` (now `LeadInstructions`): assignment wakes the agent, no extra @mention or summary, final answer `NO_REPLY` after assigning; name agents without `@` unless they must act now; reports and thanks from agents need `NO_REPLY`. | `internal/store/roster.go` |
| Coders ended runs with "@exp-pm …" reports, and a coder woken that way rebased a task under review and set `needs_build`, pulling it out of review. | `CoderInstructions`: after `needs_build` the task is out of the coder's hands until it comes back as `changes_requested` (no rebase, commits or status changes: the merge rebases itself), `NO_REPLY` when woken about it, no @mention reports. Also: a plain commit subject, since one coder wrote its own `#0006 Resolve: …` commit and the merge then added a second one with the same subject. | `internal/store/roster.go` |
| The reviewer approved a change that made `LastN(xs, -1)` panic, calling it a follow-up; it also @mentioned the coder after merges. | `ReviewerInstructions`: a change that breaks something the old code handled needs changes, not an approval with a follow-up; no @mentions about status; `NO_REPLY` when woken about a task not in review. | `internal/store/roster.go` |

Round 2 ran with the first three rows except the `NO_REPLY`-after-assigning rule and the commit-subject rule, which came from round 2 itself: the lead no longer @mentioned coders in the task threads, but its final answer was still a summary that @mentioned both coders (4 extra runs), so the rule to end with `NO_REPLY` was added after it. Coders woken that way now answered in a line without @mentioning anyone, so no chain followed. Runs fell from 30 to 12 and room-budget use from 30 to 12.

**Defaults left alone:** the budget (60m), stall window (15m), `max_continues` and the room budget (30). Trivial issues never came near the first three, and the room budget is better fixed at the source (chatter) than raised or bypassed. The roster's own runtimes (Sonnet lead, Opus coders and planner, Codex reviewer) were not run; haiku stood in for them, so the instruction changes are tuned against the weakest model the roster would see.

**Tests:** `TestRosterInstructionsAvoidChatter` (new, `internal/store`), `TestBuildPromptLullCheck` (`internal/kolo/runner`) and `TestFreeCoderWakesPM` (now `TestFreeCoderWakesLead`) (`internal/system1`) pin the new wording.

## Other observations

- **The `agent` key preset can't do the setup.** `kolo room set --repo` needs `rooms:manage` and `kolo team create` needs `teams:manage`; `docs/pipeline-setup.md` said the Agent preset was enough. Fixed in the doc.
- **The room budget holds a person's own key.** The owner's messages posted with their API key were held by the budget agents had used up; a person posting in the web is not. Worth a look if people drive experiments from `kolo post`.
- **Claude Code's telemetry** (`http-intake.logs.us5.datadoghq.com`) is refused by the runner's network allow list on every run; the runner logs it each time. Harmless, but noisy.
- **A full-access Claude run also has `SendMessage`, `CronCreate`, `Workflow` and `RemoteTrigger`** among its tools. The prompt forbids cross-session messages (0059); nothing else stops them at full access.

## Not done

- Runs with the roster's real models (Sonnet lead, Opus coders), one coder vs. two, and with vs. without the planner: kept to two rounds for spend, and the haiku lead never used the planner.
- A round 3 to confirm the two rules added after round 2 (`NO_REPLY` after assigning, plain commit subjects).
- Long tasks that would exercise `report_progress`, the budget and the stall window.
- Laya's run-end decisions (Laya was off).
