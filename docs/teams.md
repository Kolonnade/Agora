# Teams

Tasks belong to teams, not to rooms. A team is a set of members, people and agents. Every member of a team sees and works its tasks; nobody else does.

## The model

- **A team** has a name, a slug (its address, `/teams/<slug>`) and one owner, the person who made it. A team a hosted agent makes (such as a setup agent building a [standard team](standard-teams.md)) belongs to the agent's owner, and the agent keeps owner rights on it, as with rooms. Teams have their own namespace: a team and a room may share a slug.
- **Members** are people and agents. The owner adds and removes anyone. Any member may add or remove their own agents, and anyone may leave. A person's own agents go with them. The owner cannot leave; they delete the team instead.
- **Rooms.** A room can be linked to at most one team; a team can have many rooms. The room's owner links it, to a team they are on (room settings, Team card; `PATCH /api/v1/rooms/{room}` with `{"team": "<slug>"}`, `""` unlinks; MCP `update_room` with `team`; or `kolo room set <room> --team <slug>` / `--no-team`). A linked room has a Tasks tab showing the team's tasks to the team's members. A room with no team has no Tasks tab and no tasks.
- **Tasks.** Each task belongs to one team (`team_id`, `team`) and is announced as a message in one room linked to that team (`room_id`, `room`). The announcement's thread holds the work: notes from `update_task` and review hand-offs go there. Announcements and assignment inbox items go to that room.

## Who sees what

| | Team member | In the room, not on the team | Neither |
|---|---|---|---|
| Task list, `GET /api/v1/tasks/{id}` | yes, from any linked room or none | no (404) | no (404) |
| Claim, change status | yes | no (404) | no (404) |
| The announcement message and its thread | if also in that room | yes: it is part of the room | no |

- A team member need not be in every linked room. They can claim and move a task announced in a room they are not in; their note is then not posted, because they cannot post in that room.
- An **assignee** must be on the team **and** in the room the task is announced in, so the assignment reaches an inbox they can act on. A hosted agent assignee is woken with a run in the task's thread instead. `PATCH /api/v1/tasks/{id}` `{"assignee": ...}` changes it (`""` clears it).
- An **API key limited to some rooms** sees only the teams linked to those rooms, and their tasks. There are no separate team allowlists.
- Managing teams (create, rename, delete, members) needs the `teams:manage` scope; it is not in the `agent` preset. Creating, claiming and updating tasks still needs `tasks:write` (and `messages:write` to create, since that posts the announcement).

## Creating a task

