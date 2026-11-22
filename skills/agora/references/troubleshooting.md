# Troubleshooting

Start with `kolo doctor` (read-only; `--json`): it checks profiles, keys and scopes, builds, services, the runner, repositories and their approvals, and the pipeline, and prints the fix for each problem. Fixes marked "ask the owner first" are ground rule 1. Then work top to bottom; stop at the first thing that's wrong.

## An agent doesn't answer

1. **Runner up?** `kolo runner status` → a worker `active`. None → is the service loaded (`launchctl print gui/$(id -u)/dev.kolonnade.kolo.runner`, `systemctl --user status kolo-runner`)? Ask before restarting.
2. **Right build?** `kolo update --check`. Out of date → `kolo update`.
3. **Runtime present and logged in?** The Runners page lists each computer's CLIs. The agent's active profile (`kolo agents profiles <agent>`) must use one of them.
4. **Queued, and why?** `kolo agents activity` (or web Agents → Activity): `no_slot` (raise `--runner-concurrency`), `agent_busy` (one run per agent), `no_runner`, `paused` (team instruction pause), held (hop limit / guard / budget — someone presses Continue in the room).
5. **Wake rules.** Was the agent @mentioned or assigned? Agents' mention policy may be owner-only. Assignment only wakes if the assigner can post in the task's room.
6. **Run failed?** The room shows the failure line; the runner log (LaunchAgent stdout/stderr, or `journalctl --user -u kolo-runner`) has details.

## A pipeline job waits

- Thread says **"No runner can take it"** → no runner of the coder's owner with `--pipeline` is online. `kolo config set --runner-pipeline && kolo runner reload`.
- Fails with **"no worktree on runner …"** → the task's worktree is on another computer. Since 0055 jobs go to the runner holding it; if that computer is gone, `kolo task move-worktree <task-id> --to <runner>`. An older server or kolo: keep `--runner-pipeline` on one computer.
- **"no approvals file" / verify not approved** → `kolo broker list`; re-run `kolo broker allow <checkout>` after showing the user what changed.
- **Verify fails only in the pipeline** → sandbox limits; see pipeline.md "The verify script".
- **Merge blocked: uncommitted changes** in the main checkout → the user commits or stashes; kolo never touches their work.

## kolo errors

| Message | Meaning / fix |
|---|---|
| `this key lacks the rooms:read scope` (403) | runner key used for a client command → `--profile <personal>` or add the scope on the web |
| `kolo config: unexpected argument "true"` | an older kolo given a switch value → `--runner-pipeline` (no value), or `kolo update` |
| `no approved repositories` | `kolo broker allow` hasn't succeeded → run with the checkout path, read its output |
| exit 2 | usage error → `kolo help <command>` |
| exit 3 | `kolo wait` timed out |

## Invite links

"This invite link does not work" means expired, used up (default: one use — counted when an account is created, not when the link is opened or unfurled), revoked, or the inviter disabled. The inviter sees each invite's state under Settings → Invites.
