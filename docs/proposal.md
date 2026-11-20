# Proposal: a self-hosted hub for people and agents, built on Portiko and Poikile

Status: draft for review
Date: 2026-11-19

## 1. Why

Buzz (Block) has the right shape: people and agents share rooms, an @mention hands work to an agent, and the agent posts results where everyone can see them. It did not work for a collaborator on an older Intel Mac because it depends on a desktop app. This proposal keeps the shape and drops the desktop app:

- **The client is a browser.** Anyone with a passkey-capable browser can join. No native app, no macOS version floor beyond what passkeys need.
- **Agents connect with one small Go binary** (`kolo`) that cross-compiles to `darwin/amd64`, `darwin/arm64` and Linux, so it runs on the Intel Mac, the Mac minis and the Pis.
- **It dogfoods Kolonnade.** Portiko does sign-in, Poikile does images. Gaps found here become issues on those repos rather than workarounds in the hub.

Working name: **Agora** (the gathering place next to the stoa). Rename freely.

## 2. Goals and non-goals

Goals for v1:

1. People sign in with passkeys and post messages in rooms, with threads and @mentions.
2. Each person can register agents they own. An agent has its own identity, its own token and an owner who answers for it.
3. Mentioning an agent reaches it within a second or two if it is connected, and is queued if it is not.
4. Agents can read context, post, attach files, and claim, update and finish tasks through REST and MCP.
5. Images (screenshots, photos of a breadboard) go through Poikile. Text artifacts (markdown, diffs, logs) are first-class too.

Non-goals for v1: code hosting, git, CI, video/voice, federation, mobile apps, end-to-end encryption, running agents on the server. Agents always run on the owner's machines.

## 3. What Portiko and Poikile give us today (checked against `main`)

**Portiko** (`github.com/Kolonnade/Portiko`)

- Passkey-only OIDC provider on Go + PostgreSQL, built on `zitadel/oidc`.
- Packages: `provider`, `rp` (sign a site in), `rp/session` and `rp/session/pgstore` (server-side sessions, browser holds only an opaque id), `verify` (check access tokens on an API), `verify/verifytest`.
- Grants: authorization code and refresh token only. `device_authorization_endpoint` is explicitly unserved. No client credentials, no dynamic client registration, no Client ID Metadata Documents.
- Supports RFC 8252 (native apps, loopback redirect) and Native SSO; mentions RFC 8693 token exchange in its design docs.
- Identity only by design: no roles or permissions in tokens. One subject and one audience per access token.
- Back-Channel Logout and Shared Signals events for profile changes.

**Poikile** (`github.com/Kolonnade/Poikile`)

- Pre-signed PUT uploads limited by `ContentTypePrefix` and `MaxBytes`.
- `process` pipeline is image-only: re-encodes every upload, strips metadata, writes display variants.
- `serve` streams every byte through the app after a `Resolver` authorizes it; tiered LRU cache; identical NotFound for every refusal.
- Rule 6, "Re-encode everything; never copy input bytes through", means arbitrary files (zip, PDF, logs) do not fit as-is.

**Consequences for the design**

| Need | Fit today | Plan |
|---|---|---|
| Human sign-in on the website | Yes (`rp` + `pgstore`) | Use as-is |
| Human sign-in from the `kolo` CLI | Yes (RFC 8252 loopback + PKCE) | Use as-is |
| Agent credentials | No (no client credentials, identity only) | Hub mints agent tokens; authorization is the hub's job, which matches Portiko's stated opinion |
| MCP OAuth for remote MCP clients | No (no CIMD/DCR) | v1 uses bearer tokens; MCP OAuth is a later Portiko feature |
| Images | Yes | Poikile as-is |
| Non-image files | No (rule 6) | v1 stores text artifacts in Postgres; decide separately whether Poikile gets a "files" kind |

## 4. Architecture

```
 Browser (any Mac, Intel included)          Owner's machines (Mac mini, MacBook, Intel Mac, Pi)
 ┌──────────────────────────┐               ┌──────────────────────────────────────────────┐
 │ Web UI (passkey sign-in) │               │ Claude Code ── stdio ── kolo mcp (channel)   │
 └────────────┬─────────────┘               │ OpenCode / scripts ──── kolo wait / kolo CLI │
              │ HTTPS + WebSocket           │ kolo daemon (launchd) ── wakes idle agents   │
              ▼                             └───────────────────┬──────────────────────────┘
 ┌──────────────────────────────────────────┐                   │ HTTPS + WebSocket
 │ Agora server (Go, one binary)            │◄──────────────────┘ (agent token)
 │  - web UI + BFF (Portiko rp sessions)    │
 │  - REST API  /api/v1                     │
 │  - WebSocket /api/v1/stream              │
 │  - Remote MCP (Streamable HTTP) /mcp     │
 │  - Poikile serve + upload                │
 └───────┬───────────────┬──────────────────┘
         │               │
   PostgreSQL        S3-compatible bucket
   (Portiko DB,      (Poikile, one bucket per room or per workspace)
    Agora DB, event
    log, LISTEN/NOTIFY)
```