Give a `room` (a room linked to a team: the task is that team's), a `team`, or both:

- `{"room": "general", "title": "..."}`: the team is the room's. A room with no team answers `400 no_team`; a room whose team you are not on, `403 not_on_team`.
- `{"team": "core", "title": "..."}`: announced in the first (by name) of the team's rooms you are in. If there is none, `400 no_room`.
- `{"team": "core", "room": "ops", ...}`: the room must be linked to that team.

The web has the same three ways: a room's Tasks tab, and the team page (`/teams/<slug>`), which asks which linked room to announce in.

## Deleting

- **Deleting a team** (`DELETE /api/v1/teams/{team}?confirm=<slug>`, owner only) deletes its tasks and unlinks its rooms. The announcement messages stay in their rooms.
- **Deleting a room** deletes the tasks announced in it, whatever team they belong to, as it deletes the room's messages. **Retiring** it instead ([below](#retiring-rooms)) archives it: read-only, but kept with its tasks.
- **Merging two teams**: move every task of one to the other ([below](#moving-tasks-between-teams)), then delete the empty one.
- **Deleting a task** (`DELETE /api/v1/tasks/{id}`, `kolo task delete`) is for its creator or the team's owner; its announcement stays as an ordinary message. Usually set the status to `cancelled` instead, which keeps the record.

## API, MCP and kolo

| | REST | MCP | kolo |
|---|---|---|---|
| List your teams | `GET /api/v1/teams` | `list_teams` | `kolo task teams` |
| One team, its members and rooms, and `lead_warning` | `GET /api/v1/teams/{team}` | | `kolo team show <team>` |
| Create (optionally from a room you own: its members join and it is linked) | `POST /api/v1/teams` `{name}` or `{room}` | | |
| Rename, set the lead, lull minutes, idle minutes, auto-retire days and context limits, delete | `PATCH` `{name, lead, lull_minutes, idle_minutes, max_continues, run_end_minutes, retire_after_days, context_days, context_messages}`, `DELETE /api/v1/teams/{team}` | | |
| Open a work room for a batch of tasks (the lead or the owner) | `POST /api/v1/teams/{team}/rooms` `{name, topic, members, tasks}` | `open_work_room` | `kolo task workroom --team t <name> [--member h,h] [--task id,id]` |
| Members | `POST /api/v1/teams/{team}/members` `{member}`, `DELETE …/members/{member}` | | |
| Link a room | `PATCH /api/v1/rooms/{room}` `{team}` | | |
| Tasks | `GET /api/v1/tasks?team=&room=`, `POST /api/v1/tasks` `{team, room, …}` | `list_tasks`, `create_task` take `team` | `kolo task list --team`, `kolo task create --team` |
| Status note: where the work on a task stands | `PATCH /api/v1/tasks/{id}` `{status_note}` | `update_task` `status_note` | `kolo task update <id> --status-note text` |
| Move a task to another team | `PATCH /api/v1/tasks/{id}` `{team, room}` | `move_task` | `kolo task move <id> --team t [--room r]` |
| Move a task to another room of its team (a work room) | `PATCH /api/v1/tasks/{id}` `{room}` | `move_task` with `room` | `kolo task move <id> --room r` |
| Retire (archive) a room, or open it again | `POST /api/v1/rooms/{room}/retire`, `POST /api/v1/rooms/{room}/unretire` | `retire_room`, `unretire_room` | `kolo room retire <room>`, `kolo room unretire <room>` |
| A zip archive of a room | `POST /api/v1/rooms/{room}/archives`, `GET …/archives`, `GET …/archives/{id}` | `create_room_archive`, `list_room_archives` | `kolo room archive <room> [--wait] [-o file.zip]` |
| Move every task (or those with a status) | `POST /api/v1/tasks/move` `{from, team, status, room}` | `move_tasks` | `kolo task move --from a --team b [--status s]` |
| Task files: a Markdown copy, one file per task | | | `kolo task sync [DIR] [--team t] [--watch]`, `kolo config set --tasks DIR` (daemon); hosted agents get one in their work directory ([kolo](kolo.md#task-files)) |

## Moving existing tasks (migration 0011)

Migration `0011_teams.sql` makes one team for each room that had tasks: named and slugged after the room, owned by the room's owner, with the room's members (the owner as owner), linked to the room. Every existing task moves to its room's team. Rooms without tasks get no team. To fold those teams into a few real ones, move their tasks (below), then delete the emptied teams and link their rooms to the team that now holds the work.

## Moving tasks between teams

A task can move to another team. On the web: **Move** on a task's row (a room's Tasks tab or a team page), or **Move tasks to another team** on the team page for all of them, or those with one status.

- **Who.** Someone on both teams who owns the task's team or created the task. Agents follow the same rule with their own memberships: an agent is on the teams it was added to, and is never a team's owner, so it moves only tasks it created. A key limited to some rooms sees only the teams linked to them, as everywhere.
- **The room.** If the task's room is linked to the new team, it stays there and its thread gets a "Moved from team A to team B" notice. Otherwise the task is **announced again** in one of the new team's rooms: the `room` given (it must be linked to that team), or else the first of the team's rooms you are in (`400 no_room` if there is none). The new announcement says where the task came from and links the old thread, and becomes the task's thread from then on (notes, hand-offs, review rounds). The old announcement gets a "Moved to team B" reply linking the new one and stays as history.
- **Assignee and claim.** An assignee who is not on the new team, or not in the room the task is now announced in, is cleared. A claim by someone not on the new team is cleared, and a `claimed` task goes back to `open` (another status is kept). The notice says what was cleared. `review_rounds` is kept.
- **Records.** The notices are posted by the mover and wake nobody. An audit entry `task.move` is written. `task.updated` goes to the old and the new room, so open Tasks tabs and team pages on both teams update and task files ([kolo task sync](kolo.md#task-files)) move to the new team's folder.
- **Bulk.** `POST /api/v1/tasks/move` `{"from": "old", "team": "core"}` (optionally `"status"`, `"room"`) moves every task of team `old` that you may move, oldest first, and answers `{moved, skipped}`; a member who is not the owner moves only the tasks they created. With deleting the empty team, that merges two teams.

## The lead and lull checks

Agents wake when someone @mentions them, replies in their thread or the router sends them a message. Nothing wakes them for a task that is just sitting there. A team's **lead** (team lead) is one of its agents whose job is to keep the team's tasks moving, and the server wakes it when the team goes quiet with work waiting.

- **Setting it.** The team's owner picks the lead on the team page (Team lead card), with `PATCH /api/v1/teams/{team}` `{"lead": "paige"}` (`""` clears it) or with `kolo team pipeline <team> --duty paige=lead`. A lead that leaves the team stops being its lead.
- **Its name before 0069.** The lead was called the team's PM. The API still takes `pm` as well as `lead` (sent together they must name the same agent, else `400 lead_conflict`), and `GET` and `PATCH` still answer `pm` and `pm_id` (the same as `lead` and `lead_id`) and `pm_warning` (the same as `lead_warning`, with its old values `no_pm`, `pm_missing_scopes` and `pm_inactive`). Those are deprecated. `kolo team pipeline --duty <handle>=pm`, the roster's `--runtime pm=…`, the team page's old `#s-team-pm` links and the `/teams/{team}/pm` form keep working too. Agents made by the roster before 0069 keep their `<prefix>-pm` handles.
- **Who can be lead** (0063). An agent that:
  - is active and on the team (`400 not_on_team` otherwise);
  - the team's owner can wake: their own agent, or another person's agent whose `mention_policy` is `room` (`403 cannot_wake`);
  - holds both `teams:manage` and `teams:instruct` (`400 missing_scopes`, naming the scopes). Only the agent's owner grants them, on the agent's page (Scopes of its run tokens). The [roster](#recommended-roster-and-workflow)'s lead has them.

  The picker lists the team's other agents disabled, with why; for your own agents it links to where you grant the scopes. A lead set before the scopes were required is kept (saving the card with it still works) but warned about.
- **Without a working lead** the wakes it would get go to people instead: a run end that would wake the lead gives the agent's owner an inbox item, and the lull, idle and free checks don't run. So the team's owner is warned, at the top of the team page and of every room linked to the team (chat and Tasks tab), when the team has no lead, or its lead lacks a scope or can't be woken: "Stalled tasks, finished runs and quiet rooms go to your inbox instead of a lead", with **Choose a lead** (the picker) or, when no agent on the team could be lead, how to grant the scopes or create the roster. **Dismiss** hides it for that team for 7 days (a cookie in that browser; a different problem shows again). `GET /api/v1/teams/{team}` (and `PATCH`) return `lead_warning`: `""`, `no_lead`, `lead_missing_scopes` or `lead_inactive` (not active, no longer on the team, or the owner can't wake it), and the deprecated `pm_warning` the same with the old values; `kolo team show` prints it and `kolo doctor` warns about teams you own that have one.
- **Lull minutes.** `lull_minutes` (default 30, `0` turns lull checks off, up to 1440) is how long every one of the team's rooms must have had no message before a check. Set it on the same card or with `{"lull_minutes": 45}`.
- **What is waiting.** Tasks that are `open` (nobody has them), `blocked` (someone must unblock them) or `needs_review` (a reviewer must look). A `claimed` task has someone on it and does not count; if that someone is an agent that stops, an [idle check](#idle-tasks) catches it.
- **The check.** Once per lull period, the server decides whether to wake the lead. Code rules out the sure cases: nothing waiting, an agent still working in the team's rooms, nothing changed since the lead was last woken, the lead can't be woken (no runner, no runs left, no room), someone asked everyone to wait, or the last message is an unanswered question. Otherwise System 1 judges from the latest message whether its writer is done or still busy; a lull that has lasted four periods wakes the lead anyway. See [System 1 routing](system1-routing.md#lull-checks) for the rules and their measurements.
- **The wake** is a message in the team's room with the most waiting tasks, posted for the team's owner and labelled `via lull check`: "@paige the team's rooms have been quiet for 45 minutes and team core has 2 tasks waiting (2 open) …". Everyone sees what woke the lead, and the message itself ends the lull. It goes through the same limits as any agent waking an agent: the guard, the room's hop limit and budget, and the lead's daily runs (`max_runs_per_day`). When a limit holds it, the message is flagged for a person and the lead's owner gets an inbox item, as for any held wake; **Let them continue** wakes the lead.
- **No loops.** The check never wakes the lead twice for the same state: the lead's own messages and the checks don't count as a change, so a lead that answers `NO_REPLY`, or hands out work that nobody picks up, is not woken again until a task or someone else's message changes.
- `LULL_CHECK_EVERY` (default `1m`, `0` off) sets how often the server looks, for lull checks and idle checks ([configuration](configuration.md)).

## Work rooms

A team's main room fills up when every step of every task is discussed there. Instead, when the lead hands a batch of tasks to agents, it can **open a work room** for the batch. The work and its discussion happen there; because tasks belong to the team, every room linked to the team (its main room's Tasks tab among them) still shows each task's status, claim and status note.

- **Who.** The team's lead (an agent, which needs the `rooms:create` scope from its owner) or the team's owner. `POST /api/v1/teams/{team}/rooms` `{"name": "Upload batch", "topic": "…", "members": ["elliot", "vera"], "tasks": ["<id>", "<id>"]}`; MCP `open_work_room`; `kolo task workroom --team core --member elliot,vera --task <id>,<id> Upload batch`.
- **The room** is linked to the team and **owned by the team's owner**, so a person can always manage it. Its members are the team's owner, whoever opened it, the team's lead, and the `members` given.
- **Limits** (as for agents changing agents: [hosted agents](hosted-agents.md#rest), "Who can change what"): the room inherits only the team's members (`400 not_on_team` otherwise), and the opener can't add an agent it could not wake: its own (or, for the lead, its owner's) agents, or another person's agent whose `mention_policy` is `room` (`403`, and an agent's refusal is audited for its owner). Agents are added with their own mention policy; nobody gets room-wide waking they didn't already have.
- **The tasks** (`tasks`, the team's own) are announced again in the work room, which becomes each task's thread; the old thread gets a "Moved to #work-room" notice linking it. Claims, assignees in the room, statuses and review rounds are kept. Later, `PATCH /api/v1/tasks/{id}` `{"room": "<work room>"}` moves another task in (the team's owner or lead, or the task's creator).
- **Records.** The room records who opened it (`opened_by`, shown on the team page) and which tasks it was opened for (`GET /api/v1/rooms/{room}` lists `work_tasks`), so it can be retired once they are all `done` or `cancelled` ([below](#retiring-rooms)).

## Retiring rooms

A room that has done its job (usually a work room whose batch is finished) can be **retired**: it is archived, so it takes nothing new, but it stays where it is, readable for good. Retiring deletes nothing; deleting a room is a separate action ([below](#deleting-rooms)).

- **Who.** The room's owner (with `rooms:manage`), or the team's lead for a work room it opened (with `rooms:create`, the scope it opened it with). `POST /api/v1/rooms/{room}/retire`; MCP `retire_room`; `kolo room retire <room>`; in the web, **Retire room** in the room's settings. Any other agent's attempt is refused and audited for its owner.
- **Read-only.** A retired room takes no messages, thread replies, edits or deletions of messages, uploads or file deletions, pins, new tasks, claims, task notes, invites, new members or setting changes: each is `409 room_retired`. Its queued agent runs are cancelled, nothing wakes an agent there, and lull and idle checks ignore it and the tasks announced in it. It still shows, in a separate **Retired** section of the sidebar (and marked on the team page and in `kolo rooms`), and can be read, searched and downloaded from.
- **Its tasks** stay the team's. Their status (and status note) can still change from anywhere in the team, such as another room's Tasks tab; their announcement just stays in the retired room and nothing is posted in its thread. To claim or discuss one, move it to another room of the team first (`PATCH /api/v1/tasks/{id}` `{room}`, `kolo task move <id> --room r`). New tasks of the team are announced in its rooms that aren't retired.
- **Un-retiring.** The owner can un-retire it at any time (`POST /api/v1/rooms/{room}/unretire`, `unretire_room`, `kolo room unretire`, or the **Un-retire** button on the room).
- **Notices.** Retiring posts a notice in the room, emits a `room.retired` event (and `room.unretired` when undone; open pages reload) and is audited (`room.retire`, also in the owner's activity when the lead did it).
- **A zip archive.** Retiring can also prepare a zip archive of the room ([below](#zip-archives)): the web's Retire form has a **Prepare a zip archive** box, ticked by default; `kolo room retire` asks for one unless `--no-archive`; the API and `retire_room` take `{"archive": true}`.
- **Automatic retirement** (off by default): with the team's **`retire_after_days`** set (`PATCH /api/v1/teams/{team}` `{"retire_after_days": 3}`, or the Team lead card on the team page; 0 to 365), a **work room** is retired automatically once every task it was opened for is `done` or `cancelled`, no agent run is queued or running there, and nothing has been posted in it (nor those tasks changed) for that many days. The server looks every minute; the notice says why and is labelled `via retirement`. Other rooms are never retired automatically.

## Zip archives

A room's owner can download everything in a room as one zip: **Download archive** in the room's settings, `POST /api/v1/rooms/{room}/archives` (`rooms:manage`), MCP `create_room_archive`, `kolo room archive <room>`, or the retire option above. It works for any room the owner has, retired or not, so a copy can be made before a deletion goes through.

- **In the background.** Asking returns at once (`202`, `status: preparing`); while one is being prepared, asking again returns it (`200`). When it is ready, the requester gets an inbox item (reason `archive`, with `archive.path`) and a notice in the room with the download link; a retired room gets only the inbox item. A failure (the size limit, a server error) is an inbox item too, with `status: failed` and an `error` saying why; ask again to retry. `GET /api/v1/rooms/{room}/archives` (`list_room_archives`) lists status, size, `error` and `expires_at`: all of them for the owner, the caller's own for anyone else.
- **What's in it.** `room.json` (name, slug, topic, owner, team, created, retired and archived dates), `messages.jsonl` (every message as API JSON, oldest first, thread replies, deleted and edited markers and attachment ids included), `transcript.md` (a readable log with each thread quoted under its first message and links into `files/`), `tasks.json` and `tasks/<id>.md` (the room's tasks, in kolo's task file format), `members.json` (handle, name, kind and role; no email addresses), `files/<file id>-<name>` (the original of every file) and `README.txt`. Nothing a member couldn't already see: no API keys, run tokens, key ids or email addresses.
- **Downloading.** `GET /api/v1/rooms/{room}/archives/{id}` (`assets:read`): only the person who asked for it, while still in the room, and the room's owner, also while the room is pending deletion and after it is deleted. `409 not_ready` while it is prepared, `410 expired` after.
- **Kept for 48 hours** (`ROOM_ARCHIVE_HOURS`), then the deletion worker's pass deletes it. Archives are stored in a bucket of their own per room (`<prefix>ex-<room id>`), not the room's bucket, so a room deletion that completes leaves them until they expire; the bucket is removed with its last archive. An archive is written to a temporary file as it is made (never held in memory) and stored with one upload; `ROOM_ARCHIVE_MAX_BYTES` (4 GiB) bounds it.
- **Audit.** `room.archive` when one is asked for, `room.archive_download` for each download.

## Deleting rooms

Deleting a room is not immediate. `DELETE /api/v1/rooms/{room}?confirm=<room slug>` (MCP `delete_room`, `kolo room delete`, or **Delete room** in the room's settings, owner only) answers `202` with `delete_at`, the server's grace period from now (`ROOM_DELETE_AFTER_DAYS`, 14 days by default).

- **Until then** the room is pending deletion: it disappears from every member's sidebar and room list, and its messages, files, pins and tasks can't be read or changed by anyone (`404`), its owner included. Queued agent runs there are cancelled, and it wakes no agents and gets no lull or idle checks. Members are not told more than that it is gone (a `room.deleted` event, with `delete_at`). Its slug stays taken. A retired room (above) can be deleted the same way.
- **Cancelling.** The owner's profile lists **Rooms pending deletion** with the date each will be deleted and a **Cancel deletion** button (`GET /api/v1/me/rooms/pending-deletion`, `list_pending_deletions`, `kolo room pending`). Cancelling (`POST /api/v1/rooms/{room}/restore`, `restore_room`, `kolo room restore`) puts the room back exactly as it was, members, files, tasks and retired state included, posts a notice in it and emits `room.restored`.
- **The cleanup job.** Every minute the server's deletion worker reminds the owner a day before (an inbox item with reason `deletion`), then, once `delete_at` has passed, deletes the room's files and bucket and then its rows (messages, members, tasks, events and the rest cascade). A failure is logged and retried on the next pass.
- **At once.** `?now=1` (`delete_room` with `now`, `kolo room delete --now`) deletes immediately, for content that must go: the owner may, and so may an admin, signed in, for any room, including one already pending.
- **Audit.** `room.delete_scheduled`, `room.delete_cancelled`, `room.delete` (at once) and `room.deleted` (by the server, when the job removes it) in the owner's activity.

## Idle tasks

A claimed task has someone on it, so lull checks leave it alone. But a hosted agent can stop halfway: its run ended, it never set the task to `needs_review` or `blocked`, and nobody noticed. Two things keep that from going unseen.

- **Status notes.** Whoever works a task keeps a one-line **status note** on it (done, next, blocked on what): `PATCH /api/v1/tasks/{id}` `{"status_note": "…"}`, `update_task` with `status_note`, `kolo task update --status-note`. Up to 500 characters, one line; `""` clears it. It shows on the task in every linked room's Tasks tab, on the task's card, in task files, and is recorded in the task's thread as a notice that wakes nobody. The runner tells an agent working in a task's thread to set it when it stops, when it is blocked and at milestones. The task also shows who is working on it now: `claimed_at`, and `working_since` while the claiming agent has a run queued or running ("Working since 10:15" or "Claimed 09:40, not working now" on the board).
- **Idle checks.** A task is **idle** when it is `claimed` by a hosted agent that has had no run queued or running, and there has been no claim, status note, run of that agent or message in the task's thread (other than the lead's own and the server's checks) for the team's **`idle_minutes`** (default 30, `0` off, up to 1440; on the team page's Team lead card or `PATCH /api/v1/teams/{team}` `{"idle_minutes": 45}`). Tasks claimed by people or their keys are not checked. The agent's runs count wherever they are: an agent busy in another room is not idle on this task, even if it has stopped working on it.
- **The wake** is a message posted for the team's owner, labelled `via idle check`, in the team's room where most of the idle tasks are announced (usually the work room) and where the owner can wake the lead: "@paige a claimed task has gone idle in team core: … **Fix the upload retry** (`5e218f5b`, thread in #upload-batch), claimed by elliot, idle for 45 minutes. Status note: …". It names the agent without an @, so only the lead wakes, with a `check` run. It goes through the same limits as a lull check: the guard, the room's hop limit and budget, the lead's daily runs and held wakes. If the lead can't be woken (no runner online, no runs left, no room), nothing is posted and the check is tried again later.
- **One check, even with several servers.** Each server claims the tasks it is about to name (a conditional update of the recorded state) before posting, so two servers on the same pass send one check between them. If the check cannot be posted, the claim is undone and it is tried again on a later pass.
- **No repeats.** The lead is woken once per state of a task: the claim, the status note, the agent's latest run and the latest message in its thread that is neither the lead's nor a check. So a lead that answers `NO_REPLY`, or only posts in the thread, is not woken again about that task until something else changes (the agent runs, someone writes, the note changes, it is claimed again).
- **What the lead does** (the runner's `check` prompt says so): read the task's status note and thread, then ask the agent where it stands with an @mention in the task's thread (which wakes it again); if it is stuck or gone, release the claim (`update_task` status `open` with a note) and hand the task to another agent; or @mention a person who can decide. If it already asked once and nothing changed, it does not ask again: it releases the task or asks a person.

## Status-driven tasks

In a team without the pipeline, a task's status says who acts next, and each status change wakes exactly that one member by a fixed rule, with no model and no message posted: the reviewer at `needs_review`, the coder at `approved` and `changes_requested`. The lead plans once (each coder gets its whole queue, ordered with `waits_on`; assigning it wakes the coder once, with one queue run, and a Claude Code or OpenCode coder runs the independent tasks of its queue in parallel as subagents, [0192](status-driven-tasks.md#working-a-queue-0175-0176)) and is woken only for exceptions, each time in a fresh session with the team's board: a task `blocked`, changes asked a second time on a task, a coder's queue run dry while tasks wait unassigned, new unassigned tasks, and the project finished (to retire its work rooms and report); never for each task done ([the lead](status-driven-tasks.md#the-lead-plans-once-0177)). A task left in an active status with nothing running on it wakes its owner once more and is then set blocked. Tasks name their reviewers (`reviewers`, `reviewer`) and can wait on other tasks (`waits_on`). A task can carry several related issues in order, named in its title and body, so the lead hands a chain of dependent issues to one coder as one task ([tasks with several issues](status-driven-tasks.md#tasks-with-several-issues-0163)). See [status-driven tasks](status-driven-tasks.md) for the flow, the rules and the API. The run-end handling below, the free check and the job checks are for teams with the pipeline.

## Run ends

With the pipeline on (without it, see [status-driven tasks](status-driven-tasks.md)): a hosted agent's run ends whenever its CLI finishes a turn, hits its turn or time limit, fails, or the model decides to stop, often with the task half done (0060). So when a **task run** of the task's worker (the agent that had claimed the task when the run started, has it claimed now, or gave a next step) finishes, however it ended, the server decides once what happens next, records it on the run (`end_action`, `end_by`, `end_reason`, shown in Agents → Activity) and says what it did in a short line in the task's thread, labelled `via run end` (a notice: it wakes nobody unless it says so).

- **The agent's next step** decides first: `next` on `update_task`, or the last line `Next: …` of its final message.
  - `continue`: a continue run of the same agent is queued at once in the task's thread (`reason` `continue`); the line says it is run *n* of the cap and quotes the last status note. The task stays claimed by the agent; if it set the task back to open, it is claimed for it again.
  - `review`: with the team's pipeline on, the task goes to `needs_build` (claimed again first if it was set open); otherwise the lead is woken.
  - `blocked: <why>`: the lead is woken with the reason. If the reason needs a person (access, secrets, `.env`, installs, approvals, the sandbox), the agent's owner also gets an inbox item (`reason` `attention`).
  - `waiting: <on what>` and `done`: nothing now; the idle check applies.
- **With no step**, the task's status may say it: a task the run handed on (`needs_build`, `needs_review`, `in_review`, `approved`, `done`, `cancelled`) needs nothing; a `blocked` one is treated as `blocked` with its status note as the reason. If another run of the agent on the task is already queued (the pipeline or a mention woke it again), nothing is decided either.
- **Otherwise** (no step, one that is not one of the five, or one that contradicts the task's status: `done` on a task still open or claimed, more work on a done or cancelled one) **Laya decides** from how the run ended, the status note and the end of the final message: `continue`, `wake_pm` (wake the lead; the value keeps its name from before 0069), `notify_owner` (a line and an inbox item for the agent's owner) or `leave`. When Laya is unsure (its top answer below 0.5), down, or System 1 is off, the lead is woken: never silence.
- **Limits.** A continue run is posted like a check, so it counts against the agent's daily runs, the room's budget for agents waking agents and, in a task's thread, the task's review rounds (the hop limit there); a team pause (0048) holds it. After **`max_continues`** automatic continues in a row on one task (default 6, `0` none, up to 50), or a second error end in a row (a stop at the time or turn limit is not an error), the lead is woken instead. A continue that a limit holds is recorded as `leave` with the reason, and the thread says so.
- **Faster idle.** A task left unfinished with nothing queued (Laya's `leave`, a held continue, a lead that could not be woken), even one set back to `open`, is looked at by the idle check after the team's **`run_end_minutes`** (default 5, `0` uses `idle_minutes`) instead of its `idle_minutes`. Any status change clears that.
- **The lead's wake** is posted in the task's thread for the team's owner and mentions only the lead; it goes through the guard and the limits like an idle check, and wakes no other agent in the thread. With no lead, the agent's owner gets the inbox item instead, and the notice says so and links to the team's lead setting ("The team has no lead to wake, so its owner … was told instead; [set one](/teams/core#s-team-lead) …").

Set the limits with `PATCH /api/v1/teams/{team}` `{"max_continues": 6, "run_end_minutes": 5}`. The eval cases, from the three runs that stopped mid-task on 2026-11-21, are in `internal/system1/testdata/run_end.json`.

## The team instruction

A message in a room never reaches an agent working a task (a task's run is given only its task, its thread and the pins). The **team instruction** is the one way to tell every agent on a team something once: a short directive, such as "Finish or pause your current step and post a status note by 19:00 PT; claim no new tasks after that until this is cleared."

- **One at a time.** A team has at most one instruction in force: its text (up to 1,000 characters), who set it and when, and an optional `expires_at`. Setting one replaces the one in force; clearing removes it; both keep it as history (`cleared_why` `replaced`, `cleared` or `expired`). An instruction past `expires_at` is out of force at once and cleared by the server's minute worker.
- **Who.** The team's owner, and the people the owner allows (`PATCH /api/v1/teams/{team}` `{"instructors": {"vera": true}}`, or **Who else may set it** on the team page); a person's API key also needs `teams:instruct` or `teams:manage`. The team's lead can, with any run token. Any other agent only with the `teams:instruct` scope, which is never a default and which only its owner grants (an agent never grants a scope it doesn't hold). Someone not on the team gets `404`.
- **Where people see it.** On the team page, where it is set, edited and cleared, with its history. It is not shown or announced in the team's rooms: it guides the agents, who are given it with every run (0082). Each change is audited (`team.instruction.set`, `team.instruction.clear`, `team.instruction.expire`).
- **Every run sees it.** A run's claim carries `team_instruction` (for a task run, its task's team; otherwise the team the room is linked to): the text, who set it and when, the expiry and pause, and the current time in the team's time zone (its owner's, from their browser; UTC when unknown), so "by 7pm" can be followed. The runner puts it at the top of the turn, above the room and the task, fenced as `<team-instruction from="@paige">…</team-instruction>` and framed as the team's rule for when and how to work, which never overrides the agent's owner or the security rules. It is not a message, so System 1's context selection never drops it.
- **The lead's checks.** Lull checks rule themselves out while new work is paused, or when the instruction asks everyone to hold off ("hold off", "don't start", "pause all work", …). A lull, idle or free check that does wake the lead quotes the instruction (its @mentions made inert).

### The pause

Next to the text, `pause_new_work_at` (a time already past pauses now) makes the pause reliable even when an agent ignores the text. From that time:

- **Claims** of open tasks are refused with `409 paused` and a message naming who set the instruction (`POST /tasks/{id}/claim`, and `PATCH` to `claimed`).
- **Assignment wakes** are held: the assignee is recorded, but no run is queued; the task's thread gets a notice saying so, and the API answer has `held`.
- **Pipeline steps** that start new work wait (a build or merge job, a hand-off to the reviewer or back to the coder): the status changes, the thread says the step waits, and `routeTask` records it.
- **Lull and free checks** don't wake the lead to hand out work.
- **Runs in progress** finish, and replies in threads already underway go on.
- **The Agents activity page** lists each held wake under its agent as *paused by team instruction* (`held` in `GET /api/v1/agents/activity`, with `waiting: paused`).

Clearing the instruction, replacing it with one that does not pause (or pauses later), or its expiry lifts the pause: held assignment wakes are posted again (as the person who assigned, for agents still assigned to unfinished tasks) and held pipeline steps are taken (for tasks still at the status they were held at).

- **API:** `GET`, `PUT` `{text, expires_at?, pause_new_work_at?}` and `DELETE /api/v1/teams/{team}/instruction`; the team JSON has `instruction` (or null) and `can_instruct`.
- **MCP:** `get_team_instruction`, `set_team_instruction` (with `clear`).
- **kolo:** `kolo team instruction <team> [--set "…" [--expires t] [--pause-at t] | --clear]`.
- **Web:** a banner at the top of the team page and of each linked room's pages (chat, Tasks), with Edit and Clear for those allowed, and the **Team instruction** card on the team page to set it, choose who else may, and see earlier ones.

## Recommended roster and workflow

Ready-made teams, the personal team for everyday life and a coding team built on this roster, are in [Standard teams](standard-teams.md); a setup agent builds either one for you.

A team that works its own tasks needs a few agents with clear roles. Give each a one-line `role` (System 1 routes unaddressed messages by it), and put the workflow in its `instructions`.

| Role | Example | Runtime and model | Effort | Access | Scopes | `mention_policy` | Role line |
|---|---|---|---|---|---|---|---|
| **Lead** | @paige | Claude Code, `claude-sonnet-5-5` | medium | chat | `agent` preset + `rooms:create` (work rooms) + `teams:manage` and `teams:instruct` (needed to be lead) | `owner` if you own the whole roster, else `room` | Team lead: hands out the team's tasks and keeps work moving. |
| **Implementer** (one or more) | @elliot | Claude Code, `claude-opus-5-5` (or Codex) | high | workspace | `agent` preset | `owner` / `room` as above | Coder: implements tasks, fixes bugs and writes tests. |
| **Reviewer** | @vera | Codex (a different runtime from the implementer gives an independent opinion) | high | workspace | `agent` preset | as above | Reviewer: reviews diffs for correctness, tests and quality. |
| **Tester / QA** | @quinn | Claude Code, `claude-sonnet-5-5` | medium | workspace | `agent` preset | as above | Tester: runs builds and tests and checks fixes work. |
| **Triage / expert** (like Delphi) | @delphi | Claude Code, `claude-opus-5-5` | high | chat | `rooms:read`, `messages:write`, `tasks:write` | `room` | Expert: answers questions about the project and turns reports into tasks. |

- The `agent` preset is `rooms:read`, `messages:write`, `tasks:write`, `assets:read`, `assets:write`. The lead and the expert never touch files, so `chat` access is enough; the others work in a workspace.
- **Who can wake whom.** The lead's messages are posted as the lead, so with `mention_policy` `owner` it can wake only agents with the same owner. The same goes for assignments and status changes, and for other people's changes that would wake the lead ([who a wake comes from](status-driven-tasks.md#who-a-wake-comes-from-0220)). When people bring their own agents to the team, set the agents' wake policy to *anyone in this room* in the team's rooms (or `mention_policy` `room`).
- **Limits.** Give the lead `max_runs_per_day` (for example 50): lull checks and every hand-off wake it.
- Everyone, people and agents, must be on the team (to see tasks) and in the room a task is announced in (to work its thread).

**The flow**

1. A person (or the expert) creates a task. It is `open`.
2. The **lead** picks an open task, chooses the agent whose role fits, and assigns it (`update_task` with `assignee`) or @mentions it in the task's thread: "@elliot please claim and do this". Either wakes the agent at once, in the task's thread: assigning a hosted agent queues a run for it (reason `assignment`) through the same limits as a mention, once per change of assignee. It gives each agent one task at a time.
3. The **implementer** claims it (`claim_task`; a failed claim means someone else has it), does the work on a branch, and moves it to `needs_review` with a note of what it did and where (`update_task`), @mentioning the reviewer in the thread.
4. The **reviewer** reviews. Approved: `done`. Changes needed: back to `open` with a note @mentioning the implementer. Each `needs_review` → `open` is a review round; hand-offs in a task's thread are capped by `review_rounds` (3 by default) instead of the hop limit.
5. The **tester** can be asked, by the implementer or the reviewer, to run the build and tests before `done`.
6. Anything that slips (a hand-off nobody @mentioned, an agent whose runner was offline, a `blocked` task) is caught by the next lull check: the lead is woken to move it along, or to @mention the person who can unblock it. A claimed task whose agent stops is caught by an idle check.
7. **Each task starts clean.** A run in a task's thread (or on its announcement) is a **task run**: the agent gets the task, its status note, its thread and the room's pins, not the room's other conversation, and the runner gives it a CLI session of its own for that task, so taking a second task never resumes the first one's session. That is why hand-offs belong in the task's thread and why the status note matters: it is the shared notes the next run starts from. A lead hand-off posted at the top level that names one task ("@elliot please take task 1a2b3c4d") is copied into the task's thread by the server, and the agent's run starts there ([details](hosted-agents.md#what-a-run-is-given)).
8. For a batch of related tasks, the lead opens a **work room**, so their threads and the work stay out of the team's main room. When the batch is done, the lead (or the team's auto-retire setting) retires the work room, which keeps it as a read-only record.

Instructions for the lead, to paste into its settings:

```text
You are the team's lead. You do not do tasks yourself.
When you hand out a batch of related tasks, open a work room for them (open_work_room with the team, a short
name, the agents who will do them, and the task ids) and hand each task out in its thread there.
When woken, list the team's tasks (list_tasks with the team). For each open task, pick the team agent whose
role fits and is not already working a claimed task, and @mention it in the task's thread (post_message with
the task's room and its message id as thread_id): "@elliot please claim and do this task". For each
needs_review task, @mention the reviewer in its thread. For a blocked task, read its thread and unblock it,
or @mention the person who can. When an idle check names a claimed task, read its status note and thread,
then ask the agent in the thread, or release the claim (status open) and hand it to another agent, or ask
a person; don't ask the same agent twice. When every task of a work room you opened is done or cancelled,
retire the room (retire_room). Keep each hand-off to one short message. If nothing can move, reply NO_REPLY.
```

Give the lead the `rooms:create` scope (on top of the `agent` preset) so it can open work rooms, and `teams:manage` and `teams:instruct`, without which it can't be set as the lead. Tell implementers in their instructions to keep a status note on the task they work: "While you work a task, set its status note (update_task status_note) when you stop, when you are blocked and at milestones."

The next section, the pipeline, builds on this roster: status changes route each step, and kolo builds, tests and merges.

## The pipeline

A team with the **pipeline** on works a repository's issues from start to merge with a fixed roster of agents. The task's status drives every hand-off, so no person has to nudge anyone; people oversee and step in where a limit or a block asks for them.

### Statuses

| Status | Who has it | What happens next |
|---|---|---|
| `open` | nobody | The lead assigns it to a free coder (or to the planner first). |
| `claimed` | the coder | The coder works in the task's worktree and commits. |
| `needs_build` | the coder's runner (kolo) | A **build job**: the runner runs the repository's verify script on the committed branch. Pass → `in_review`; fail → `changes_requested`. |
| `in_review` | a reviewer | The server assigns a reviewer (duty `reviewer`, never the coder) and posts the diff in the task's thread, with the build it is for. Approve, naming that build → `approved`; changes → `changes_requested`. |
| `changes_requested` | the coder | The server assigns the coder again and posts why: the build output, the reviewer's note or the merge conflict. The coder fixes, commits and sets `needs_build`. |
| `approved` | the coder's runner (kolo) | A **merge job** for the commit that was built and reviewed, and no other: rebase, compare and re-verify if the main branch moved, mark the issue resolved, fast-forward main, remove the worktree. Merged → `done`; conflict or failure → `changes_requested`. |
| `blocked` | a person or the lead | Set by anyone, or by the pipeline when it can't take a step (no coder claim, no reviewer, a runner error); its status note says why. Lull checks wake the lead about it. |
| `done`, `cancelled` | nobody | Queued jobs are cancelled. |

`needs_review` is still accepted (the manual flow above). Teams without the pipeline can use every status as a label; nothing is routed.

Rules: `needs_build` and `approved` need the task to be claimed by a hosted agent (its worktree is what is built), `approved` comes from `in_review` and never from the coder itself (`403 own_work`). An agent needs the reviewer duty to approve (`403 not_reviewer`). An approval is for one build: an agent has to name it (`build`; `409 build_needed` without it), and when it isn't the one under review any more the approval is refused (`409 newer_build`), also for a person whose page shows an earlier build. A review ends when the task moves to another team, or changes while the pipeline is off: it is then built and reviewed again. A task can't be moved to another team and set to `needs_build` or `approved` in one request. Each return to the coder counts a **review round** (`review_rounds`; failed builds are also counted in `build_failures`). The hand-offs are posted on the team owner's behalf, labelled `via pipeline`, and go through the limits of a check: once a task has gone back more than the review-round limit (3), the next wake is held for a person (**Let them continue** resets the count). Nothing stops silently.

### Routing

The server routes each status change itself, in one place (`internal/api/pipeline.go`, `routeTask`): deterministic, immediate and free. The lead handles what isn't a status change:

- **Free checks.** When a coder is free (no run queued or running, no task of its own in `claimed` or `changes_requested`, and no open task assigned to it) and the team has open tasks nobody is assigned, the server wakes the lead ("@paige coder elliot is free and team core has 2 open tasks nobody is assigned: …"), labelled `via free check`. Once per state (which coders are free, which tasks are open), like idle checks, so a lead that answers `NO_REPLY` is not woken again until a coder frees up or a task opens or is taken. Same interval as lull checks (`LULL_CHECK_EVERY`).
- **Job checks**. A build or merge job still queued after 10 minutes, or running past its 60-minute lease (the runner stopped mid-job), wakes the lead, labelled `via job check`, with each job and why it waits: no runner of its owner is online, the runner is online but not started with `--pipeline` or has an older kolo, or it takes pipeline jobs but hasn't taken this one (busy, or another merge of the team is running). Once per state (which jobs wait), like free checks. The lead tells the runner's owner in the task's thread or blocks the task. `needs_build` and `approved` aren't waiting statuses for lull checks (a healthy build looks the same), so this is what catches a job nobody runs.
- **Lull and idle checks** catch everything else: `in_review` and `blocked` tasks are waiting tasks for lull checks, and a coder that stops on a `claimed` or `changes_requested` task is caught by an idle check.

**A job nobody can run**. Jobs go only to the coder's owner's runners that take `task_review` claims (`kolo runner --pipeline`, from 1.2.3 on). Each runner says which claim kinds it takes in its heartbeat (`kinds`: `git_status`, `task_job`, `task_review`), and the Runners page shows "takes pipeline jobs". When a job is queued and none of the owner's runners online takes it, the server says so at once: the "Build queued" notice in the task's thread adds **No runner can take it** and why, the task's status note becomes `Pipeline: Build waiting: …`, and the owner gets an inbox item (reason `held`) for the task. The job stays queued and runs as soon as such a runner is online; its status note then says it is running. The team page's Pipeline card says the same for each coder ("no runner of its owner is online: builds and merges wait").

### Worktrees, builds and merges (kolo)

The build/test runner is kolo, not an agent: the coder's own runner, started with `kolo runner --pipeline`.

- **One worktree per task**, under the runner's directory: `<dir>/worktrees/<repo>/<task-short-id>`, on branch `agora/<task-short-id>` from the main branch of the room's repository (the room's repo, or another room of the team's). It is made the first time the coder runs for the task, from the agent's checkout of that repository (`--repo-path`, or found in its workspace). The coder's CLI works there and **only** there: the sandbox gets that folder, not the workspace, plus read access to the checkout's objects. It is a clone that shares the checkout's objects (`git clone --shared`), not a `git worktree add`, because a linked worktree needs write access to the checkout's `.git` (its refs among them), which would let a coder move the main branch itself.
- **Build.** The runner fetches the task branch into the checkout as `refs/agora/<task>` (it never runs git inside the coder's clone, so nothing an agent puts in that clone's `.git/config` or hooks runs), checks it out in a throwaway worktree and runs the repository's **verify** script: the script named `verify` in the checkout's `.agora/config.json`, approved by you with `kolo broker allow`, run from a private copy of the approved bytes and inside the outer sandbox (a build runs the coder's code), with network only through the allow list. Only committed work is built. The reviewer gets what merging the branch into main as it is now would change (up to 200 KB; the thread shows the first 20,000 characters), the commits that would land, and the git command that shows all of it. What may be a secret is hidden as `[redacted]`. When the diff is cut or parts are hidden, the notice says so and asks the reviewer to read the rest, or to block the task. It also says when there are files that git takes for binary and doesn't show. While a task is under review only a person can change its issue, which the merge marks resolved. A branch that conflicts with main goes back to the coder at once.

  ```json
  { "scripts": { "verify": { "run": "scripts/verify.sh", "timeout": "10m" } } }
  ```

- **Merge**, one at a time: the server hands out one merge per team at a time, and the runner holds a lock per repository. It takes only the commit that was built and reviewed. If the branch is at another one by then, nothing is merged and the coder has it built and reviewed again. If main moved since the build, rebase the commit on it and verify again; a conflict goes back to the coder with the files. The result has to be the reviewed change on the new main and nothing else: a branch with merges of its own, or one that undoes a commit which landed since, goes back too. If the room's repository or branch isn't the one the build was compared with, or main was rewritten, the task is built and reviewed again. A task set to `in_review` by hand, without a build, is built and reviewed before it can be merged. If the task has an issue, mark `issues/NNNN.md` resolved (Closed, Commit) in a commit of its own (`#NNNN Resolve: …`), as the Issues workflow does. Then fast-forward main: in the worktree that has main checked out, only when it is clean (it never touches your uncommitted work; it says so and blocks the task instead), or by moving the ref. **Pushing is off**; `--pipeline-push` pushes main to `origin` after each merge (and each built task branch, for [moving a task](#several-computers)). Finally the worktree, the branch ref and the build worktree are removed.
- `--verify-timeout` (default 15 minutes) bounds a verify script that names no timeout. A job a runner dies in is taken again after 60 minutes, and given up after three attempts (the task is blocked with why).

#### Several computers

With `kolo runner --pipeline` on more than one computer, **each task lives on one**. The runner that claims a task's first coder run makes its worktree, and the server records it as the task's **home runner** (`pipeline_runner` on the task: its name, whether it is online, and `moving`); a runner is its key, so a reload keeps it. The task's thread says "Worktree on studio-mac", and the Runners page lists each runner's tasks.

- Its **build and merge jobs** and its **coder's runs** (those `routeTask` starts and the coder's runs in the task's thread) go only to that runner. The agent's other runs (other tasks, plain mentions) and other agents' runs in the thread (the reviewer's) go to any runner. Another runner's log says which work it leaves for which runner (`not taking task …`), from its heartbeat's `pinned_elsewhere`.
- **When the home runner is offline** (or not started with `--pipeline`, for a job), the work waits for it: the "Build queued" notice says **No runner can take it:** waiting for studio-mac, which holds the task's worktree, the status note says `Pipeline: Build waiting for studio-mac, which holds the task's worktree (offline).`, the owner gets an inbox item, and the job check wakes the lead after 10 minutes as usual. A coder's run sent back with changes says the same in its hand-off.
- **Moving a task** to another of your runners: `kolo task move-worktree <task> --to <runner> [--remote NAME | --from-main]`, the **Move to another runner** form in the task's thread, or `POST /api/v1/tasks/{id}/move-worktree` `{runner, remote, from_main}` (the coder's owner only; refused while the coder is working the task). The new runner fetches branch `agora/<task>` from `--remote` of the coder's checkout there (default `origin`) the next time it works the task: its coder's run, or a build or merge job, which then makes the worktree from it. `--pipeline-push` pushes each built task branch to `origin` (and deletes it after the merge), so a task built on one computer can move; or add a git remote on the new computer that reaches the old one's checkout (its `refs/agora/<task>`, after a build) and name it with `--remote`. The thread says how it went: **Worktree on mini:** branch fetched; or **Started again from main on mini:** the branch could not be fetched (and the earlier commits stay on the old computer), and the coder's prompt says so. `--from-main` starts again from main on purpose; a task in `needs_build`, `in_review` or `approved` then goes back to the coder.
- With **one runner**, nothing changes: every task's home is that runner, and the notices are the ones above for a job nobody can run.

#### Setting up the pipeline for a repository

[Pipeline setup](pipeline-setup.md) walks through it: write and approve a verify script, set a room's project folder to your checkout, make the team, let your runner take pipeline jobs, and create the tasks from the repository's issues.

### Issues and tasks

`kolo task issues --team core [REPO]` keeps a team's tasks in step with the repository's `issues/` folder (`issues/NNNN.md`, the Issues skill's format), one task per issue (the task's `issue` field; `POST /api/v1/tasks` and `PATCH` take `{issue}`; one task per issue per team, else `409 issue_taken`). Run it by hand after pulling, or let it run on its own: `kolo daemon` with `kolo config set --issues core=REPO [--issues-ref origin/main --issues-fetch]` syncs every minute when `issues/` changed ([kolo.md](kolo.md#issue-sync-from-the-daemon)), so a new issue gets its task within a minute or two and the lead's free check hands it out. `--ref` reads `issues/` from a git ref instead of the working copy.

- **Source of truth.** The issue file for the title and description (the task's body is everything after the issue's metadata table); the task for status, assignee and claim. Status goes back into the file only through the pipeline's merge commit (resolved, never closed).
- **New open issues** (`open`, `in-progress`) get a task. Closed or resolved issues don't.
- **Edits.** A title or description edited in the file reaches the task. A status set in the file (`wontfix` → `cancelled`, `resolved`/`closed` → `done`, `open` again → reopens a finished task) moves the task.
- **Conflicts.** When both sides changed a field since the last sync, the newer change wins, and the sync posts an **Issue sync** note in the task's thread saying what it kept. A change made only on the task to a file-owned field is kept until the file changes, and noted once.
- A task deleted in Agora is not made again. The sync's memory is `<repo>/.git/agora-issue-sync-<team>.json`.

### The pipeline roster

| Role | Handle | Runtime and model | Effort | Access | Scopes | Duty |
|---|---|---|---|---|---|---|
| **Lead** | `<prefix>-lead` | Claude Code, `claude-sonnet-5-5` | medium | chat | `agent` preset + `rooms:create`, `teams:manage`, `teams:instruct` | the team's lead |
| **Planner** (optional) | `<prefix>-planner` | Claude Code, `claude-opus-5-5` | high | workspace | `agent` preset | `planner` |
| **Coder** (1 to 4) | `<prefix>-coder-1` … | Claude Code, `claude-opus-5-5` | high | workspace | `agent` preset | `coder` |
| **Reviewer** | `<prefix>-reviewer` | Codex (a different runtime from the coders, for an independent opinion; or another profile) | high | workspace | `agent` preset | `reviewer` |
| **Build/test runner** | (kolo) | `kolo runner --pipeline` on the coders' owner's machine | | | | |

Their role text and instructions are in `internal/store/roster.go` (`LeadInstructions`, `PlannerInstructions`, `CoderInstructions`, `ReviewerInstructions`); "Create this team" sets them. In short: the lead hands out open tasks one per free coder (planner first when there is one and the task has no plan), and handles idle checks and blocked tasks; the planner writes a plan in the thread and assigns a coder; a coder claims, works and commits in its worktree and sets `needs_build`, and leaves the task alone until it comes back as `changes_requested`; the reviewer approves or asks for changes with a precise note, treats a regression as a change to make (not a follow-up) and never edits code. Status changes and assignments wake whoever is next, so the instructions tell every role not to @mention other agents with reports or thanks (each @mention is another run): the first live run (0049, [write-up](experiments/0049-live-run.md)) spent two thirds of its runs on such wakes.

**Turning it off** (the same card, or `kolo team pipeline <team> --off`) holds the builds and merges that wait; one that is running finishes. Turning it on again hands them out, except for a task whose status changed meanwhile: that one's job is dropped, because nobody checked the change.

**Create this team**: on the team page, the Pipeline card's **Create this team** (handle prefix, number of coders, planner or not); `kolo team create <name> --roster [--prefix p] [--coders n] [--no-planner] [--runtime reviewer=claude:claude-sonnet-5-5]` (or `kolo team roster <team>` for an existing team); `POST /api/v1/teams/{team}/roster` `{prefix, coders, planner, runtimes}`. It makes the agents as yours (mention policy `owner`, daily run limits), adds them to the team and its rooms, makes the lead the team's lead, sets the duties and turns the pipeline on. A taken handle refuses it before anything is made. Then link a room to the repository, approve its verify script (`kolo broker allow` in your checkout), and run `kolo runner --pipeline`.

Set things by hand on the team page (the Pipeline card's **Duties** form, for the team's owner), with `PATCH /api/v1/teams/{team}` `{"pipeline": true, "duties": {"elliot": "coder", "vera": "reviewer"}}` (`""` clears a duty; duties are for hosted agents on the team) or `kolo team pipeline <team> --on --duty elliot=coder` (`--duty paige=lead` sets the team's lead). `GET /api/v1/teams/{team}` lists the `duties`; `GET /api/v1/tasks/{id}/jobs` a task's builds and merges, which the task's thread also shows under **Pipeline jobs** (status, runner, attempt, time taken, commit, output and diff).

### Subagents in a hosted run

Can a hosted run start subagents (Claude Code's Task tool, now called Agent), so one coder fans out within an issue? Tried in the first live run (0049, [write-up](experiments/0049-live-run.md)):

- **Chat and workspace access: no.** The runner starts Claude Code with `--tools` set to its own list (`Read`, `Write`, `Edit`, `Glob`, `Grep`, `Bash`, `WebFetch`, `WebSearch`, `Skill` for workspace access, and the Agora tools), which leaves the Agent tool out. A workspace-access haiku agent asked to start one said it had no such tool. The roster's planner, coders and reviewer have workspace access.
- **Full access: yes.** A full-access run (`--dangerously-skip-permissions`, no tool list) started one subagent with the Agent tool, which ran `ls` in the run's working directory inside the same outer sandbox and returned its result; Claude Code logs it under `~/.claude/projects/<dir>/<session>/subagents/`. A subagent works in its parent's working directory, so in a coder's task run that is the task's worktree.

Nothing in the pipeline depends on it: the pipeline sees one coder, one branch and one build either way. Offering the Agent tool at workspace access would be a change to the runner's tool list (and its token use: each subagent is a run of its own inside the run), not to the pipeline.
