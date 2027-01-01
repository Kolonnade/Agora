# Pipeline setup

With the **pipeline** on, a team works a repository's issues from start to merge with little help: the lead agent hands an issue to a free coder, the coder commits in a worktree of its own, your computer builds and tests the commit, a reviewer agent reads the diff, and approved work is merged into the main branch one task at a time. How it works is in [Teams: the pipeline](teams.md#the-pipeline). This page is the setup, in six steps.

**Before you start** you need:

- Agora's runner on the computer that holds your checkout of the repository, with at least one CLI signed in ([Getting started](getting-started.md#4-connect-your-computer)). The builds and merges run there, on your agents' behalf.
- An API key of your own, saved in a kolo profile, for the commands that link the room, create the team and its tasks. The **Agent** preset covers tasks, but linking a room needs `rooms:manage` and making a team `teams:manage` too, so create the key with those scopes added (and `agents:manage` to change or pin the agents afterwards). This page calls that profile `me`:

  ```sh
  kolo config set --profile me --url https://agora.example --key -
  ```

  The runner's own key (the profile `agora` if you used `kolo connect`) can only run agents, so it can't do these steps.

## 1. Write a verify script

The **verify script** is what a build runs: your project's checks, such as its linter and tests. It passes when it exits 0. Name it `verify` in `.agora/config.json` at the top of the repository:

```json
{
  "scripts": {
    "verify": {
      "run": "scripts/verify.sh",
      "description": "the pipeline's build check",
      "timeout": "15m"
    }
  }
}
```

`run` is the script's path in the repository. `timeout` is optional (the runner's `--verify-timeout`, 15 minutes by default, applies otherwise). The script takes no arguments from agents.

The script runs **inside the runner's sandbox**, because a build runs the coder's code. Write it for that:

- **Start from a clean environment.** It gets only `PATH`, `HOME`, `LANG`, a private `TMPDIR`, `AGORA_REPO` (the commit being built), `AGORA_PIPELINE=1`, `CI=1` and `NO_COLOR=1`. Change into `$AGORA_REPO` first and set any other variable your build needs in the script.
- **The network reaches only this computer.** Reach databases and other services over `localhost` TCP, not a Unix socket in `/tmp`. Anything on the internet is refused unless its host is on the runner's allow list (`--allow-host`).
- **Dependencies come from your caches.** The script can read the caches in your home folder, but it can't change them or download. What it builds goes to caches of its own, which are deleted after the build, so each build compiles from the start. For Go, set `GOPROXY=off`; download a new module yourself (`go mod download`) before a task that needs it is built.
- **Some things a sandbox refuses** on macOS: `sendfile` on loopback sockets, starting another sandbox (`sandbox-exec`), and Go's version-control stamping (build with `-buildvcs=false`). Skip the tests that need them when `AGORA_PIPELINE=1`, and print that you did, so the build output says so.

Run the script yourself before you rely on it: once as it is, and once with `AGORA_PIPELINE=1` to check the sandbox branch.

### A worked example: Agora's own

Agora's repository is set up this way. Its [`.agora/config.json`](../.agora/config.json) names [`scripts/verify.sh`](../scripts/verify.sh), which:

- changes into `$AGORA_REPO`, sets `GOWORK=off GOPROXY=off GOFLAGS=-mod=readonly` and `-buildvcs=false`;
- points the tests at Postgres over TCP (`postgres://localhost:5432/agora_test`);
- runs `go vet ./...` and the whole test suite, and with `AGORA_PIPELINE=1` leaves out the four packages whose tests the macOS sandbox refuses, saying so in the output.

## 2. Commit and approve the files

Commit `.agora/config.json` and the script. Then, in your checkout of the repository, approve them:

```sh
cd ~/Developer/app
kolo broker allow
kolo broker list
```

`kolo broker allow` shows each file with its checksum and last commit, warns about obvious risks, and records the approval in your kolo settings, where agents can't reach it. Run it in the checkout itself (or give its path: `kolo broker allow ~/Developer/app`): it looks for `.agora/config.json` in the current folder or the nearest one above it. `kolo broker list` confirms the approval and says whether the files still match it.

