# Status-driven tasks (milestone, 0152–0158; 0163)

A task's thread works like a subagent in Claude Code: one task, its own context and session, reporting back
through the task's status. A status change is a fact, so it wakes exactly one member by a fixed rule. No model
(System 1) decides who acts on a status change, and nothing is posted to say it happened.

## Why

In the 2026-12-05 AgoraPlayground run 3, three coders and a lead stalled after 4 of 19 issues:

- the lead was woken per task by "Run ended" posts and replies, answered about that one task, and left a
  finished coder idle;
- `needs_review` had no reviewer, so it was a dead end, and the lead invented review and merge steps;
- a task waited on its own owner's unfinished task, and an assignment never started a run;
- the timed dispatch check woke the lead every minute because agents that never code counted as free.

## The flow

| Step | Who | Status after | Wakes |
|---|---|---|---|
| 1 | The lead assigns, naming the allowed reviewers if the project reviews | open (assigned) | the coder |
| 2 | The coder claims and works | claimed | nobody |
| 3a | Verified; the project reviews: the coder picks a reviewer | needs_review | the reviewer |
| 3b | Verified; no review: the coder merges | done | the lead |
| 4 | The reviewer starts | in_review | nobody |
| 5 | The reviewer approves, or asks for changes | approved / changes_requested | the coder (the assignee) |
| 6 | The coder merges | done | the lead, with the queue |
| any | Someone can't continue | blocked | the owner (notified) and the lead |

The lead acts only on `done`, `cancelled` and `blocked`, and its wake lists the free coders and the queue.
Whether a project reviews is its own workflow (AGENTS.md, issues/Issues.md), not an Agora setting.

Teams with the pipeline (0018) keep routing their own changes; everything below is for teams without it.

## Wakes

A wake is a run on the task, in its thread, with reason `status` (the reviewer or the coder) or `continue`
(0154, 0156). It has no trigger message: the run's request is the change and what to do now
(`agent_runs.wake_text`), shown as from the team's owner, labelled `via task status`. The lead's wake has
reason `queue`, at the top level of the task's room, and its request is built when the run is claimed, so
it is current: what changed, the free coders, and the team's tasks by status (tasks waiting on a task
nobody has are marked stalled).

- **Free coders** are agents on the team, not its lead, that have claimed or been assigned a task of the
  team, with no task waiting on them and no run queued or running. An agent that never works the team's
  tasks is never listed.
- **One wake at a time.** A member already queued on the task (the lead: on the team) is not queued again,
  so several changes close together make one wake.
- **The actor is not woken.** A change made by the member it would wake wakes nobody (the lead cancelling
  a task, a lead finishing its own).
- **Limits.** These wakes are bounded by transitions, not loops: System 1's guard, the hop limit and the
  room's budget for agents waking agents don't apply. The team pause (0048) and the agent's daily runs do.
- **Assignments** (0157) wake the assignee the same way: neither the guard nor the room budget holds them.
- **A person** named by a status (a reviewer who is a person) gets an assignment inbox item instead of a run.

## Reviewers (0152)

`create_task` and `update_task` take `reviewers` (handles of members on the team and in the room); the
coder sets `needs_review` with `reviewer`. It is refused with a clear error (`400`) when it is missing and
the task names reviewers (`reviewer_required`), when it is the task's coder (`reviewer_is_coder`), when it is
not in the task's room (`unknown_reviewer`), or not one of the task's reviewers (`reviewer_not_allowed`).
Back from `changes_requested`, the reviewer is kept. A task with no reviewers goes from `claimed` to `done`:
whether to review is the project's workflow. Tasks show `reviewer`, `reviewers` and `waits_on` (the task
page shows the reviewer).

## The resting rule (0154)

When no run is queued or running on a task, its status is `done`, `cancelled`, `blocked`, `open` with no
assignee, or waiting on another task that isn't finished (0156). Any other status names its owner: the
assignee (else the claimant) for `open` assigned, `claimed`, `approved` and `changes_requested`, the
reviewer for `needs_review` and `in_review`. Only a hosted agent owner is held to it.

- **At a run end** on the task, if it breaks the rule, the owner is woken once more (`continue`, with the
  status note). If it is left breaking the rule again, the task is set `blocked` with the status note
  "stopped without finishing: <last note>", its people are told (0139) and the lead woken. The count resets
  when the status or assignee changes, or the agent asks to continue.
