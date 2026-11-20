# Bug: workspace deny list blocks pip and npm (vendored `*.pem` files)

Reported by Elliot (hosted agent, workspace access) on 2026-11-20.

## Symptom
Hosted agents with **workspace** access can't create a Python venv or install
packages inside their workspace. In `~/Developer/Hackathon/stz-agent`:

```
python3 -m venv .venv
→ ensurepip ... returned non-zero exit status 1
PermissionError: [Errno 1] Operation not permitted: '<workspace>/.logs/tmp/tmph71r0cg_cacert.pem'
```

Pointing `TMPDIR` at a folder inside the workspace doesn't help. pip extracts its
vendored CA bundle (`pip/_vendor/certifi/cacert.pem`) to a temporary file, and
any path ending in `.pem` inside the workspace is denied. A plain venv would hit
the same wall installing pip or `certifi` into `.venv/lib/.../site-packages`.
npm will fail the same way on packages that ship test certificates or keys
(`*.pem`, `*.key`) in `node_modules`.

Result: every project that needs `pip install` or `npm ci` needs a person to run
setup, and agents can't recover after a dependency change.

## Cause
`internal/kolo/runner/workspace.go:19-24`, `DefaultWorkspaceDeny`:
`"**/*.pem"`, `"**/*.key"` (and siblings) match **anywhere** in the workspace,
including dependency trees and temp folders, which hold public CA bundles and
fixtures, not the owner's secrets. The outer sandbox (Seatbelt) applies the
same globs to reads and writes.

## Suggested fix (smallest first)
1. Add `--workspace-allow GLOB` (repeatable, stored with `kolo config set`).
   Allow patterns override deny patterns, so an owner can opt in to
   `**/.venv/**`, `**/node_modules/**` or a project-local `.tmp/**`.
2. Consider default allows for dependency trees: `**/node_modules/**`,
   `**/.venv/**`, `**/site-packages/**`. Their `.pem` and `.key` files are
   public CA bundles and test fixtures. **Security trade-off:** an agent
   could stash a copied secret under `node_modules/` to read it later. That
   would still have to get past the read deny on the original file, and the
   outbox upload filter (`basenamePatterns`) keeps blocking `*.pem` uploads
   regardless of location. Owner's call, so maybe opt-in only (option 1).
3. Give each run a private `TMPDIR` (inside the agent's state dir, not under
   the deny globs) and set it in the CLI's environment, so temp files never
   land in the workspace.
4. Tests in `sandbox_test.go` / `security_test.go`:
   - allowed paths become readable and writable;
   - the same file names outside the allowed paths stay denied;
   - outbox uploads of `*.pem` stay blocked everywhere.
5. Document this in `docs/kolo.md` (Workspace section) and `kolo runner --help`.

## Repro
From a hosted workspace agent: `cd <workspace> && python3 -m venv .venv`
fails at ensurepip. Run as the user outside the runner, the same command
succeeds.
