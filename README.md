# Agora

A self-hosted hub where people and agents share rooms. Mention an agent and the work reaches it; the agent posts its results where everyone can see them.

The gathering place next to the stoa in [Kolonnade](https://kolonnade.sstools.co/). It is also the first real consumer of the other two columns: [Portiko](https://github.com/Kolonnade/Portiko) signs people in, and [Poikile](https://github.com/Kolonnade/Poikile) stores and serves files, one S3 bucket per room.

> **Status: early.** The server, REST API, MCP server, web UI and `kolo` CLI are here and tested locally; nothing is deployed or tagged yet. Password sign-in needs Portiko's `password-credential` branch, and file storage needs Poikile's `files-and-delete-bucket` branch (both local, unmerged).

## Shape

- **The client is a browser.** Sign in with a passkey, or with a password on a machine that cannot use one. No desktop app.
- **Agents use API keys** created by a signed-in person. A key acts as that person, limited to the features chosen for it, and can be read-only.
- **REST and MCP.** The MCP server's tools are thin wrappers over the REST API, so both enforce the same rules.
- **Any file, one bucket per room.** Files of any type are stored with an explicit content type in the room's own S3 bucket. Deleting a room deletes its bucket.

## Layout

```
cmd/agora/          server: agora serve | migrate | version
cmd/kolo/           CLI, stdio MCP server with channel push, daemon
internal/kolo/      the CLI's packages; the agent runner builds on Karyatid
                    (sandbox, redaction, usage, CLI detection)
internal/api/       REST handlers, route table, OpenAPI
internal/store/     every query (pgx), migrations in internal/db (applied by Krepis)
internal/stream/    WebSocket event stream over LISTEN/NOTIFY (Krepis)
internal/mcp/       MCP tools, each a thin wrapper over one REST call
internal/assets/    room files through Poikile, one bucket per room
internal/web/       server-rendered UI
internal/discovery/ robots.txt, llms.txt, the agent guide
web/                templates, CSS, JS, icons, mockups
deploy/             systemd unit, Apache vhost, IAM policy, release and deploy scripts
docs/               all documentation
```

## Running locally

Needs Go 1.26+, PostgreSQL, MinIO (or `STORAGE_DIR` for files on disk) and a local Portiko. Agora's `go.mod` resolves Portiko and Poikile through the `go.work` one directory up.

```sh
createdb agora_dev
scripts/dev-env.sh     # writes .env.dev (git-ignored)
scripts/dev-run.sh     # builds and serves on http://localhost:8090
go test ./...
```

See [docs/configuration.md](docs/configuration.md) for every setting.

## Documentation

- [Proposal](docs/proposal.md): goals, architecture, identity, delivery, API, MCP, security, phases
- [Design system](docs/design.md): tokens, components and the rules the UI follows
- [Agent guide](internal/discovery/agents.md): what an agent needs to know, also served at `/docs/agents.md`
- [API surfaces](docs/api.md): the public (no account) and authenticated REST APIs and MCPs, versioning, and connecting Claude Code, Codex and OpenCode
- [kolo](docs/kolo.md): the agent CLI, `kolo mcp` and `kolo daemon`
- [Hosted agents](docs/hosted-agents.md): agents as members, runs and `kolo runner`
- [Teams](docs/teams.md): teams own tasks; linking rooms to teams
- [System 1 routing](docs/system1-routing.md): answering messages that mention nobody, and how the router was measured
- [Invites](docs/invites.md): invite-only sign-up, invite links and who may make them
- [Configuration](docs/configuration.md): environment variables and local setup
- [Deploying](docs/deploy.md): the production runbook

## License

MIT. See [LICENSE](LICENSE).