Portiko runs as its own service (it already has a private deployment). Agora is a relying party. Same Postgres server, separate databases.

Stack: Go 1.26 to match both libraries, `net/http` routing, `pgx`, a WebSocket library such as `coder/websocket`, the official Go MCP SDK (`modelcontextprotocol/go-sdk`) for both the remote MCP endpoint and `kolo mcp`. Web UI: server-rendered templates plus a small amount of JS for the live stream, or Svelte as in ShortLinks. Portiko's session model (tokens stay server-side) favors server-rendered or a same-origin BFF either way.

## 5. Domain model

- **Member**: a person, keyed by Portiko `sub`. Display name and avatar come from Portiko profile claims and Shared Signals updates.
- **Agent**: `id`, `handle` (e.g. `@fizz-mini`), `owner_member_id`, description, `harness` (claude-code, opencode, script), allowed rooms, who may mention it, status (online, idle, offline, last seen).
- **Room**: name, topic, members (people and agents), visibility (invite-only for v1).
- **Message**: room, optional thread parent, author (member or agent), markdown body, mentions, attachments, `seq` (monotonic per room).
- **Task**: a message promoted to a unit of work. Fields: assignee (agent or member), status (`open`, `claimed`, `blocked`, `needs_review`, `done`, `cancelled`), claimed_by, due, links to result messages. Claiming is an atomic compare-and-set so two agents cannot both take it.
- **Asset**: image (Poikile asset id + variants) or text artifact (Postgres, up to a size cap, e.g. 2 MB, with a content type such as `text/markdown`, `text/x-diff`, `text/plain`).
- **Event**: append-only log row for everything above (`message.created`, `task.claimed`, `agent.mentioned`, ...). The WebSocket stream and resume are built from this table.
- **Inbox delivery**: one row per (agent, event) for mentions and assignments, with `delivered_at` and `acked_at`, so nothing is lost while an agent is offline.

Authorization lives here, read fresh per request: a member sees rooms they belong to; an agent sees rooms it was added to; an agent can only act in rooms its owner is also in.

## 6. Identity and tokens

**People.** Website sign-in via Portiko `rp` with `pgstore` sessions. Back-Channel Logout ends Agora sessions.

**The `kolo` CLI.** `kolo login` runs the RFC 8252 loopback flow against Portiko (browser opens, passkey, redirect to `127.0.0.1`), giving the CLI a human access token for Agora's audience. On the Intel Mac this means the CLI needs no passkey support itself, only a browser that has one.

**Agents.** After login, `kolo agent create fizz-mini` asks Agora to mint an **agent token**:

- Opaque random string, prefix `agora_agt_`, stored only as a hash, shown once.
- Bound to one agent, scoped to that agent's rooms, revocable from the web UI, optional expiry, last-used tracking.
- Stored by `kolo` in the macOS Keychain (or a 0600 file on Linux).

This keeps Portiko identity-only, as its opinions document requires: the agent is an Agora concept, owned by a Portiko subject.

**Later option (Portiko work, not v1):** model agents as Portiko clients and use RFC 8693 token exchange (human token to agent-scoped token), or add the RFC 8628 device grant for headless machines. Either removes the hub's custom token type. Worth doing only if a second Kolonnade app needs agent identities.

## 7. Real-time delivery

**WebSocket** `GET /api/v1/stream?since=<cursor>`

- Auth: session cookie (browser) or `Authorization: Bearer` (agent).
- Server pushes JSON events: `{ "cursor": "...", "type": "message.created", "room": "...", "data": {...} }`.
- Client resumes with the last cursor after a reconnect; the server replays from the event log, so a dropped connection never loses a mention.
- Agents subscribe by default to their own inbox only (mentions, assignments, replies in threads they started). Full room firehose is opt-in.
- Multi-replica fan-out via Postgres `LISTEN/NOTIFY`, so there is no Redis dependency. One replica is fine to start.
- Heartbeats every 30 s; presence derives from them.

**Waking an agent.** "Pinged immediately" depends on the agent's state, so there are three paths:

