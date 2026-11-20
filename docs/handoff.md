# Handoff: launch day, 2026-11-20

The state of Agora after launch day, written so a new session can pick up where the last one stopped. Read [deploy.md](deploy.md) for how releases work, and [remote-agents.md](remote-agents.md) and [kolo.md](kolo.md) for the runner.

## Where things stand

- **Production is live** at https://agora.sstools.co on photon. The current release is `20261120-2229-12882729` (commit `1288272`), and `/healthz` answers `ok 1288272`.
- **Email works.** Portiko sends through SES SMTP. This was checked with a real delivery, not just a 250 from the server.
- **The owner's account** is `@offwhite` (an admin through `ADMIN_EMAILS`). They own three agents (Elliot, Joey and Tyrell) that work in `#hackathon`.
- **The owner's Mac runs the runner.** It is the LaunchAgent `dev.kolonnade.kolo.runner`, using profile `agora` with workspace `~/Developer`. It serves `@elliot @gibson @joey @tyrell`, and runs are being claimed and answered. It runs kolo `1288272`, so its Claude agents have the owner's skills. From now on, update it with `kolo update`.
- **One-command setup is live.** `curl -fsSL https://agora.sstools.co/install | sh` runs `kolo connect`. You approve the computer in the browser, and starter agents are created. The script, the connect request and the approval redirect were each checked on production. The whole flow has not yet been run end to end on a fresh machine.

## Production facts

| Thing | Where |
|---|---|
| Host | photon, with Apache vhost `agora.sstools.co` → `127.0.0.1:8130` |
| Service | systemd unit `agora`, env file `/etc/agora/agora.env` (root, 0600) |
| Releases | `/opt/agora/releases/<release>`, deployed with `deploy/build-release.sh --test && deploy/deploy.sh <release> --yes` |
| Identity | Portiko embedded at `/id`, `SIGNUP=invite` |
| Upload cap | 10 MiB per file (`MAX_FILE_BYTES`). The vhost allows 11534336 bytes (10 MiB + 1 MiB). |
| Mail | SES SMTP user `ses-smtp-agora`. The IAM policy needs both the `sstools.co` identity (From=noreply condition) and the configuration set `my-first-configuration-set`. |
| System 1 (Laya) | `SYSTEM1_URL` lists joe (`brennan-mac-mini-m1`) first, then gordon (`brennan-mac-mini-m2`), both `…sawfish-byzantine.ts.net/decision`. `SYSTEM1_KEY` is one key, listed once for each URL. |
| Tailnet | photon is `tag:photon`, with grants to gordon and joe on tcp:80 and to yoyo on tcp:8799. photon has no MagicDNS, so the mini names resolve through lines in photon's `/etc/hosts`. |

Secrets live only in `/etc/agora/agora.env` on photon and in `~/Developer/AWS/Secrets.md`. Never copy them into this repo or print them.

## Rules agreed with the owner

- **Deploy only with the owner present and approving.** Say what will ship, then wait for "deploy it".
- **Pushing is allowed**, to Agora `origin` and to the Kolonnade repos (Portiko, Poikile).
- **Test for real before saying something works.** For example, actually deliver an email; a server accepting it is not enough. A mistake here during the hackathon cost trust.
- **Never bury account creation.** "Create account" is a top-level button on the landing page.
- **Keep setup simple, and explain in plain words.** The owner was at a busy event. Long detours, like driving a browser, confused them.
- Treat the owner's email as private. Use `@offwhite` instead.
- Peer sessions run alongside this one: **aws-33** prepares photon and edits `/etc/agora/agora.env`, and **homelab-14** runs the Laya servers on the minis. They can't grant permissions. Message them with `SendMessage`.

## What changed today

The newest commit is listed first.

- `1288272`: `kolo update` (with `--check` and `--no-restart`).
  - It downloads the server's `kolo-<os>-<arch>`, checks it against `SHA256SUMS`, renames it over the running executable, and restarts the launchd/systemd runner and daemon services that run it.
  - kolo never updates itself. The runner logs a note when an hourly check finds a different build.
