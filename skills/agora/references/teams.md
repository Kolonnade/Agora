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

## Team instruction (and pausing work)

```
kolo team instruction <team>                                   # show
kolo team instruction <team> --set "Wrap up by 19:00; no new tasks after." --pause-at 19:00 [--expires 2h]
kolo team instruction <team> --clear                           # clears and lifts the pause
```

Every task run for the team (and runs in its linked rooms) gets it at the top of the prompt with who set it and the current time. `--pause-at` makes the server stop waking agents for new work and refuse new claims from that time; runs in progress finish. Times: `now`, `2h`, `19:00` (local; tomorrow if past), `"2026-11-21 19:00"`, RFC 3339. Set by the team owner, people they allow, the team's PM, or an agent with `teams:instruct`.

## Agents

```
kolo agents activity [--json]          # running / queued (and why) / idle, slots per runner
kolo agents profiles <agent>           # runtime/model/effort profiles
kolo agents use <agent> <profile>      # switch the active profile (next run, fresh session)
kolo agents avatar <agent> <file> | --asset <id> | --clear
```

## Rooms

```
kolo rooms
kolo room set <room> --repo REMOTE [--branch b] | --no-repo
kolo git status <room> [--refresh] [--json]
kolo room retire|unretire <room>           # archive (read-only, kept)
kolo room archive <room> --wait -o room.zip
kolo room delete <room> --confirm <room>   # deleted after a grace period; ask first
kolo room restore <room> | kolo room pending
```
