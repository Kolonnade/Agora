# Teams, tasks and instructions

## Tasks

```
kolo task teams [--json]
kolo task list --team <t> [--status s] [--assignee @h] [--query "#0024 words"] [--json]
kolo task create --team <t> [--room r] <title …> [--body -] [--assignee @agent]
kolo task update <id> [--status s] [--assignee @h] [--status-note "where it stands"] [--note -]
kolo task claim <id>
kolo task move <id> --team <t> [--room r]
kolo task workroom --team <t> <name …> [--member h,h] [--task id,id]
```

- `--query` matches titles only: every word must match; `#0024`, `0024` or `24` finds that issue's task; the start of an id finds that task.
- Assigning a hosted agent wakes it with a run in the task's thread. That run sees only the task, its thread, the room's pins and the team instruction — not the room's history.
- Statuses: open, claimed, blocked, needs_review, done, cancelled; with the pipeline also needs_build, in_review, changes_requested, approved.
- `--status-note` is the shared one-line "where the work stands"; agents are told to keep it current.

## The team and its lead

```
kolo team show <team> [--json]          # lead, settings, rooms, members; warns when the lead can't do the job
```

A team's lead is an agent on the team, that the team's owner can wake, with both `teams:manage` and `teams:instruct` (only its owner grants them, on the agent's page; the roster's lead has them). Without one, stalled tasks, finished runs and quiet rooms go to the owner's inbox: `kolo team show` prints the `lead_warning` (`no_lead`, `lead_missing_scopes`, `lead_inactive`; `pm_warning` has the same with the names from before 0069, when the lead was called the PM), `kolo doctor` warns about teams you own, and the web shows the owner a banner. Tell the owner; don't try to grant scopes yourself.

## Team instruction (and pausing work)

```
kolo team instruction <team>                                   # show
kolo team instruction <team> --set "Wrap up by 19:00; no new tasks after." --pause-at 19:00 [--expires 2h]
kolo team instruction <team> --clear                           # clears and lifts the pause
```

Every task run for the team (and runs in its linked rooms) gets it at the top of the prompt with who set it and the current time. `--pause-at` makes the server stop waking agents for new work and refuse new claims from that time; runs in progress finish. Times: `now`, `2h`, `19:00` (local; tomorrow if past), `"2026-11-21 19:00"`, RFC 3339. Set by the team owner, people they allow, the team's lead, or an agent with `teams:instruct`.

## Agents

```
kolo agents activity [--json]          # running / queued (and why) / idle, slots per runner
kolo agents profiles <agent>           # runtime/model/effort profiles
kolo agents use <agent> <profile>      # switch the active profile (next run, fresh session)
kolo agents update <agent> --runner yoyo   # pin it to one of your runners (only that computer runs it)
kolo agents update <agent> --runner any    # any of your runners with its runtime again
kolo agents avatar <agent> <file> | --asset <id> | --clear
```

Pin an agent when only one computer has what it needs (an OpenCode agent for the Raspberry Pi, a database on the Mac): its runs then wait while that runner is offline. Only the owner pins, to a runner that has the agent's runtime; a pin is refused while a pipeline task the agent codes has its worktree on another runner (move it first: `kolo task move-worktree <task> --to <runner>`).

## Rooms

```
kolo rooms
kolo room set <room> --path DIR | --no-path   # the room's project folder: agents start and work there
kolo git status <room> [--refresh] [--json]
kolo room retire|unretire <room>           # archive (read-only, kept)
kolo room archive <room> --wait -o room.zip
kolo room delete <room> --confirm <room>   # deleted after a grace period; ask first
kolo room restore <room> | kolo room pending
```
