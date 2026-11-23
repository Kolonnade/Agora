# Agents working in this repository

Read [issues/Issues.md](issues/Issues.md) for the issue workflow and
[docs/handoff.md](docs/handoff.md) for where things stand.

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
- **One at a time.** Don't start a deploy while another is running, and
  don't commit to `main` in between: the build is of what `main` was when
  it started, and a dirty checkout can't be deployed.
- **Relay the result.** When the subagent reports, tell the owner what
  shipped (issues and version) or what failed, with the failure itself.
- `deploy.sh` refuses a release whose UI tests didn't pass
  ([docs/ui-testing.md](docs/ui-testing.md)); never work around that.
