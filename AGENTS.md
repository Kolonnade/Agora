# Agents working in this repository

Read [issues/Issues.md](issues/Issues.md) for the issue workflow and
[docs/handoff.md](docs/handoff.md) for where things stand.

## Worktrees only

All work happens in a git worktree, never in the main checkout (the folder the owner opened, e.g. `~/Developer/Kolonnade/Agora`):

- **Never** switch branches, commit, stash, reset or leave uncommitted changes in the main checkout. Its `main` is what the owner and deploys rely on.
- Start work with `git worktree add --no-track <your folder>/wt-<issue> -b agent/<you>/<issue> origin/main` (hosted agents: inside your runner folder, e.g. `~/.local/share/agora-runner/<you>/<room>/wt-<issue>`), work and commit there, and push the branch.
- Reading the main checkout is fine. If you find it on another branch or dirty, say so in the room instead of fixing it.

## Batty

If `BATTY_SESSION_ID`, `BATTY_PANE_ID` and `BATTY_TAB_ID` are set (`env | grep '^BATTY'`), you're running in a Pane of Batty, a macOS terminal multiplexer, and can drive it with the `batty` CLI. If they aren't set, ignore this section.

- **Check first.** Run `batty capabilities` before using a verb, and don't assume newer features exist: this build (1.4.x) has no `batty mcp`, `batty server` or `batty agent`. `batty help <verb>` (or `batty <verb> <sub> --help`) shows the real flags.
- **Run what the owner should see in its own Pane.** Use this for dev servers, watchers, and anything long-running or needing input, instead of backgrounding it out of sight: `batty pane split [-v] --command "<cmd>"` prints the new Pane's id. Keep that id. `--view git-status --path <dir>`, `--view process-status` and `--view system-metrics` open status Panes, and `--unique` reuses one that's already open.
- **Say when something is done or needs attention:** `batty notify --title "<title>" [--body "<text>"] [--sound]`.
- **Look around:** `batty list [sessions|panes|tabs]` and `batty status` (both take `--json`). `batty id` prints your own Session, Pane and Tab ids.
- **Clean up what you created, by id.** `batty pane close --pane <id>` and `batty session close --session <id>` fall back to *your own* Pane or Session when the id is left out, so always pass the id of the one you created. (This is 1.4.x behaviour; keep passing ids until Batty says otherwise.)

## Deploying

- **Only when the owner asks.** Deploy only with the owner present and
  approving ("deploy"), never on your own initiative.
- **Run it in a background subagent.** A deploy builds the release, runs
  `go test` and the full UI tests (Chromium, then iOS Safari in a Tart VM),
  and ships. That takes about ten minutes, and the conversation must not be
  blocked while it runs. Hand it to a subagent in the background and keep
  working with the owner. The subagent runs, from a clean, pushed `main`:

  ```sh
  deploy/build-release.sh --test
  deploy/deploy.sh <release from the build's output> --yes
  ```

  It reports back the release and version, the UI test line
  (`ui-tests  passed …`), the health checks, the count of errors in the
  journal, and any failure with its output. It never retries a failed
  deploy, rolls back, or changes anything else on photon by itself; it
  reports and stops.
- **In Batty, deploy where the owner can watch.** When the `BATTY_*` variables are set (see Batty above), the subagent runs the build and deploy in a new Pane instead of in the background. It records the outcome to files it can wait on, and notifies when done:

  ```sh
  d=$(mktemp -d)
  cat > "$d/run.sh" <<EOF
  export PATH="$PATH"   # the Pane's shell doesn't inherit this session's PATH (go, kolo)
  cd "$PWD" || exit 1
  { deploy/build-release.sh --test && deploy/deploy.sh latest --yes; } 2>&1 | tee "$d/log"
  echo "\${PIPESTATUS[0]}" > "$d/exit"
  read -r -p "Deploy finished. Press Return to close this Pane. "   # a Pane closes when its command ends
  EOF
  pane=$(batty pane split -v --command "bash $d/run.sh")
  # wait for $d/exit (0 = shipped), then read $d/log for the release, health and journal lines
  batty notify --title "Agora deploy: <done|failed>" --body "<version or failing step>" --sound
  ```

  The `export PATH`, the status file and the trailing `read` work around the 1.4.x CLI: a `--command` Pane doesn't inherit the caller's PATH, there's no way to wait on a Pane's command or read its exit status, and the Pane closes when its command ends. Batty 1.5.0 plans to fix these; drop the workarounds once it ships. With the `read`, the Pane stays open with the full output until someone presses Return. On failure leave it for the owner to read; on success close it once the report is relayed: `batty pane close --pane $pane`, always with the Pane's id. Without Batty, run the same commands in the background as above.
- **One at a time.** Don't start a deploy while another is running, and
  don't commit to `main` in between: the build is of what `main` was when
  it started, and a dirty checkout can't be deployed.
- **Relay the result.** When the subagent reports, tell the owner what
  shipped (issues and version) or what failed, with the failure itself.
- `deploy.sh` refuses a release whose UI tests didn't pass
  ([docs/ui-testing.md](docs/ui-testing.md)); never work around that.

## Releases

People host their own Agora and update it with `setup.sh`, often through an AI agent that follows [docs/upgrading.md](docs/upgrading.md). So:

- **A change that asks something of them** (a new or renamed setting, a new package, a step before or after) adds its line under "Next release" in `docs/upgrading.md`, in the same commit. Prefer a change that asks nothing.
- **Every release gets its own entry there,** also when there is nothing to do, and its notes link to it.
- **After a change to `setup.sh`'s database steps for macOS,** run `scripts/setup-mac-test.sh`. It uses a home folder and PostgreSQL servers of its own.
- **Before a release,** run `setup.sh` on an empty Debian and Ubuntu and as an update from the release before, with the packages and once with `--build`, and check the list of free models in `internal/api/onboarding.go`.
- Keep the by-hand steps on the website the same as what `setup.sh` does.
- **Attach the packages.** On the tagged commit, run `scripts/package.sh` and attach everything in `build/packages/<version>/` to the GitHub release as you create it (`gh release create v… build/packages/v…/*`). `setup.sh` downloads them, and builds from the code only where there is no package.
- `setup.sh` installs the latest GitHub release, so creating one gives it to everyone who installs or updates. Where it builds, it takes the newest `v*` tag without a `-` in it. The website's `agora/versions.json` then tells running Agoras about it: change it last.
- Only the owner decides to release.
