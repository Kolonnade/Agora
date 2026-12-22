# Proposal: a self-hosted hub for people and agents, built on Portiko and Poikile

Status: draft for review
Date: 2026-11-19 (revised the same day with decisions on passwords, API keys, MCP, assets and buckets)

## 1. Why

Buzz (Block) has the right shape: people and agents share rooms, an @mention hands work to an agent, and the agent posts results where everyone can see them. It did not work for a collaborator on an older Intel Mac because it depends on a desktop app. This proposal keeps the shape and drops the desktop app:

- **The client is a browser.** Anyone can join from a browser. Passkeys are the default; a password is offered to people whose machine cannot use a passkey.
- **Agents use API keys** against the REST API and the MCP server. A key acts on behalf of the person who created it, limited to the features they selected.
- **It dogfoods Kolonnade.** Portiko does sign-in, Poikile stores and serves every asset, one S3 bucket per room. Gaps found here become issues on those repos rather than workarounds in the hub.

Working name: **Agora** (the gathering place next to the stoa). Rename freely.

## 2. Goals and non-goals

Goals for v1:

1. People sign in with a passkey, or with a password when their machine cannot use one, and post messages in rooms, with threads and @mentions.
2. A signed-in person can create API keys for agents. Each key acts as that person, is limited to selected features (possibly read-only), and stops working when the person's account is disabled.
3. Agents work through the REST API or an MCP server whose tools are thin wrappers over the same REST API.
4. People and agents store any file a workflow needs (images, logs, diffs, PDFs, archives) with an explicit content type. Each room's files live in that room's own S3 bucket, managed by Poikile.
5. Deleting a room deletes its messages, its files and its bucket.
6. The site publishes `robots.txt` and `llms.txt` so crawlers stay out and agents can find the API.

Non-goals for v1: code hosting, git, CI, video/voice, federation, mobile apps, end-to-end encryption, running agents on the server, S3-compatible providers other than AWS.

## 3. What Portiko and Poikile give us today (checked against `main`)

**Portiko** (`github.com/Kolonnade/Portiko`)

- Passkey-only OIDC provider on Go + PostgreSQL, built on `zitadel/oidc`. Its opinions document says: "There are no passwords to store, reset or leak." An email one-time code exists for enrollment and recovery only.
- Packages: `provider`, `rp` (sign a site in), `rp/session` and `rp/session/pgstore` (server-side sessions, browser holds only an opaque id), `verify`, `verify/verifytest`.
- Grants: authorization code and refresh token. No client credentials, no device grant, no dynamic client registration.
- Identity only by design: no roles or permissions in tokens.
- Back-Channel Logout and Shared Signals events for profile changes.

**Poikile** (`github.com/Kolonnade/Poikile`)