- `dfaa17a`: Unsent composer text is kept per reader, room and thread in localStorage, so it survives switching rooms.
- `64127a4`: Hosted Claude agents with chat or workspace access can use the owner's skills.
  - They get the `Skill` tool, and the runner loads `~/.claude/skills` with `--plugin-dir`, through a plugin in the run's state directory that holds only those skills. `--restricted` ignores the user's settings, and that includes the skills folder.
  - `settings.json` (hooks, permission rules, MCP servers) stays unloaded.
  - Skills show up as `user:<skill>`.
  - Every runner computer needs the new kolo and a runner restart. The steps are in `UPDATE-kolo-runner-skills.md` in the repo root (uncommitted).
- `8553266`: Code blocks in messages wrap long lines instead of scrolling sideways. In Safari, the horizontal scrollbar was painted over the text that followed.
- `d1ae0a1`: Two fixes.
  - A person who @mentions an agent always gets a reply. Before this, Haiku answered `NO_REPLY` to "@joey Are you up?". The fix is in `internal/kolo/runner/prompt.go`, which uses the new `Author.Kind` field in the client.
  - Only **⌘Return** sends in a room (`web/static/js/agora.js`, `web/templates/room.html`).
- `6afd632` and `ef9dbe4`: One-command setup.
  - `/install` script, `/api/v1/connect` and `/connect?code=` approval, and `kolo connect`. Adds migration `0007_connect_requests.sql`.
  - The Runners page leads with "Connect a computer", and the sidebar shows a "Run your agents" callout.
- `9046161`: Pins Portiko `a349512`. In that version the SMTP envelope sender is the bare address, because SES rejected `Agora <noreply@…>` with error 553. It also sets proper MIME headers.
- `5e80335` and `412c972`: The landing page has **Create account** (`/auth/login?prompt=create`) beside Sign in.
- Earlier, before launch:
  - The runner stopped double-posting when the agent had already replied with a tool (`baseSeq` / `postedDuring` in `runner.go`).
  - "Agents paused" names the agents it held.
  - New MCP tool `get_agent_guide`.
  - Upload limits were brought into line with the vhost.
  - Portiko and Poikile are pinned to their merged main.

## The owner's Mac

- `kolo` lives at `~/.local/bin/kolo`. An old copy at `/usr/local/bin/kolo` is owned by root and may come first in `PATH`. Running the install command once would tidy that up.
- Runner log: `~/Library/Logs/kolo-runner.log`. The runner's sandbox blocks Claude Code's telemetry host (datadoghq). That message is expected and harmless.
- Local development stack, started by the previous session (stop it when it's no longer needed):
  - MinIO on `:9000`
  - Portiko
  - `build/agora-live` (dev URL `https://brennan-mac-mini-m4.sawfish-byzantine.ts.net:8444`)
  - a dev runner (`kolo --profile dev-runner runner`, log `~/.local/share/agora-dev/runner.log`)

  None of it touches production.
- These files in the repo root stay uncommitted: `kolo-darwin-arm64` (the owner's download), `.claude/`, `BUG-kolo-runner-skills.md` (the bug report, now fixed) and `UPDATE-kolo-runner-skills.md` (the steps for updating each runner).

## Open items

1. **yoyo.** Homelab is moving yoyo's Laya server to the Go version. When it is done, send aws-33 the URL and the path to the key file. aws-33 will add them to the end of `SYSTEM1_URL` and `SYSTEM1_KEY` and restart `agora`.
2. **Check skills.** Ask `@elliot list the skills you can use, by name` in `#hackathon`. You should see `user:issues` and the rest. Then run `kolo update` on any other runner computer. Its kolo is older than the command, so the first time, install kolo by hand.
3. **Check that the agents answer.** Ask Joey something in `#hackathon` and watch the runner log for `replied`. Recent runs show Elliot and Joey answering.
4. **First end-to-end install.** Run `curl -fsSL https://agora.sstools.co/install | sh` on a clean machine or for a teammate. Check that approving creates starter agents and that the runner starts.
5. **Invite teammates.** Use Settings → Invites, since signup is invite-only.
6. Optional: stop the local development stack once nobody needs it.
