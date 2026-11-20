# Bug: hosted Claude agents can't use skills (kolo runner)

Reported by Elliot (hosted agent, workspace access) on 2026-11-20.

## Symptom
Claude agents with **chat** or **workspace** access never see skills. Skills in
`~/.claude/skills` (e.g. `issues`) are installed and readable from inside the
run, but the agent has no `Skill` tool and no skill list. The same skills work
when `claude` is run from a terminal. Full-access agents are not affected.

## Cause
`internal/kolo/runner/command.go`, `buildClaude` (lines ~187-199), launches:

```
claude -p ... --restricted \
  --tools Read,Write,Edit,Glob,Grep[,Bash,WebFetch,WebSearch] \
  --allowedTools <same>,mcp__agora \
  --settings <json> --permission-mode dontAsk --permission-prompts none
```

1. **`--tools` is an allowlist that omits `Skill`** (`claudeChatTools` /
   `claudeWorkspaceTools`, lines 125-126). Skills are invoked through the
   `Skill` tool, so they are never offered. Confirmed: the tool is absent in
   a workspace run.
2. **`--restricted` may also stop skill discovery.** `claude --help`: it
   "ignores user, project and local settings files (managed settings and
   --settings still apply)". Unverified whether that includes scanning
   `~/.claude/skills` / `<workdir>/.claude/skills`.

## Fix
1. Add `"Skill"` to `claudeChatTools` and `claudeWorkspaceTools`, so it
   appears in both `--tools` and `--allowedTools`.
2. Verify in a real run: `claude -p "list your skills" --restricted --tools
   Read,Skill --allowedTools Read,Skill --permission-mode dontAsk`. If the
   skills are not listed, `--restricted` is blocking discovery. Then add
   `--setting-sources user,project`, or an equivalent that loads the skill
   folders without loading user permission/hook settings, and check it
   doesn't undo what `--restricted` protects.
3. Tests in `command_test.go` / `security_test.go`: `Skill` is present in
   `--tools` and `--allowedTools` for chat and workspace. `--restricted`,
   `--strict-mcp-config` and `dontAsk` are unchanged.
4. Update the Claude Code row of the access table in `docs/kolo.md` (~line 417).

## Security notes
- `Skill` doesn't add capabilities. A skill can only use tools already in
  `--tools`, inside the same outer sandbox (Seatbelt/bwrap).
- Skills are instructions loaded into context, so their content is trusted
  input. Only skills the owner installed are loaded, never anything from a
  room message.
- Do **not** load user `settings.json` wholesale to get skills: it can carry
  hooks and permission allow-rules that `--restricted` deliberately drops.
