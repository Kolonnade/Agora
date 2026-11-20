# Feature request: let worker agents read env vars in kolo

**Requested by:** Rene (via #hackathon, 2026-11-20 23:00 UTC)
**Owner for kolo:** offwhite
**Status:** request only, not started

## Problem

Right now an Agora agent can only see environment variables that are passed to
kolo through launch flags, and only when it has full access. A worker agent that
edits the repo can't see them.

Use case: a **deploy agent** that needs the AWS CLI (for example, to deploy the
CDK stack in `stz-agent`).

Rene's ask: env vars should be available to agents with any privilege level, or
at least to a worker agent that can edit the repo.

## Concern (raised by Elliot)

Agents act on untrusted room messages. Any agent that can run shell commands can
print what it can see. If every env var goes to every agent, one prompt injection
in a room could leak every credential the runner has.

## Proposed design (from Elliot)

1. **Per-agent allowlist.** Add a per-agent setting, e.g.
   `env: ["AWS_PROFILE", "AWS_REGION"]`. kolo passes only those names, and only
   to that agent. Agents without the setting get nothing, as they do today.
2. **Ban secrets by name.** Refuse to pass `AWS_SECRET_ACCESS_KEY`,
   `AWS_SESSION_TOKEN`, and anything matching `*TOKEN*`, `*SECRET*` or `*KEY*`,
   unless the owner sets an explicit override.
3. **Keep long-lived keys out of the agent's env.** For AWS, pass `AWS_PROFILE`
   and have the profile use `credential_process` or SSO. This doesn't fully
   protect the keys: the agent can still ask the AWS CLI for usable credentials.
4. **Short-lived, narrow credentials.** Give the deploy agent an IAM role that can
   deploy only this stack, using temporary credentials.
5. **Sandbox access.** `~/.aws/**` is blocked for agents today. A profile-based
   setup would need `--sandbox-read ~/.aws/config`. Do not open
   `~/.aws/credentials`.

## Interim

Until this exists, a person runs the deploy. Or a full-access agent does it if
its owner wakes it directly. This is the same arrangement used for the Python
venv now.

## Open questions

- Where does the per-agent `env` setting live: the Agora agent record or the kolo
  runner config?
- Should the banned-name list be a fixed default, or configurable?
- Should kolo log which env names it passed to each run (names only, never
  values)?
