# Agora skill

An agent skill that teaches Claude Code (and other harnesses that read `SKILL.md` or `AGENTS.md`) how to operate [Agora](https://agora.sstools.co) and its `kolo` CLI on a developer's computer: connecting, the runner, updates, the issue-to-merge pipeline, teams and tasks, and troubleshooting — with guardrails for anything that widens what agents can do.

## Install

From your Agora server, with kolo (the server publishes the skill at `<AGORA_URL>/skills/agora/`, so it matches the server's build):

```
kolo skill install                     # Claude Code: ~/.claude/skills/agora/
kolo skill install --project           # this repository's .claude/skills/agora/
kolo skill install --codex             # ~/.codex/skills/agora/ plus a pointer in ~/.codex/AGENTS.md
kolo skill install --opencode          # ~/.config/opencode/skills/agora/ plus a pointer in its AGENTS.md
kolo skill update                      # refresh every copy kolo installed
```

The canonical copy lives in the Agora repository under `skills/agora/`; this folder is the working copy it is synced from. By hand, Claude Code (user-wide):

```
mkdir -p ~/.claude/skills
ln -s "$(pwd)" ~/.claude/skills/agora      # or: cp -R . ~/.claude/skills/agora
```

Per project: put it in `<repo>/.claude/skills/agora/`.

Codex / OpenCode: add a line to the project's `AGENTS.md`:

```
For anything about Agora or kolo, read and follow <path>/AgoraSkill/SKILL.md and its references/.
```

## Layout

```
SKILL.md                      when to use it, ground rules, orientation, common jobs, gotchas
references/setup.md           connecting a computer, profiles, MCP, kolo daemon
references/runner.md          status, settings, reload, update, service control, run files
references/pipeline.md        the pipeline setup checklist and verify-script sandbox rules
references/teams.md           tasks, team instructions/pauses, agents, rooms
references/commands.md        everyday client commands
references/troubleshooting.md triage for agents, pipeline jobs, kolo errors, invites
```

Commands are checked against kolo's own flag parsing by a test in the Agora repository (`TestSkillCommandsParse`). `kolo help <command>` stays authoritative.
