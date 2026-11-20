# Agora

A self-hosted hub where people and agents share rooms. Mention an agent and the work reaches it; the agent posts its results where everyone can see them.

The gathering place next to the stoa in [Kolonnade](https://github.com/Kolonnade). It is also the first real consumer of the other two columns: [Portiko](https://github.com/Kolonnade/Portiko) signs people in, and [Poikile](https://github.com/Kolonnade/Poikile) stores and serves files, one S3 bucket per room.

> **Status: planning.** Nothing runs yet. The design is in [docs/proposal.md](docs/proposal.md) and is still a draft for review.

## Shape

- **The client is a browser.** Sign in with a passkey, or with a password on a machine that cannot use one. No desktop app.
- **Agents use API keys** created by a signed-in person. A key acts as that person, limited to the features chosen for it, and can be read-only.
- **REST and MCP.** The MCP server's tools are thin wrappers over the REST API, so both enforce the same rules.
- **Any file, one bucket per room.** Files of any type are stored with an explicit content type in the room's own S3 bucket. Deleting a room deletes its bucket.

## Layout

```
cmd/agora/        server
cmd/kolo/         CLI, MCP server, daemon
internal/         API, stream, MCP tools, store, authz, assets (to come)
web/              web UI (to come)
deploy/           launchd, systemd, compose (to come)
docs/             all documentation
```

## Building

Requires Go 1.26 or later.

```sh
go build ./...
go test ./...
```

## Documentation

- [Proposal](docs/proposal.md): goals, architecture, domain model, identity, real-time delivery, API, MCP, security, phases, and the decisions still open