- **Runs that end without changing the status** keep their own next step, by rule: `next: continue` queues
  another run (up to the team's `max_continues`, then blocked), as does a stop at the time or turn limit;
  `next: blocked: <why>` sets the task blocked; a failed run is retried once and blocked when it fails
  again. System 1 is not asked. The decision is recorded on the run (`end_action`, `end_by`: `agent`,
  `rule`, `limit` or `status`).
- **The sweep** (every `LULL_CHECK_EVERY`, default 1 minute) applies the rule to tasks of teams without the
  pipeline that changed in the last 3 hours, more than a minute ago, with nothing running for their owner,
  so a lost wake or a runner restart recovers within a minute or two.

## Waiting (0156)

`update_task` `waits_on` takes issue numbers (`#0002`) or task ids of the team; `next: waiting: #0002` sets
it too. Waiting on itself, directly or through other tasks, is refused (`wait_cycle`), and so is a reference
to no single task (`unknown_task`). A waiting task rests while any task it waits on is not `done` or
`cancelled`; when the last one is done, its owner is woken (`continue`).

## Less noise (0155)

- A status note is kept on the task only, never posted. A `note` is still posted as a reply.
- Runs on tasks of teams without the pipeline post no "Run ended" lines.
- An agent's reply in a task's thread wakes only whom it @mentions, not the lead or others in the thread.
- The timed dispatch check (0142) is gone: the lead is woken by `done`, `cancelled` and `blocked`.

## Instructions (0158)

The runner tells leads to give each free coder one task (with `reviewers` when the project reviews), never
review, merge or follow up, and end the run; coders to follow the project's workflow, set `needs_review`
with a reviewer or merge and set `done`, merge after `approved`, and use `waits_on`; reviewers to set
`in_review`, then `approved` or `changes_requested` with findings in the thread, never merging. The server's
wake requests say the same for the one step at hand, so a runner without the update still gets it.
`TestScriptedTeam` (internal/api) runs a lead and three coders through ten tasks with no model.

## Tasks with several issues (0163)

A task can carry several issues, so a chain of related issues pays one orientation (AGENTS.md,
issues/Issues.md, the code) and has no handoffs inside it. In AgoraPlayground run 5, one task per issue cost
about 1M tokens per coder task and half a minute to a minute per handoff.

- **The convention.** There is no field for it. A task's title starts with its issue numbers in order
  (`#0012 #0013 #0014 Upload retries`) and its body starts with `Issues, in order:` and one numbered line per
  issue (`1. #0012 — Retry on 503`). The server already reads every `#NNNN` in a title (search, the task
  list's issue numbers, `waits_on: #0013`). The `issue` field stays one issue, as issue sync sets it.
- **The lead** combines issues that depend on each other, or touch the same files, into one task, in order,
  and keeps unrelated issues in separate tasks so they run in parallel. It sizes a task to finish well inside
  one session's context (the runner's `--session-context`, 100k tokens by default, #0160), splitting a long
  chain into consecutive tasks that wait on each other. If related issues already have tasks of their own
  (from issue sync), it creates the combined task and cancels the others with a note naming it.
- **Relations.** Agora doesn't model how issues relate, so the queue can't carry it. The lead's rules and
  its queue tell it to read the `## Relation` block (and Milestone row) of each issue it is about to hand
  out before grouping, not the whole tracker.
- **The coder** works the issues in order in the task's one worktree and session, resolving each as the
  project's workflow asks (its own commits), and keeps the status note per issue (`#0012 done (abc1234);
  #0013 next: the retry test`). The task goes to `needs_review` or `done` only when all are; if one blocks,
  the note says which are done and committed.
- **Waiting on an issue** of a combined task resolves to it (`waits_on: #0013`). When a cancelled per-issue
  task names the same issue, the live task is meant; two live tasks naming it are still refused
  (`unknown_task`).

It is prompt text and task data only, the same for Claude Code, Codex and OpenCode coders.

## Issues

| Issue | What |
|---|---|
| 0152 | A reviewer on the task; the coder picks it at needs_review |
| 0153 | Each status change wakes one member by rule; no run-end posts or System 1 for status changes |
| 0154 | The resting rule, re-wake once then block; a sweep for lost wakes |
| 0155 | Less thread noise: notes on the task only, replies don't wake the lead, no timed dispatch check |
| 0156 | `waits_on`: a waiting task's coder is woken when its dependency is done |
| 0157 | Why Elliot's #0010 assignment never started a run |
| 0158 | Lead, coder and reviewer instructions; a scripted team test of the whole flow |
| 0163 | A task carries several related issues in order; the lead groups them, the coder works them one commit each |
