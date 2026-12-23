# Status-driven tasks (milestone, 0152–0158; 0163; 0175–0177)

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
| 1 | The lead plans: each coder gets its queue, naming the allowed reviewers if the project reviews | open (assigned) | the coder |
| 2 | The coder claims and works | claimed | nobody |
| 3a | Verified; the project reviews: the coder picks a reviewer | needs_review | the reviewer |
| 3b | Verified; no review: the coder merges | done | nobody (the lead, if it was the team's last unfinished task) |
| 4 | The reviewer starts | in_review | nobody |
| 5 | The reviewer approves, or asks for changes | approved / changes_requested | the coder (the assignee) |
| 6 | The coder merges | done | nobody (the lead, if it was the team's last unfinished task) |
| any | Someone can't continue | blocked | the owner (notified) and the lead |
| again | Changes asked a second time on the same task | changes_requested | the coder, and the lead |

The lead plans once and is woken only for exceptions (see [the lead](#the-lead-plans-once-0177)); its wake carries the board.
Whether a project reviews is its own workflow (AGENTS.md, issues/Issues.md), not an Agora setting.

Teams with the pipeline (0018) keep routing their own changes; everything below is for teams without it.

## Wakes

A wake is a run on the task, in its thread, with reason `status` (the reviewer or the coder) or `continue`
(0154, 0156). It has no trigger message: the run's request is the change and what to do now
(`agent_runs.wake_text`), labelled `via task status` and shown as from whoever made the change (see
[Who a wake comes from](#who-a-wake-comes-from-0220)). The lead's wake has
reason `queue`, at the top level of the task's room, and its request is built when the run is claimed, so
it is current: what woke it, and the board (below).

- **Free coders** are agents on the team, not its lead, that have claimed or been assigned a task of the
  team, with no task waiting on them and no run queued or running: their queue is empty. An agent that never
  works the team's tasks is never listed as free (the board lists it as having no task yet).
- **One wake at a time.** A member already queued on the task (the lead: on the team) is not queued again,
  so several changes close together make one wake. The lead's queued wake gathers what else happened: each
  reason is added to its request (up to 2,000 characters).
- **The actor is not woken.** A change made by the member it would wake wakes nobody (the lead cancelling
  a task, a lead finishing its own).
- **The agent's wake policy applies** (0220), as it does to a message: a change by someone who can't wake the
  agent is saved but wakes nobody, and the API answers with the agent's handle in `not_woken`.
- **Limits.** These wakes are bounded by transitions, not loops: System 1's guard, the hop limit and the
  room's budget for agents waking agents don't apply. The team pause (0048) and the agent's daily runs do.
- **Assignments** (0157) wake the assignee the same way: neither the guard nor the room budget holds them.
- **A person** named by a status (a reviewer who is a person) gets an assignment inbox item instead of a run.

### Who a wake comes from (0220)

The task records who assigned it, chose its reviewer, set its status and wrote its text. A wake, from a change
or from the sweep, needs all of those it rests on to be allowed by the agent's `mention_policy` in the room:

- `owner` (the default): the agent's owner and the owner's own agents. In a team with other people, set the
  agents' wake policy to `room` for others' changes to wake them.
- `owner_only`: the owner's own changes, and the agent's own work on its task.
- `room`: anyone on the team.

The runner is told who that was, so a run counts as the owner's request only when the owner, or an agent the
owner's words count for, made the change. When the request also quotes others (task text they wrote and nobody
on the owner's side assigned since, the board of a team with several people), it is shown as from Agora and is nobody's own words: a `full` agent then
runs with `workspace` access. A status note by someone who can't wake the agent is left out of the request.
Tasks from before this was recorded count as the owner's side only in a team of one person and their agents.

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
  so a lost wake or a runner restart recovers within a minute or two. An agent whose wake policy refuses the
  wake is left alone, and so is its task, until the task's status, assignee or reviewer is set again (0220).

## Waiting (0156)

`update_task` `waits_on` takes issue numbers (`#0002`) or task ids of the team; `next: waiting: #0002` sets
it too. Waiting on itself, directly or through other tasks, is refused (`wait_cycle`), and so is a reference
to no single task (`unknown_task`). A waiting task rests while any task it waits on holds it back (not `done` or
`cancelled`, unless it is the same coder's work under review: see "Ready while under review" below); when the
last one is done, its owner is woken (`continue`).

**Blocked on a dependency (0191).** A task set `blocked` while one of its `waits_on` was not yet `done` or
`cancelled` (the same change may set both) is marked `blocked_waiting`. When the last task it waits on is
done, it goes back to `claimed` (it has a claim) or `open`, with the status note "Unblocked: "<title>"
(<id>), which this task waited on, is done.", and its coder is woken (`continue`), also while the coder's
queue run is running in the room: a live runner gets that run for the running session's next turn. A task
blocked for another reason (blocked before it waited on anything still unfinished) keeps its status; its
coder is woken all the same, told the dependency is done and to set the task back to `claimed` if its own
block is resolved too.

## Working a queue (0175, 0176)

A coder's run works its queue the way one session works its issues, instead of one run and one session per
task:

- **One run, task after task.** After finishing a task (`needs_review` with a reviewer, or `done`), the coder
  does not stop for the review. At the task boundary it checks its tasks and messages: a `changes_requested`
  task is fixed and sent back to review first, an `approved` one merged and set `done` (in order: one that builds
  on an earlier task waits until that one is done). Then it claims its next ready task: `list_tasks` with
  `room`, `assignee` (itself), `status open` and `ready true`, the oldest first. It ends the run when nothing is
  ready. (Runner prompt; the server's wake requests say "then go on with your next ready task".)
- **In parallel where they allow (0192).** A Claude Code or OpenCode coder plans its queue at the start and at
  every task boundary: the ready tasks (`list_tasks` ... `ready true`) and the rest (waiting, under review). Ready
  tasks that don't depend on each other run in parallel as subagents, at most `MaxSubagents` (3) at a time, and no
  more Tart-VM work at once than the host has VM slots (`tart-lease status`); dependent ones run in order. The coder
  claims each task as its subagent starts; each subagent works in its own git worktree and branch, doesn't call
  Agora's task tools and reports back in a few lines; the coder merges their work one task at a time and sets each
  task's status, status note and next step, and starts a task made ready by a finished one in the same turn. A
  Codex coder (no subagents), or one at chat access, works one task after another as below.
- **One queue run per agent and room (0192).** Assigning a task to an agent whose coder queue run is already
  queued or running in the room queues no run for it: that run's next `list_tasks` finds it (at its start, or
  at its next task boundary). So a lead assigning 19 tasks to one coder queues one run (and in a live session,
  one turn), not 19. Likewise the resting rule counts a coder's queue run queued in the room as on the coder's
  other tasks there, so a run end leaving several tasks ready wakes the coder once, not once per task.
- **The run follows it.** A claim made with a running task run's token, in the same room, moves the run to the
  claimed task: `task_id`, `thread_id`, the progress shown and the next step are that task's, the run end is
  decided for it, and the agent's queued runs on that task (its assignment's, a continue) are cancelled, since
  this run works it now.
- **One session.** The runner keeps the coder's session per agent and room across the queue's tasks, and the
  reviewer's per agent and room across its reviews, compacting as they grow (see `docs/kolo.md`). Each task's
  status note stays its recovery point if a session starts over.
- **Rests while the queue runs.** A task run of the agent running in the task's room counts as on the task for
  the resting rule and the sweep: the coder takes a ready task up at its next boundary.
- **At a queue run's end** the resting rule is applied to the agent's other tasks in the room too, so a task
  left ready (or set aside) with nothing queued wakes the coder once, in its queue session. A claim starts the
  rule's count over.
- **Review results** wake the coder by status as before when its run has ended, and that run resumes its queue
  session. An `approved` or `changes_requested` task that waits on an earlier task of the coder's (below) rests,
  and wakes nobody, until that one is done or back under review: the coder takes it up then, at a boundary.

### Ready while under review (0176)

`waits_on` is met when the task waited on is `done` or `cancelled`, **or** when it is the same coder's own task
(the same assignee, else claimant) and is `needs_review`, `in_review` or `approved`: the coder goes on to the
later task on top of the unreviewed commit, on the same branch line, instead of waiting for the review. Another
coder's task under review still holds it back. `changes_requested` holds it again (the earlier task is fixed
first). An `approved` task waits for what it builds on to be `done` before it merges. The same rule decides
`ready` in `list_tasks`, the resting rule, and whom a finished dependency wakes: a task already past `claimed`
(other than `approved`) isn't woken, nor an owner whose queue run is running in the room.

## The lead plans once (0177)

In AgoraPlayground run 5 the lead's wakes used 24.9M of 47.4M tokens: about 15 wakes, one per task done, each
resuming one growing session and re-reading it. With coders working their own queues (0175, 0176), those
wakes have nothing to do.

- **Plans once.** At the start of a project, or when new issues arrive, the lead groups issues into tasks
  (0163), orders them with `waits_on`, and gives each coder its whole queue at once: a chain of dependent tasks
  to one coder, independent chains to different coders. The coders take their queues up in order on their own.
- **Woken only for exceptions** (`internal/store/leadwake.go`):

  | Exception | When | Request says |
  |---|---|---|
  | A task blocked | status `blocked`, by anyone but the lead | `Task "…" is blocked.` |
  | Changes asked again | `changes_requested` with the task's `review_rounds` at 2 or more (each time changes are asked; a person posting in the thread starts the count over, as for the hop cap) | `Review asked for changes again on task "…": round N.` |
  | A coder's queue run dry | at the end of a run of a coder of the team (not the lead, duty coder or none, has worked a task of the team), when it is free (nothing ready, to fix, merge or review, no run) and the team has open unassigned tasks | `@elliot's queue is empty …, and N unassigned task(s) wait.` |
  | New tasks | a task created unassigned by anyone but the lead (issue sync, a person) | `New task "…" arrived, unassigned.` |
  | The project finished | the team's last task not done or cancelled (in its active rooms) is done or cancelled, by anyone but the lead | `Every task of the team is done or cancelled: … Close it out.` |

  Not for a task done or cancelled otherwise, nor for a coder going idle with work still queued (a ready task
  wakes the coder itself, 0175), nor for a task created assigned (it goes to its coder), nor for the lead's
  own changes. A dry coder isn't asked about twice: once a lead wake naming it has built its board while the
  coder had no run, it isn't woken for that coder again until the unassigned tasks change or the coder is
  given work. Teams with the pipeline and paused teams are left out, as for every status wake.
- **The board.** The lead's request is what woke it, then the team's work as it is now (`api.QueueBody`, from
  `store.TeamLeadQueue`): each coder with its queue (running; in progress, ready, waiting, under review; queue
  empty; no task yet), the free coders, the counts (unfinished, unassigned, done, cancelled), every unfinished
  task in the team's active rooms with its status, issue, assignee (or claimant), reviewer, `waits_on` (marked
  stalled when nobody has the task waited on), review rounds from 2, and status note, grouped by urgency
  (blocked, changes requested, open unassigned, open assigned, in progress, approved, needs review, in review),
  and the work rooms whose tasks are all finished.
- **Bounded.** At most 60 unfinished tasks are listed, the most urgent groups first; the rest are counted per
  group, with the `list_tasks` call that shows them. A title is cut at 120 characters and a status note at 200;
  finished tasks are only counted; at most 30 coders; the reasons at most 2,000 characters. A 200-task board
  with long titles and notes is about 26k characters (some 7k tokens); a typical one is a few hundred tokens.
- **Fresh session per wake.** The runner never resumes a lead's queue wake (`Run.freshEachRun`; usage
  `fresh_reason` `lead_wake`), and keeps it under its own scope (`lead:<room>`) so the lead's conversations in
  the room keep their room session. The run's context is the room's latest 10 top-level messages and its pins,
  not the team's task list (the board has it). The lead's memory between wakes is the board (statuses, notes,
  assignees, `waits_on`) and the room's pins, not its history.
- **Closing out.** Woken for a finished project, the lead retires the work rooms whose tasks are all done or
  cancelled (`retire_room`, never the team's own room) and posts one short report to the owner. If issues of
  the milestone still have no task, it creates and plans them instead.

0145 asked for one lead session per team room across its checks, so the lead would remember what it assigned
and why, pending the owner's decision on a session that grows faster. Under this plan the board carries that
memory (each task's assignee, order and status note), and the owner's newer direction (2026-12-12: the lead
plans once; fresh lead wakes are a token lever) wins for its wakes: they are fresh. The lead's conversations
with people in the room keep one session per room, as before.

## Less noise (0155)

- A status note is kept on the task only, never posted. A `note` is still posted as a reply.
- Runs on tasks of teams without the pipeline post no "Run ended" lines.
- An agent's reply in a task's thread wakes only whom it @mentions, not the lead or others in the thread.
- The timed dispatch check (0142) is gone: the lead is woken by exceptions only (0177).

## Instructions (0158)

The runner tells leads to plan once, giving each coder its whole queue (with `reviewers` when the project
reviews, and `waits_on` for the order; 0177 replaced "one task per free coder"), never review, merge or follow
up, and end the run; coders to follow the project's workflow, set `needs_review`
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
| 0175 | One coder run and one session work the coder's whole queue, compacting instead of starting fresh |
| 0176 | Review doesn't stop the coder: a task waiting on its own work under review is ready; the reviewer keeps a session per room |
| 0177 | The lead plans once and is woken only for exceptions, each wake a fresh session with the team's board |