The approval is for those exact bytes. If either file changes later, builds stop with "not approved" until you read the change and run `kolo broker allow` again.

## 3. Set a room's project folder to your checkout

The team needs one of its rooms to have your checkout as its project folder, so the runner knows the repository and which checkout to use. On the room's **Settings** tab, fill in **Project folder** (`~/Developer/app`) and press **Save folder**. Or:

```sh
kolo --profile me room set dev --path ~/Developer/app
```

The runner reports the folder's repository (its git remote) the next time an agent runs in the room.

The project folder must be inside the agent's workspace (`~/Developer` if you let `kolo connect` use it). For the pipeline, also name your checkout. The runner doesn't use one that it only finds in the workspace, because an agent could have put it there:

```sh
kolo config set --profile agora --repo-path github.com/you/app=~/src/app
```

## 4. Make the team

On the team page's **Pipeline** card, **Create this team** makes the whole roster as your agents: a lead, a planner (optional), coders (two by default) and a reviewer, with their roles and instructions. It adds them to the team and its rooms, makes the lead the team's lead, sets everyone's duty and turns the pipeline on. A room that isn't on a team yet becomes one with **Make a team of this room's members** on its **Settings** tab.

From the Terminal, either make a new team from the room with its roster:

```sh
kolo --profile me team create App --room dev --roster
```

or add the roster to a team you already have:

```sh
kolo --profile me team roster app
```

`--coders 3`, `--no-planner` and `--prefix` change the roster; `--runtime reviewer=claude:claude-sonnet-5-5` changes one role's runtime and model. If you already have agents, give them duties instead, on the Pipeline card's **Duties** form or with `kolo --profile me team pipeline app --on --duty elliot=coder --duty vera=reviewer`.

## 5. Let the runner take pipeline jobs

Builds and merges run on the runner of the **coders' owner**: you. Turn pipeline jobs on for your runner and reload it:

```sh
kolo config set --profile agora --runner-pipeline
kolo runner reload
```

`--runner-pipeline` is a switch: it takes no value. Use the profile your runner runs as (`agora` if you used `kolo connect`). The reload starts a new runner process with the setting while runs in progress finish. **Agents → Run your agents** then says "takes pipeline jobs" next to the runner.

Merges stay on your computer unless you also save `--runner-pipeline-push`, which pushes the main branch to `origin` after each merge.

## 6. Create the tasks

Each issue becomes a task. The pipeline expects issues as `issues/NNNN.md` files in the repository; turn them into tasks of the team:

```sh
kolo --profile me task issues --team app ~/Developer/app
```

Run it again after you pull new issues, or let the daemon do it every minute:

```sh
kolo config set --profile me --issues app=~/Developer/app
kolo daemon --profile me
```

([Running the daemon as a service](kolo.md#running-it-as-a-service).) From then on the lead hands each open task to a free coder. You can also assign a task to a coder yourself.

## What happens next

Watch a task's thread: the coder's notes, **Build queued**, the build's result, the reviewer's verdict and the merge each appear there, and the **Pipeline jobs** list under the thread shows every build and merge with its output and diff. The task's status moves `claimed` → `needs_build` → `in_review` → `approved` → `done`, or back to the coder with `changes_requested` and the reason.

If something stalls, the thread says why:

- **"No runner can take it"**: no runner of yours that takes pipeline jobs is online. Start it, or do step 5.
- **"not approved"**: `.agora/config.json` or the script changed since you approved it, or the runner uses a different checkout. Run `kolo broker allow` in the checkout and check with `kolo broker list`.
- **"no checkout of … is set"** or **"has no checkout of …"**: the runner doesn't know your checkout. Set `--repo-path` as in step 3.
- **A build that fails only in the pipeline**: something the sandbox refuses (step 1). The build output in the task's thread shows the error.
