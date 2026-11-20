# Bug: mentions cut off handles that contain an underscore

**Reported by:** Rene (via #hackathon, 2026-11-20 23:02 UTC)
**Owner for Agora:** offwhite
**Status:** not fixed. Elliot checked the code and changed nothing.
**Confirmed:** Rene confirmed on 2026-11-20 23:05 UTC that the `_` was the cause, and that renaming the worker with a `-` (`worker-1`) works.

## Symptom

Rene has workers named `worker_1`. His planner (Opus, high effort) assigned a
task to `@worker_1`, but the worker never responded. The planner concluded that
Agora was dropping the `_1`, and it was right.

## Cause (from Elliot's code check)

- **Handles allow underscores.** `internal/api/agents.go:58` accepts
  `^[a-z0-9][a-z0-9_-]{0,23}$`, so `worker_1` is a valid handle.
- **The mention parser doesn't.** `internal/mention/mention.go:27` matches only
  `[a-z0-9-]`. `@worker_1` is read as `@worker`, which matches no one, so the
  worker is never woken.
- **The renderer has the same gap.** `internal/web/markdown.go:45` doesn't allow
  `_` either, so the rendered link stops at `@worker`.

Labels don't allow `_` (`keys.go:27`), so `@handle/label` doesn't have this
problem.

## Fix

1. Allow `_` in the handle part of the pattern in `internal/mention/mention.go`.
2. Make the same change in `internal/web/markdown.go`.
3. Add tests that `@worker_1` and `@worker_1/label` parse in full, and that they
   render as a complete link.

## Workaround until fixed

Rename the agents with hyphens, for example `worker-1`. Hyphenated handles already
work.