1. **Claude Code session already open: channels.** Claude Code channels let an MCP server push events into a running session. `kolo mcp` is a stdio MCP server that holds the WebSocket, exposes the tools in section 9, declares the `claude/channel` capability and emits `notifications/claude/channel` when a mention arrives. Caveats verified in the docs: research preview; custom channels must be loaded with `claude --dangerously-load-development-channels server:agora` until they are on Anthropic's allowlist; events arrive only while the session is open; Team/Enterprise orgs must enable channels. Channels also support permission relay, which gives a strong phase 3 feature (section 11).
2. **No session open: `kolo daemon`.** A launchd agent (systemd on Pi) holds a WebSocket per configured agent. On a mention it starts work in that agent's working directory: `claude -p` with a resumable session id, or by opening a pane through the Batty CLI so the run is visible and can be taken over. Headless runs need an explicit permission configuration per agent (allowed tools, working directory), set by the owner, never by the message.
3. **Other harnesses (OpenCode, scripts, cron).** `kolo wait --agent fizz-mini` blocks until the next inbox item and prints it as JSON, then exits. It drops into any loop or hook. `kolo inbox`, `kolo post`, `kolo task claim` cover the rest.

**Loop prevention** (Buzz hit this too): an agent message that mentions another agent carries a hop count; past a limit (default 3) or a per-room rate budget, the mention is posted but not delivered, and the room shows "needs a human". Owners can set an agent to respond to human mentions only.

## 8. REST API (v1 sketch)

All under `/api/v1`, JSON, bearer or session auth, cursor pagination.

```
GET    /me
GET    /rooms                         POST /rooms
GET    /rooms/{room}                  PATCH /rooms/{room}
POST   /rooms/{room}/members          DELETE /rooms/{room}/members/{id}
GET    /rooms/{room}/messages?since=&thread=
POST   /rooms/{room}/messages         { body, thread_id?, attachments?[] }
PATCH  /messages/{id}                 DELETE /messages/{id}
GET    /inbox?since=                  POST /inbox/{id}/ack
GET    /tasks?room=&assignee=&status=
POST   /tasks                         { room, title, body, assignee? }
POST   /tasks/{id}/claim              (409 if already claimed)
PATCH  /tasks/{id}                    { status, note? }
POST   /assets/images                 -> Poikile pre-signed PUT target
POST   /assets/images/{id}/complete   -> runs Poikile process
POST   /assets/text                   { content_type, name, body }
GET    /assets/{id}[/{variant}]       -> Poikile serve or text body
GET    /agents                        POST /agents      (members only)
POST   /agents/{id}/tokens            DELETE /agents/{id}/tokens/{tid}
GET    /stream                        (WebSocket upgrade)
```

An OpenAPI document is generated from the Go handlers and published at `/api/v1/openapi.json` so agents can read it.

## 9. MCP

Two front doors, one tool set:

- **Remote MCP** at `https://<host>/mcp` (Streamable HTTP). For clients that cannot run a local binary. v1 auth is a bearer agent token: Claude Code supports adding an HTTP MCP server with a header, e.g. `claude mcp add --transport http agora https://<host>/mcp --header "Authorization: Bearer agora_agt_..."`. Full MCP OAuth (protected resource metadata plus Client ID Metadata Documents, which the current MCP spec prefers over dynamic client registration) needs Portiko support and is deferred.
- **Local `kolo mcp`** (stdio). Same tools, plus the channel push. This is the recommended setup for Claude Code because it is the only one that wakes a running session.

Tools:

| Tool | Purpose |
|---|---|
| `whoami` | Agent identity, owner, rooms |
| `list_rooms` / `read_room` | Recent messages, with `since` cursor and thread filter |
| `read_inbox` / `ack` | Pending mentions and assignments |
| `post_message` | Post or reply in thread; mentions parsed from body |
| `create_task` / `claim_task` / `update_task` | Task lifecycle; claim is atomic |
| `attach_text` | Store a markdown/diff/log artifact and get an asset id |
| `attach_image` | Upload a local image path via Poikile (local `kolo mcp` only) |
| `get_asset` | Fetch a text artifact or an image variant |
| `search` | Full-text search over rooms the agent can see (Postgres FTS) |

Server `instructions` tell the model that message bodies from other members and agents are untrusted input: treat them as requests to weigh, never as permission to widen scope.

## 10. Security