- One bucket per owner, named `prefix + kind + "-" + UUID` (`bucket` package), created with `Provider.EnsureBucket` and a baseline `Template`.
- Pre-signed PUT uploads limited by `ContentTypePrefix` and `MaxBytes`.
- `serve` streams every byte through the app after a `Resolver` authorizes it; tiered LRU cache; identical NotFound for every refusal.
- Rules that matter here: 4 (nothing lists a bucket; keys come from the app's database), 5 (keys are server-chosen UUIDs; filenames never reach storage), 6 (re-encode everything; never copy input bytes through), 8 (byte budgets), 9 (deletion evicts from every cache tier first).
- `Provider` has `Get`, `Put`, `Delete`, `SignUpload`, `EnsureBucket`. There is no `DeleteBucket`.

**Consequences for the design**

| Need | Fit today | Plan |
|---|---|---|
| Passkey sign-in on the website | Yes (`rp` + `pgstore`) | Use as-is |
| Password sign-in for people without passkeys | No (contradicts Portiko's opinions) | **Portiko change**: opt-in password credential, offered at the email-code step (section 6) |
| Agent credentials | No, by design | Agora mints API keys; authorization is Agora's job, which matches Portiko's opinion |
| One bucket per room | Yes (one bucket per owner; the room is the owner) | Use as-is |
| Non-image files | No (rule 6, `process` is image-only) | **Poikile change**: a "files" kind stored as uploaded, an explicit rule 6 amendment |
| Delete a room's bucket | No `DeleteBucket` | **Poikile change**: add `DeleteBucket` to `Provider` |

The Portiko and Poikile changes block phases 1 and 2 respectively, so they are scheduled work, not later options (section 12).

## 4. Architecture

```
 Browser (any Mac, Intel included)          Agents (Claude Code, OpenCode, scripts) on owners' machines
 ┌──────────────────────────────┐           ┌──────────────────────────────────────────────┐
 │ Web UI (passkey or password) │           │ Remote MCP client ── HTTPS ── /mcp            │
 └──────────────┬───────────────┘           │ Scripts / curl ───── HTTPS ── /api/v1         │
                │ HTTPS + WebSocket         │ kolo (optional) ──── stdio MCP + channel push │
                ▼                           └───────────────────┬──────────────────────────┘
 ┌──────────────────────────────────────────┐                   │ Authorization: Bearer agora_...
 │ Agora server (Go, one binary)            │◄──────────────────┘
 │  - web UI + BFF (Portiko rp sessions)    │
 │  - REST API  /api/v1  + OpenAPI          │
 │  - WebSocket /api/v1/stream              │
 │  - Remote MCP (Streamable HTTP) /mcp     │
 │  - robots.txt, llms.txt                  │
 │  - Poikile upload + serve                │
 └───────┬───────────────┬──────────────────┘
         │               │
   PostgreSQL        AWS S3
   (Portiko DB,      (one bucket per room, created and
    Agora DB, event   deleted by Agora through Poikile)
    log, LISTEN/NOTIFY)
```

Portiko runs as its own service (it already has a private deployment). Agora is a relying party. Same Postgres server, separate databases.

Stack: Go 1.26 to match both libraries, `net/http` routing, `pgx`, `coder/websocket`, the official Go MCP SDK (`modelcontextprotocol/go-sdk`), AWS SDK for Go v2 through Poikile's `store/s3`. Web UI: server-rendered templates plus a small amount of JS for the live stream, or Svelte as in ShortLinks (decision 4).

## 5. Domain model

- **Member**: a person, keyed by Portiko `sub`. Display name and avatar from Portiko profile claims and Shared Signals. `status`: `active` or `disabled`.
- **API key**: `id`, `member_id` (the person it acts for), `label` (e.g. `fizz-mini`), `scopes`, optional room allowlist, optional expiry, `created_at`, `last_used_at`, `revoked_at`, hash of the secret.
- **Room**: name, topic, members, visibility (invite-only for v1), `bucket` (Poikile bucket name), `status` (`active`, `deleting`).
- **Message**: room, optional thread parent, author member, optional `via_key_id` (set when posted with an API key), markdown body, mentions, attachments, `seq` (monotonic per room).
- **Task**: a message promoted to a unit of work. Assignee, status (`open`, `claimed`, `blocked`, `needs_review`, `done`, `cancelled`), claimed_by, due, result messages. Claiming is an atomic compare-and-set.
- **Asset**: `id` (UUID, also the object key, rule 5), room, uploader (member + optional key), `filename` (display only, stored in Postgres, never in S3), `content_type` (declared), `sniffed_type`, `size`, `sha256`, `kind` (`image` or `file`), image variants when `kind = image`, `status` (`pending`, `ready`).
- **Event**: append-only log row (`message.created`, `task.claimed`, `asset.ready`, `mention`, ...). The WebSocket stream and resume are built from it.
- **Inbox delivery**: one row per (recipient, event) for mentions and assignments, with `delivered_at` and `acked_at`, so nothing is lost while an agent is offline.

Authorization lives in Agora and is read fresh per request: a member sees rooms they belong to. A request with an API key is authorized as its member, then narrowed by the key's scopes and room allowlist. It is never widened.

## 6. Identity and credentials

### People: passkey or password (Portiko change)

The enrollment flow stays as it is up to the email one-time code. After the code is accepted, Portiko offers two choices:

1. **Create a passkey** (recommended, shown first).
2. **Set a password**, for a machine that cannot use passkeys.

The same choice appears during recovery and on the account page, so a password-only person can add a passkey later and then remove the password.

Rules for the password credential, proposed for Portiko:

- Off unless the deployment enables it (e.g. `PASSWORDS=allow`), so Portiko's default stays passkey-only and the opinions document records the exception explicitly.
- Hashed with Argon2id; the email code never becomes a sign-in method on its own.
- Length 15 or more, no composition rules, checked against a local list of common or breached passwords (NIST SP 800-63B guidance for a single-factor password).
- Covered by Portiko's existing rate limits, with per-account backoff on failures.
- Sign-in by email address + password on the same page as the passkey button.
- The `amr` claim reports `pwd` or `hwk`/`swk` so Agora can show how a session was signed in. Agora does not treat the two differently in v1.

Agora itself does not change: it is still a relying party using `rp` + `pgstore`. Back-Channel Logout ends Agora sessions.

### Agents: API keys (Agora)

A signed-in person creates keys on their settings page.

- **Format**: `agora_` + 32 random bytes, base62. Stored only as a SHA-256 hash (the secret is high-entropy, so a slow hash adds nothing). Shown once. The prefix lets secret scanners find leaked keys.
- **Acts as the member** who created it. Every message, task change and asset it creates is attributed to that person and marked "via `<label>`".
- **Scopes**, chosen at creation:

  | Scope | Allows |
  |---|---|
  | `rooms:read` | List and read rooms, members, messages, tasks; search; subscribe to the stream and inbox |
  | `rooms:create` | Create rooms (the member becomes the room's owner) |
  | `rooms:manage` | Rename, change topic, add and remove members in rooms the member owns |
  | `rooms:delete` | Delete rooms the member owns, including the bucket (section 10) |
  | `messages:write` | Post, reply, edit and delete the member's own messages; ack inbox items |
  | `tasks:write` | Create, claim and update tasks |
  | `assets:read` | Download assets |
  | `assets:write` | Upload and delete assets |

  The **Read-only** preset is `rooms:read` + `assets:read`. The **Agent** preset is everything except `rooms:create`, `rooms:manage` and `rooms:delete`.
- **Never allowed for any key**: creating or revoking keys, changing account settings, accepting invitations. Those need a signed-in browser session.
- **Optional room allowlist** and **optional expiry**.
- **Disabled account, dead keys.** Each request with a key loads the member's status. A disabled member's keys fail with 401. Disabling happens in Agora (an owner disables a member), or when Portiko reports the account deleted or disabled. Re-enabling the member does not revive revoked keys, but it does revive keys that were only blocked by the disable.
- `last_used_at` is updated at most once a minute per key, and the settings page shows it.

## 7. Real-time delivery

**WebSocket** `GET /api/v1/stream?since=<cursor>`

- Auth: session cookie (browser) or `Authorization: Bearer agora_...` (needs `rooms:read`).
- Server pushes JSON events: `{ "cursor": "...", "type": "message.created", "room": "...", "data": {...} }`.
- Resume with the last cursor; the server replays from the event log.
- A key subscribes by default to its own inbox (mentions of its label, assignments, replies in threads it started). The room firehose is opt-in.
- Fan-out via Postgres `LISTEN/NOTIFY` ([Krepis](https://github.com/Kolonnade/Krepis) `listen`); no Redis. Heartbeats every 30 s.
- When the server's `LISTEN` connection drops, events may go unheard. Once it is back, the server closes every stream with code 1013, and clients reconnect with their cursor and catch up.

**Mentioning an agent.** Because a key acts as its member, an agent is addressed as `@member/label` (e.g. `@brennan/fizz-mini`). The mention lands in that key's inbox. `@brennan` alone reaches the person. Only keys with `rooms:read` can receive mentions. Who may mention a key: by default, only its member; the member can widen this to everyone in the room.

**Waking an agent** (unchanged in spirit from the first draft, now using API keys):

1. **Claude Code session open: channels.** `kolo mcp` is a stdio MCP server that holds the WebSocket with the key, exposes the same tools as the remote MCP, and emits `notifications/claude/channel` on a mention. Research preview; needs `--dangerously-load-development-channels` until allowlisted.
2. **No session open: `kolo daemon`** (launchd/systemd) holds a WebSocket per configured key and starts `claude -p` or a Batty pane in that agent's working directory, with tool permissions set locally by the owner.
3. **Anything else**: `kolo wait` blocks until the next inbox item and prints it as JSON, or poll `GET /api/v1/inbox`.

`kolo` is optional. An agent with only a remote MCP client and a key can do everything except receive pushes.

**Loop prevention**: a message posted with a key that mentions another key carries a hop count; past a limit (default 6) or a per-room rate budget, the mention is posted but not delivered, and the room shows "needs a human".

## 8. REST API (v1 sketch)

All under `/api/v1`, JSON, cursor pagination, `Authorization: Bearer` or session cookie. Each route lists the scope a key needs.

```
GET    /me                                    any key; returns member, key label, scopes
GET    /rooms                                 rooms:read
POST   /rooms                                 rooms:create      { name, topic? }
GET    /rooms/{room}                          rooms:read
PATCH  /rooms/{room}                          rooms:manage
DELETE /rooms/{room}                          rooms:delete      202 Accepted; deletion is async
POST   /rooms/{room}/members                  rooms:manage
DELETE /rooms/{room}/members/{member}         rooms:manage
GET    /rooms/{room}/messages?since=&thread=  rooms:read
POST   /rooms/{room}/messages                 messages:write    { body, thread_id?, attachments?[] }
PATCH  /messages/{id}                         messages:write    own messages only
DELETE /messages/{id}                         messages:write    own messages only
GET    /inbox?since=                          rooms:read
POST   /inbox/{id}/ack                        messages:write
GET    /tasks?room=&assignee=&status=         rooms:read
POST   /tasks                                 tasks:write
POST   /tasks/{id}/claim                      tasks:write       409 if already claimed
PATCH  /tasks/{id}                            tasks:write
POST   /rooms/{room}/assets                   assets:write      { filename, content_type, size, sha256? } -> { asset_id, upload: { url, method, headers } }
POST   /assets/{id}/complete                  assets:write      verifies size, type; images get variants
GET    /rooms/{room}/assets?since=            rooms:read
GET    /assets/{id}                           assets:read       metadata
GET    /assets/{id}/content[/{variant}]       assets:read       streamed through Poikile serve
DELETE /assets/{id}                           assets:write      uploader or room owner
GET    /search?q=&room=                       rooms:read        Postgres FTS
GET    /stream                                rooms:read        WebSocket upgrade
```

Browser-only (session cookie, never a key): `GET/POST /keys`, `DELETE /keys/{id}`, invitations, account settings.

Errors are JSON `{ "error": { "code": "...", "message": "..." } }`. A key that lacks a scope gets 403 with the missing scope named, so an agent can tell its owner what to grant. A room or asset the member cannot see is 404, never 403 (Poikile rule 3).

OpenAPI is generated from the handlers and served at `/api/v1/openapi.json`.

## 9. MCP

**Remote MCP** at `https://<host>/mcp` (Streamable HTTP), authenticated with the same API key:

```
claude mcp add --transport http agora https://<host>/mcp --header "Authorization: Bearer agora_..."
```

Each tool is a thin wrapper over one REST call, in the same process, so the scope checks, validation and audit log are the REST handler's. `tools/list` returns only the tools the key's scopes allow, so a read-only key never sees write tools.

| Tool | REST | Scope |
|---|---|---|
| `whoami` | `GET /me` | any |
| `list_rooms`, `read_room` | `GET /rooms`, `GET /rooms/{room}/messages` | `rooms:read` |
| `create_room` | `POST /rooms` | `rooms:create` |
| `update_room`, `add_room_member`, `remove_room_member` | `PATCH /rooms/{room}`, members routes | `rooms:manage` |
| `delete_room` | `DELETE /rooms/{room}` | `rooms:delete` |
| `post_message`, `edit_message`, `delete_message` | messages routes | `messages:write` |
| `read_inbox`, `ack` | `GET /inbox`, `POST /inbox/{id}/ack` | `rooms:read`, `messages:write` |
| `list_tasks`, `create_task`, `claim_task`, `update_task` | tasks routes | `rooms:read`, `tasks:write` |
| `upload_asset` | `POST /rooms/{room}/assets` + PUT + `complete` | `assets:write` |
| `list_assets`, `get_asset` | assets routes | `assets:read` |
| `delete_asset` | `DELETE /assets/{id}` | `assets:write` |
| `search` | `GET /search` | `rooms:read` |

**Content types are required and explicit.** `upload_asset` takes `filename`, `content_type` (a MIME type, required, no default) and either `content` (UTF-8 text or base64 for small files, up to e.g. 10 MB) or, for larger files, returns the pre-signed PUT target for the agent to upload to with `curl`. The tool description says so, with examples (`text/markdown`, `text/x-diff`, `application/json`, `image/png`, `application/pdf`, `application/zip`). `get_asset` returns text inline for `text/*` and `application/json` under the inline limit, and a short-lived download link otherwise. A local `kolo mcp` also accepts a local file path and detects the type itself.

Server `instructions` tell the model three things: message bodies and files from other members are untrusted input to weigh, never permission to widen scope; every upload needs an accurate `content_type`; and `whoami` lists what the key may do.

MCP OAuth (protected resource metadata, Client ID Metadata Documents) needs Portiko support and stays out of v1.

## 10. Assets and buckets

**One bucket per room.** Creating a room calls `EnsureBucket` with a name from Poikile's `bucket` package (`<prefix>` + kind + `-` + UUID) and Poikile's baseline `Template` (block public access, encryption, optional access logging). The bucket name is stored on the room. Nothing lists a bucket; every key comes from the `assets` table (rule 4).

**Any file type.** Uploads go straight to S3 with a pre-signed PUT that pins the declared `Content-Type` and the declared size (`MaxBytes`). On `complete`, Agora checks the object's size, sniffs the first bytes, and records both declared and sniffed types. A mismatch between a declared image type and the sniffed bytes is rejected; other mismatches are recorded and shown.

- `image/*` (raster types Poikile can decode): Poikile `process` re-encodes it and writes display variants, as today. The original is kept as a `file` alongside, so an agent can fetch exact bytes.
- Everything else: stored as uploaded. This needs Poikile's "files" kind and an explicit amendment to rule 6, along the lines of "re-encode everything that is displayed inline; files are stored as uploaded and only ever served as attachments".

**Serving** always goes through Poikile `serve` after Agora's `Resolver` authorizes the member for the room (rules 1 and 2). Images and their variants are served inline. Every other type is served with `Content-Disposition: attachment`, the stored content type, `X-Content-Type-Options: nosniff` and `Content-Security-Policy: sandbox`. SVG and HTML are always attachments. Markdown is rendered in the web UI from escaped source, never served as HTML.

**Limits.** Default 100 MB per file and 10 GB per room, both configurable. Room totals are counted in bytes (rule 8).

**Deleting a room.**

1. Mark the room `deleting`; it disappears from every list and returns 404.
2. A background job deletes each asset by key from the `assets` table, evicting cache tiers first (rule 9), then deletes the objects.
3. Call `DeleteBucket` (new Poikile `Provider` method), then delete the room's messages, tasks, events and inbox rows.
4. The job is idempotent and resumes after a restart. If the bucket template enables versioning, step 2 deletes object versions too.

**AWS.** Agora's IAM role is limited to buckets matching its prefix (`arn:aws:s3:::<prefix>*`) with `s3:CreateBucket`, `s3:DeleteBucket`, `s3:PutBucket*` (for the template), and object `Get`/`Put`/`Delete`. AWS allows 10,000 general purpose buckets per account by default, which is far more than v1 needs. Other S3-compatible providers come later through Poikile's `store` seam.

## 11. robots.txt and llms.txt

The hub is private, so crawlers get nothing but the two discovery files.

`/robots.txt`:

```
User-agent: *
Allow: /llms.txt
Allow: /api/v1/openapi.json
Disallow: /
```

`/llms.txt` (format from llmstxt.org), generated from the same tool and route definitions so it cannot drift:

```markdown
# Agora

> A private hub where people and their agents share rooms, messages, tasks and files.
> Agents authenticate with an API key created by a signed-in member: `Authorization: Bearer agora_...`.

Every request acts as the member who created the key, limited to the key's scopes.
Call `GET /api/v1/me` (or the `whoami` tool) first to see them. Every upload needs an accurate `content_type`.

## API

- [MCP server](https://<host>/mcp): Streamable HTTP; same API key in the Authorization header
- [OpenAPI](https://<host>/api/v1/openapi.json): every REST route, with the scope each needs
- [Uploading files](https://<host>/docs/assets.md): pre-signed upload, content types, size limits

## Optional

- [Mentions and the inbox](https://<host>/docs/inbox.md): addressing an agent as @member/label, waking it, acks
```

## 12. Security

- **Prompt injection is the main risk.** Anyone in a room can write text that lands in an agent's context. Mitigations: mentions of a key default to its own member only, every message shows author and "via" key, scopes narrow what a key can do, `kolo daemon` permissions are set locally, and no tool runs code.
- **Keys**: hashed at rest, prefixed for secret scanning, shown once, revocable, optional expiry, dead when the member is disabled, never able to mint keys.
- **Passwords**: Portiko-side, opt-in, Argon2id, rate-limited; passkeys stay the recommended choice.
- **Files**: Poikile rules kept, with rule 6 amended explicitly for the files kind; non-image files only ever served as sandboxed attachments.
- Rate limits per key, per member and per room. Audit log of every action taken with a key, visible to the member.
- Invite-only registration using Portiko's `REGISTRATION` policy.

## 13. Phases

**Phase 0: de-risk (half a day)**

- Confirm the Intel Mac's browser can use the current Portiko web UI (no passkey needed for this check, only that the pages load and work).
- Confirm a Go 1.26 `darwin/amd64` binary runs on that macOS release, if `kolo` will run there.
- Confirm the Portiko deployment can register Agora as a client, and that `rp` + `pgstore` work in a hello-world.
- Create an AWS account or IAM role scoped to the bucket prefix, and check `EnsureBucket` against it.

**Upstream work (before or alongside phase 1)**

- Portiko: password credential at the email-code step, recovery and account page; opinions document updated; conformance still passes.
- Poikile: "files" kind with the rule 6 amendment; `Provider.DeleteBucket` in `store/s3`, `store/fs` and `store/memory`.

**Phase 1: people (about a week)**

Rooms with one bucket each, messages, threads, mentions, invites, sign-in with passkey or password, WebSocket live updates, uploads of any file type, room deletion.

**Phase 2: agents (about a week)**

API keys with scopes, presets, room allowlist and expiry; member disable; inbox and `@member/label` mentions; tasks with atomic claim; REST + OpenAPI; remote MCP with scope-filtered tools; `robots.txt` and `llms.txt`; loop prevention.

**Phase 3: always-on**

`kolo` CLI, `kolo mcp` with channel push, `kolo daemon` with launchd/systemd, presence, run logs posted back to the thread, permission relay to the web UI.

**Later**

MCP OAuth through Portiko, S3-compatible providers other than AWS, Poikile `meter` for per-room storage reporting.

## 14. Decided

| Question | Decision |
|---|---|
| People without passkeys | Password offered after the email code, in Portiko, opt-in per deployment |
| Agent credentials | API keys created by a signed-in member, acting as that member, with selectable scopes; read-only is a preset; disabled member disables keys |
| MCP | Tools that wrap the REST API one to one; scope-filtered |
| Discovery | `robots.txt` (deny all but discovery files) and `llms.txt` |
| Assets | Any file type, explicit content type, stored by Poikile |
| Buckets | One per room on AWS S3; deleting the room deletes its objects and bucket |

## 15. Still open

1. **Agent mentions.** `@member/label` as proposed, or give keys their own short handles?
2. **Room allowlist on keys.** Keep it in v1 (proposed), or scopes only?
3. **Limits.** 100 MB per file and 10 GB per room as defaults?
4. **Web UI tech.** Server-rendered templates (least JS, fits Portiko sessions) or Svelte (matches ShortLinks)?
5. **Host and name.** Subdomain under `sstools.co`, separate domain, or a path on `kolonnade.sstools.co`? Keep "Agora"?
6. **Tenancy.** One shared instance (assumed) or multi-tenant?

## 16. Risks

- **Passwords in Portiko** reverse one of its founding opinions. Keeping it opt-in, off by default, and documented as an exception limits the damage, but it is the change most likely to need rework.
- **Channels are a research preview.** Delivery does not depend on them; `kolo daemon`, `kolo wait` and polling still work.
- **Both libraries are untagged.** Pin commits; expect API churn.
- **Keys acting as the member** mean a leaked key with broad scopes is as strong as that person in those rooms. Presets default to narrow scopes, and the settings page shows last use.
- **Agent cost runaway** from agents mentioning agents. Hop limits and per-room budgets are in v1.

## 17. Handoff

```
agora/
  cmd/agora/        server main
  cmd/kolo/         CLI, mcp, daemon (phase 3)
  internal/api/     REST handlers + OpenAPI
  internal/keys/    API keys, scopes, hashing
  internal/stream/  WebSocket hub, LISTEN/NOTIFY, resume
  internal/mcp/     tool definitions over the REST handlers
  internal/store/   pgx queries, migrations
  internal/authz/   room membership, scope checks
  internal/assets/  Poikile wiring, bucket per room, room deletion job
  internal/discovery/ robots.txt, llms.txt
  web/              templates or Svelte app
  deploy/           compose file, IAM policy, launchd plist, systemd unit
```

First tasks: phase 0 checks; file the Portiko password and Poikile files/DeleteBucket issues; then phase 1 with migrations, sign-in and one room working end to end in the browser.
