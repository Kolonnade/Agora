# Status-driven tasks (milestone, 0152–0158)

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

## The resting rule (0154)

When no run is queued or running on a task, its status is `done`, `cancelled`, `blocked`, `open` with no
assignee, or waiting on another task that isn't finished (0156). Anything else is repaired at once: the owner
is woken once more, then the task is set `blocked` and the owner told.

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