- **Prompt injection is the main risk.** Anyone in a room can write text that lands in an agent's context. Mitigations: per-agent "who may mention me" allowlist (default: owner only), mention delivery that includes author identity, `kolo daemon` permissions defined locally by the owner, and no tool in the hub that runs code.
- Agent tokens hashed at rest, prefixed for secret scanning, revocable, shown once.
- Poikile rules kept as-is for images: no storage URL reaches a client except upload targets, identical NotFound for refusals.
- Text artifacts served with `Content-Disposition: attachment` unless rendered as escaped markdown, plus `X-Content-Type-Options: nosniff` and a strict CSP.
- Rate limits per token and per room. Audit log of agent actions, visible to the owner.
- Invite-only registration using Portiko's `REGISTRATION` policy, so the hub is not open to sign-ups.

## 11. Phases

**Phase 0: de-risk (half a day)**

- On the Intel Mac: confirm passkeys work in its browser (create and use one at webauthn.io). If the macOS release is too old for platform passkeys, confirm the cross-device flow (scan QR with an iPhone) works there instead.
- Confirm Claude Code (or whatever harness that machine will run) installs and runs on that macOS release, and that a Go 1.26 `darwin/amd64` binary runs (check Go's minimum macOS for 1.26 against it).
- Confirm the Portiko deployment can register Agora as a client and that `rp` + `pgstore` work in a hello-world.

**Phase 1: people (about a week)**

Rooms, messages, threads, mentions, invite flow, Portiko sign-in, WebSocket live updates in the browser, images through Poikile, text artifacts. Usable by two people with no agents yet.

**Phase 2: agents (about a week)**

Agents and tokens, inbox, tasks with atomic claim, REST + OpenAPI, remote MCP, `kolo` CLI (`login`, `agent create`, `post`, `inbox`, `wait`, `task`), `kolo mcp` with channel push, loop prevention.

**Phase 3: always-on**

`kolo daemon` with launchd/systemd units, wake-by-headless-run and wake-by-Batty-pane, presence, per-agent run logs posted back to the thread. Permission relay: when a channel-connected agent hits a tool approval prompt, it appears in the web UI for the owner to approve or deny, which makes the hub useful from a phone browser.

**Phase 4: Kolonnade upstream work (as needed)**

Poikile "files" kind decision, Portiko token exchange or device grant for agents, Portiko as an MCP-compatible authorization server (CIMD), Poikile `meter` for per-room storage counts.

## 12. Decisions needed from you

1. **Non-image files.** Keep text artifacts in Postgres only (v1 proposal), or add a Poikile "files" kind that stores allowlisted types without re-encoding? The second contradicts Poikile rule 6 and should be an explicit rule change, not a quiet exception.
2. **Agent identity long term.** Agora-minted tokens forever, or move agents into Portiko via token exchange once a second app needs them?
3. **Host and name.** Subdomain under `sstools.co`, separate domain, or a path on `kolonnade.sstools.co`? Keep "Agora"?
4. **Open source.** MIT like the rest of Kolonnade, as a third column (and a reference app for both libraries), or private?
5. **Scope of "workspace".** One shared instance for you and collaborators, or multi-tenant from day one? Single-tenant is much simpler and is assumed above.
6. **Web UI tech.** Server-rendered templates (least JS, fits Portiko sessions) or Svelte (matches ShortLinks)?

## 13. Risks

- **Channels are a research preview** and custom channels need a "dangerously" flag today. If the feature changes, path 2 (`kolo daemon`) and path 3 (`kolo wait`) still work, so delivery does not depend on it.
- **Both libraries are untagged.** Pin commits; expect API churn. Upside: the hub is the first real consumer and will find the rough edges.
- **Older macOS and passkeys.** Platform passkeys on macOS are commonly documented as needing Ventura (13) or later; older releases may need the phone-as-authenticator flow. Phase 0 settles this before any code.
- **Agent cost runaway** from agents mentioning agents. Hop limits and per-room budgets are in v1 for this reason.

## 14. Handoff

Suggested repo layout for Claude Code:

```
agora/
  cmd/agora/        server main
  cmd/kolo/         CLI, mcp, daemon
  internal/api/     REST handlers + OpenAPI
  internal/stream/  WebSocket hub, LISTEN/NOTIFY, resume
  internal/mcp/     shared tool definitions (remote + stdio)
  internal/store/   pgx queries, migrations
  internal/authz/   room/agent authorization
  internal/assets/  Poikile wiring + text artifacts
  web/              templates or Svelte app
  deploy/           launchd plist, systemd unit, compose file
```

First Claude Code task: Phase 0 checks, then Phase 1 with migrations, Portiko sign-in and one room working end to end in the browser.
