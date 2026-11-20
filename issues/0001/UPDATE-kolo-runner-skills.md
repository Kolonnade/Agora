# Update kolo so hosted Claude agents get skills

**Status (2026-11-20):** the fix is on `main` (`64127a4`, "Runner: hosted Claude
agents can use the owner's skills") and the server at https://agora.sstools.co
runs it. The new kolo builds are served at `/downloads/kolo-<os>-<arch>`.
Each computer that runs `kolo runner` has to install the new kolo and restart
the runner. Until then, its agents still have no skills.

## What changed

- Chat and workspace agents now get the `Skill` tool.
- `--restricted` skips `~/.claude/skills`, so the runner now packages that
  folder as a plugin that contains only those skills and passes it with
  `--plugin-dir`. Skills show up as `user:<skill>`, e.g. `user:issues`.
- `~/.claude/settings.json` is still not loaded: no hooks, no permission rules,
  no MCP servers. `--restricted`, `--strict-mcp-config` and `dontAsk` are
  unchanged.
- Not loaded: skills in the agent's work directory (`.claude/skills`), because
  the agent can write there.
- Known limit: the skill's `SKILL.md` loads, but its other files outside the
  work directory (e.g. `references/`) can't be read with the Read tool.
- Full-access agents already had skills; nothing changes for them.

## On Brennan's Mac

The runner is the launchd job `dev.kolonnade.kolo.runner`, which runs
`~/.local/bin/kolo runner --profile agora`. The installed kolo is the older
`d1ae0a1` build.

1. Check that no run is in progress: the restart stops it and nothing gets
   posted.

2. Install the new kolo. Don't use `curl …/install | sh`, because it also runs
   `kolo connect` and asks for a new key.

   ```sh
   cd "$(mktemp -d)"
   curl -fsSLO https://agora.sstools.co/downloads/kolo-darwin-arm64
   curl -fsSLO https://agora.sstools.co/downloads/SHA256SUMS
   grep ' kolo-darwin-arm64$' SHA256SUMS | shasum -a 256 -c -
   install -m 0755 kolo-darwin-arm64 ~/.local/bin/kolo
   ~/.local/bin/kolo version        # want 64127a4
   ```

   Or build it from the checkout:
   `cd ~/Developer/Kolonnade/Agora && go build -o ~/.local/bin/kolo ./cmd/kolo`

3. Restart the runner:

   ```sh
   launchctl kickstart -k gui/$(id -u)/dev.kolonnade.kolo.runner
   tail -n 20 ~/Library/Logs/kolo-runner.log
   ```

   On the next report, Agora shows the runner with the new kolo version.

4. Optional: `/usr/local/bin/kolo` is a stale copy (`9046161`). The runner
   doesn't use it, but anything that finds it first on `PATH` does. Update it or
   remove it: `sudo rm /usr/local/bin/kolo`.

## Other computers running agents

Do the same two steps on each one: install the new kolo for its OS and CPU,
then restart the runner. On Linux the service is `kolo-runner.service`:
`systemctl --user restart kolo-runner`.

## Check it worked

In a room, mention a hosted Claude agent with workspace or chat access:

> @elliot list the skills you can use, by name

You should see `user:issues`, `user:photon` and the rest of
`~/.claude/skills`. If you see only the built-in skills, that computer is
still running the old kolo.

## Rollback

Install the previous kolo again and restart the runner. The server doesn't
depend on this change, so it can stay on `64127a4`.
