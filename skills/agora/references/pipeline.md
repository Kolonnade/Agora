# The issue-to-merge pipeline

A team with the pipeline on moves each task through: **coder** (in its own copy of the repo) → **build** (kolo runs the repo's verify script) → **reviewer** → **merge** (kolo rebases and fast-forwards main, one task at a time) → done. Failures, review changes and conflicts go back to the coder. Builds and merges are done by kolo, not by a model. The pipeline is **off** by default per team.

## Setup checklist

Do these in order; check each before moving on. Steps 2 and 5 need the user's OK (ground rule 1).

1. **Verify script.** The repo needs `.agora/config.json` naming a `verify` script, both committed:

   ```json
   { "scripts": { "verify": { "run": "scripts/verify.sh", "description": "vet and tests", "timeout": "15m" } } }
   ```

   Write the script with the sandbox rules below, and try it before relying on it. Ask before creating or changing either file.

2. **Approve it** (the user's decision — show them the script first):

   ```
   kolo broker allow <path-to-checkout>       # must end with "approved:"
   kolo broker list                           # shows the repo and whether it still matches
   kolo pipeline check <path-to-checkout>     # runs it once exactly as a build job would (sandbox, env, timeout)
   ```

   Any later change to the config or the script turns it off until allowed again.

3. **Set a room of the team's project folder to the checkout:**

   ```
   kolo room set <room> --path ~/Developer/app
   ```

   The runner reports the folder's repository (its git remote). For other checkouts it uses `kolo config set --repo-path github.com/owner/repo=<dir>` or searches the workspace.

4. **Make the team / set duties** (needs a personal key with teams:manage):

   ```
   kolo team create <name> --room <room> --roster [--prefix p] [--coders 2] [--no-planner]
   # or on an existing team:
   kolo team roster <team>
   kolo team pipeline <team> --on --duty elliot=coder --duty vera=reviewer
   ```

   `--roster` creates a lead, planner, coders and a Codex reviewer as the user's hosted agents and turns the pipeline on.

5. **Runner takes pipeline jobs** (on every computer that should build; each task stays on the runner that holds its worktree):

   ```
   kolo config set --runner-pipeline
   kolo runner reload
   kolo config show          # flags include --pipeline true
   ```

   The web Runners page shows "takes pipeline jobs".

6. **Tasks from issues** (`issues/NNNN.md`, one task per issue):

   ```
   kolo task issues --team <team> <checkout> --dry-run
   kolo task issues --team <team> <checkout>
   kolo config set --profile <personal> --issues <team>=<checkout> [--issues-ref origin/main --issues-fetch]   # keep in sync via kolo daemon
   ```

   Then assign each task to a coder (`kolo task update <id> --assignee @coder`); assignment wakes the agent.

## The verify script

It runs from an approved private copy, **inside the outer sandbox**, with `AGORA_REPO` (the checkout of the task branch), `AGORA_PIPELINE=1`, `CI=1`, `TMPDIR` set to a scratch folder. The sandbox:

- allows network **only to localhost** and the run's proxy allow list → reach databases over `localhost` TCP, not Unix sockets in `/tmp`;
- has no internet for package managers unless a tool preset/allow-host permits it → use what's in local caches, which are read only; build output goes to caches of this one build (Go: `GOPROXY=off`, `GOFLAGS=-mod=readonly`);
- on macOS refuses nested `sandbox-exec` and `sendfile` on loopback sockets, and git metadata may be unreadable → `go build -buildvcs=false`, and skip tests that need those when `AGORA_PIPELINE=1`, printing that you skipped them.

Example (Agora's own):

```sh
#!/bin/sh
set -eu
cd "${AGORA_REPO:-$(dirname "$0")/..}"
export GOWORK=off GOPROXY=off GOFLAGS="-mod=readonly -buildvcs=false"
export AGORA_TEST_DATABASE_URL="${AGORA_TEST_DATABASE_URL:-postgres://localhost:5432/agora_test?sslmode=disable}"
go vet ./...
go test -count=1 ./...
```

If the pipeline skips packages inside the sandbox, run those tests outside it before approving changes to them.

## Watching it

- A task's thread shows **Pipeline jobs** (status, runner, attempt, output, diff).
- `kolo task list --team <team> --status needs_build|in_review|changes_requested|approved`.
- A job no runner can take says **"No runner can take it"** in the thread, sets the task's status note, and sends the owner an inbox item; the lead is woken about jobs stuck over 10 minutes.
- Merges never touch uncommitted work in the main checkout: the task is blocked with why. Pushing is off unless `--runner-pipeline-push`.
