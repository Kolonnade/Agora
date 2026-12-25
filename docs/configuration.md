# Configuration

Agora reads all of its settings from the environment when it starts. `internal/config/config.go` is the source of truth. `agora serve` checks everything and lists every problem it finds before it exits, so one restart shows you all of them. `agora migrate` reads only `DATABASE_URL`.

In production the environment usually comes from a file that systemd reads, such as `/etc/agora/agora.env` (the repository has an example, `deploy/agora.env.example`). Locally it comes from `.env.dev`, written by `scripts/dev-env.sh`.

## Every setting

| Variable | Default | Required | Meaning |
|---|---|---|---|
| `PORT` | `8090` | no | TCP port to listen on. |
| `LISTEN_HOST` | `127.0.0.1` | no | Address to bind. Read by `cmd/agora`, not by `config.Load`. Leave it unset behind a reverse proxy. |
| `BASE_URL` | none | **yes** | Public origin: `https://host`, with no path and no trailing slash. `http://` is accepted only with `INSECURE=1`. The OIDC redirect (`BASE_URL/auth/callback`), the WebSocket Origin check, the CORS origin on each room's bucket and `llms.txt` are all built from it. |
| `DATABASE_URL` | none | **yes** | PostgreSQL connection URL (pgx syntax). With peer authentication over the local socket it needs no password: `postgres://agora@/agora?host=/run/postgresql&sslmode=disable`. Agora's tables and its browser-session table (`rp/session/pgstore`) both live here, and so do the embedded identity provider's, in the `portiko` schema. |
| `PORTIKO_EMBEDDED` | off | no | `1` makes Agora its own identity provider: see [Sign-in](#sign-in-embedded-or-external) below. Off, Agora signs in with the external Portiko named by `PORTIKO_ISSUER`. |
| `PORTIKO_ISSUER` | none | without `PORTIKO_EMBEDDED` | OIDC issuer URL of an external Portiko, exactly as its discovery document gives it. Agora fetches discovery from it at startup, so the provider must be reachable. Must be unset (or equal `BASE_URL/id`) when embedded. |
| `PORTIKO_CLIENT_ID` | `agora` when embedded | without `PORTIKO_EMBEDDED` | The client ID registered with `portiko register-client`. |
| `PORTIKO_CLIENT_SECRET` | derived when embedded | for an external confidential client | The secret given to `register-client`. Re-running `register-client` replaces it. Must be unset when embedded: Agora derives it from `COOKIE_KEY`. |
| `COOKIE_KEY` | none | **yes** | Hex, at least 32 bytes (`openssl rand -hex 32`). Protects the short-lived cookies that carry a sign-in across the redirect: state, PKCE verifier and nonce. Changing it breaks only the sign-ins in progress at that moment. |
| `SESSION_KEY` | none | **yes** | Hex, exactly 32 bytes (`openssl rand -hex 32`). Seals browser sessions at rest in Postgres. Changing it signs everyone out. Use a different value from `COOKIE_KEY`. |
| `S3_REGION` | `us-east-1` | no | Region for the room buckets, and for the SDK. |
| `S3_ENDPOINT` | empty | no | URL of an S3-compatible server such as MinIO. Leave it empty for AWS. When set, Poikile skips any bucket-baseline steps the server does not implement (public access block, encryption, CORS, logging). Versioning and lifecycle are always applied. |
| `S3_ACCESS_KEY` | empty | with `S3_ENDPOINT` | Static access key for `S3_ENDPOINT`. Never used against AWS. |
| `S3_SECRET_KEY` | empty | with `S3_ENDPOINT` | Static secret key for `S3_ENDPOINT`. |
| `AWS_PROFILE` | empty | no | Named profile in a shared AWS config file. When empty, Agora uses the default credential chain: environment, then shared config, then the EC2 instance role. On an EC2 instance, leave it empty and the instance role supplies the credentials. |
| `BUCKET_PREFIX` | `agora-` | no | Every room's bucket is named `<prefix><kind>-<uuid>`. The IAM policy (`deploy/iam-policy.json`) is scoped to `arn:aws:s3:::agora-*`, so if you change the prefix, change the policy too. |
| `STORAGE_DIR` | empty | no | Keeps files in this directory, on this computer, instead of in S3. Suits a home or single-computer server; under `deploy/agora.service` use `/var/lib/agora/files`. Back it up with the database. It takes precedence over every S3 setting, and files already stored aren't moved between the two. |
| `S3_LOG_BUCKET` | empty | no | Existing bucket that receives S3 server access logs for every room bucket, under the prefix `<bucket>/`. Its name must not start with `BUCKET_PREFIX`, so that the runtime role cannot delete it. Its bucket policy must also allow `logging.s3.amazonaws.com`. |
| `MAX_FILE_BYTES` | `10485760` (10 MiB) | no | Largest single upload, as a positive integer. Keep Apache's `LimitRequestBody` a little above it. |
| `ROOM_DAILY_UPLOAD_BYTES` | `209715200` (200 MiB) | no | Bytes one room may take in uploads in any 24 hours, so a runaway agent cannot fill storage. `0` turns it off. |
| `ROOM_BUDGET_BYTES` | `10737418240` (10 GiB) | no | Storage budget per room, as a positive integer. |
| `ROOM_DELETE_AFTER_DAYS` | `14` | no | How long a deleted room waits before it is removed (1 to 365 days). Until then it is hidden from its members and read-only, and its owner can cancel the deletion from their profile. See [Deleting rooms](teams.md#deleting-rooms). |
| `ROOM_ARCHIVE_HOURS` | `48` | no | How long a room's zip archive is kept after it is ready (1 to 720 hours). See [Zip archives](teams.md#zip-archives). |
| `ROOM_ARCHIVE_MAX_BYTES` | `4294967296` | no | The largest zip archive of a room (4 GiB). A larger one fails with an error that names this setting. Archives are spooled to `TMPDIR` while they are built. |
| `ARTIFACT_MAX_FILES` | `50` | no | The most files one version of an artifact (a web page at `/a/{id}`) may have (1 to 1000). |
| `ARTIFACT_MAX_BYTES` | `26214400` (25 MiB) | no | The most bytes, all files together, one version of an artifact may have. |
| `ARTIFACT_DELETE_AFTER_DAYS` | `ROOM_DELETE_AFTER_DAYS` (`14`) | no | How long a deleted artifact waits before it is removed (1 to 365 days). Until then it is gone from every list, search, room card and link for everyone, and its owner (or their agents) can restore it, with its versions and sharing, from its page or the Artifacts page. Then every version's files, its storage bucket and its rows are removed. |
| `INSECURE` | off | no | `1` allows an `http://` `BASE_URL` and drops the `Secure` flag from cookies. Local development only. |
| `LOG_LEVEL` | `info` | no | `debug`, `info`, `warn` or `error`. Logs are text (`log/slog`) on stderr, which systemd sends to the journal. |
| `TMPDIR` | system default | no | Where uploads are spooled before they go to storage (Go's `os.TempDir`). The systemd unit sets `/var/cache/agora/uploads`, because `/tmp` on AL2023 is a RAM-backed tmpfs and `ProtectSystem=strict` makes nearly everything else read-only. |
| `GOMEMLIMIT` | none | no | Go runtime soft memory limit. The unit sets `400MiB`, under its `MemoryMax=700M`. |
| `SYSTEM1_URL` | empty | no | Set by [`agora laya add`](system1-routing.md#adding-a-laya-server), or by hand. Base URL of a laya-server, e.g. `http://127.0.0.1:8000`, or several separated by commas, fastest first: the rest are fallbacks, used while an earlier one is down (a Mac with Metal, then a Pi). All Laya servers (Go, Swift or Python) answer the same. When set, a person's message that @mentions nobody is routed to the hosted agents it concerns (see [System 1 routing](system1-routing.md)). Empty turns routing off: only mentions wake agents, and a person's unmentioned thread reply wakes the thread's starter (or a task's worker) (0104). |
| `EARSHOT_URL` | empty | no | Base URL of an [Earshot](https://github.com/brennanMKE/Earshot) speech-to-text server, e.g. `http://mini.example.ts.net/earshot`, or several separated by commas, fastest first: the rest are fallbacks. When set, the composer has a microphone button: what a person says becomes a message when they stop talking, or a recording with its text, as they choose on their Profile (0120, 0271). Browsers allow the microphone only over HTTPS or on `localhost`. Empty hides the button. |
| `EARSHOT_KEY` | empty | no | Bearer token for Earshot: one for every server, or one per `EARSHOT_URL` entry in the same order. Over plain HTTP it is only sent to tailnet, private or loopback addresses. |
| `EARSHOT_TIMEOUT_MS` | `120000` | no | How long one transcription may take, trying every server included. |
| `MOUTHPIECE_URL` | empty | no | Base URL of a [Mouthpiece](https://github.com/brennanMKE/Mouthpiece) text-to-speech server, 0.2 or later, or several separated by commas, fastest first: the rest are fallbacks. When set, every message has a **Listen** button, and people can have answers to what they say read aloud (0272). A message's text is sent to this server when someone listens to it. Agora keeps the sound in memory only. While no server answers, or for a language it doesn't have, the browser's own voice reads. Some of its voices ask for credit: see "Credits" in its README. Empty hides the button. |
| `MOUTHPIECE_KEY` | empty | no | Bearer token for Mouthpiece: one for every server, or one per `MOUTHPIECE_URL` entry in the same order. Over plain HTTP it is only sent to tailnet, private or loopback addresses. |
| `SYSTEM1_KEY` | empty | no | Bearer token for a laya-server behind an authenticating proxy: one for every server, or one per `SYSTEM1_URL` entry in the same order (leave an entry empty for none). |
| `SYSTEM1_TIMEOUT_MS` | `3000` | no | How long to wait for an answer. After a failure or timeout the router stops asking for 30 seconds and messages fall back to mentions only. |
| `SYSTEM1_INFLIGHT` | `4` | no | Requests to laya-server at once; a message that finds no free slot is not routed. |
| `SYSTEM1_BURST` | `3` | no | Most runs the router starts for one agent in one conversation (the room's top level, or a thread) per minute. Separately, an agent that already has a queued run there is not given another. |
| `SYSTEM1_THRESHOLD` | `0.5` | no | Least P(request) for a message to go to anyone. |
| `SYSTEM1_FOLLOW_THRESHOLD` | `0.2` | no | Least P(request) right after an agent spoke, so feedback such as "the font is too thin" reaches it. |
| `SYSTEM1_FIT_MIN` | `0.02` | no | Least P(fit) for the best agent. Low on purpose: answers are compared, not trusted as absolute probabilities. |
| `SYSTEM1_MARGIN` | `0.15` | no | For a message with several asks, an agent woken for one part must fit it within this of the part's best fit. |
| `SYSTEM1_FAN_MIN` | `0.7` | no | Least P(fit) for an agent woken for one part of a message with several asks ("…, and will TLS work through the proxy?"). |
| `SYSTEM1_GROUP_MIN` | `0.6` | no | Least P(one of them) for an agent to answer a message to a group by role ("All coders, report your progress"). |
| `SYSTEM1_MAX_RESPONDERS` | `8` | no | Most agents one message wakes: a message to everyone wakes every eligible agent up to this. `1` wakes one agent per message. |
| `SYSTEM1_FOLLOW_MARGIN` | `0.2` | no | The agent that spoke last keeps the conversation unless another fits better by more than this. |
| `SYSTEM1_CONTEXT` | `on` | no | `off` stops System 1 choosing a hosted agent's context ([how](system1-routing.md#choosing-an-agents-context)); runs then get the plain `CONTEXT_RECENT` window. Only applies when `SYSTEM1_URL` is set. |
| `SYSTEM1_CONTEXT_TIMEOUT_MS` | `10000` | no | How long a context selection may take (one question per earlier message, about 33 ms each on an M2 Mac mini). Past it, or when Laya fails, the run gets the plain window, and that Laya client rests for 30 seconds. Selection has its own clients, so it never puts routing into its back-off. |
| `CONTEXT_WINDOW` | `100` | no | How many messages before a run's trigger System 1 reads to choose its context (the room's latest top-level messages, or the thread). At most 200. |
| `CONTEXT_RECENT` | `40` | no | The plain window: the latest messages (counting the trigger) a run gets without System 1, or when selection fails. |
| `CONTEXT_DAYS` | `2` | no | A run's context reads only messages newer than this many days before its trigger, and at most `CONTEXT_WINDOW` of them; `0` is no age limit. The hand-off chain that led to the trigger and the team's active tasks are sent whatever their age. A team can set its own (`context_days`, `context_messages`) ([recent activity](system1-routing.md#recent-activity-only)). |
| `RUN_QUEUE_TTL` | `15m` | no | How long a hosted agent's run may wait for its owner's runner. A run still queued after this, with no runner online for it (or no longer able to run in its room), fails with "no runner was online for @agent". A Go duration (`15m`, `90s`) or a number of minutes; `0` keeps runs queued forever. See [Bring your own agents](remote-agents.md#when-your-runner-is-offline). |
| `LULL_CHECK_EVERY` | `1m` | no | How often the server looks for teams whose rooms have gone quiet while tasks wait, to wake the team's lead agent ([Teams](teams.md#the-lead-and-lull-checks)). Each team sets its own quiet time (`lull_minutes`). The same pass looks for claimed tasks whose agent has gone idle (`idle_minutes`, [idle checks](teams.md#idle-tasks)). A Go duration or a number of minutes; `0` turns lull and idle checks off. |
| `UPDATE_CHECK` | on | no | `off` stops the daily [update check](#update-check), which tells the website the version this Agora runs. Never runs with `INSECURE=1`. |
| `ALLOW_SHARED_AGENTS` | `false` | no | `true` lets owners mark agents `shared`, so other people can add them to rooms they own, where they run on the owner's subscription. Off, `shared` is refused, nobody sees or adds anyone else's agents, and agents shared before behave as private. |
| `DOWNLOADS_DIR` | empty | no | Directory holding `kolo-darwin-arm64`, `kolo-darwin-amd64`, `kolo-linux-arm64` and `kolo-linux-amd64`, served without sign-in at `/downloads/<name>`, with `/downloads/SHA256SUMS` computed by the server. The Run your agents page lists what is there. Empty serves nothing. |
| `VAPID_PUBLIC_KEY` | empty | with push | Web Push: the server's VAPID public key, base64url. See [Web Push](#web-push). |
| `VAPID_PRIVATE_KEY` | empty | with push | Its private key, base64url. A secret: keep it in the vault. |
| `VAPID_SUBJECT` | empty | with push | How push services reach the operator: `mailto:you@example.com` or an `https://` URL. |
| `PUSH_BATCH_DELAY` | `30s` | no | How long after the first notifiable message a push goes out, so the messages of that window arrive as one notification. A Go duration or a number of minutes. |
| `PUSH_COOLDOWN` | `1h` | no | Least time between two pushes to one person. Coming back to Agora resets it. |
| `PUSH_POLL_EVERY` | `5s` | no | How often each server process looks for due pushes. At least `1s`. |
| `OPENROUTER_URL` | `https://openrouter.ai/api/v1` | no | OpenRouter's API, read for model details by `GET /api/v1/models` and MCP `list_models` / `get_model` (0094): `GET /models` and `GET /models/{author}/{slug}/endpoints`, which need no key. Agora never sends one. Answers are cached in memory for an hour. When a refresh fails, the last good copy is served with a `warning`, and the fetch isn't retried for a minute. Each request has a 10 s timeout and a size limit. The server needs outbound HTTPS to it ([deploy](deploy.md#13-logs-and-day-to-day-operations)). |
| `FEED_READ_TTL` | `10m` | no | How long a read entry stays in the in-app notifications feed, shown as read, before it leaves the view ([Feed](notifications.md#feed)). Unread entries never leave it. A Go duration or a number of minutes. |

## Sign-in: embedded or external

**Embedded (`PORTIKO_EMBEDDED=1`), the production setup.** Agora runs Portiko's identity provider in its own process and serves it at `BASE_URL/id`, which is the issuer (`https://agora.sstools.co/id`). At every start it creates the `portiko` schema if needed, runs Portiko's migrations, starts the provider and registers itself as the provider's first-party client (`agora`, redirect `BASE_URL/auth/callback`, back-channel logout, events, post-logout `BASE_URL/`, scopes `openid profile email offline_access`) with a secret derived from `COOKIE_KEY`. Agora's sign-in client talks to the provider in-process, so startup does not depend on the public URL. The WebAuthn relying party is `BASE_URL`'s host, and its origin is `BASE_URL`.

| Variable | Default | Required | Meaning |
|---|---|---|---|
| `PORTIKO_CRYPTO_KEY` | none | **yes** | Hex, exactly 32 bytes (`openssl rand -hex 32`). Encrypts the provider's authorization codes and seals its signing keys at rest. **Critical**: never change it on a running deployment, and keep it in the vault. Portiko's `CRYPTO_KEY`. |
| `PORTIKO_DATABASE_URL` | `DATABASE_URL` with `search_path=portiko` | no | Where the provider's tables live. By default the `portiko` schema of Agora's database, which Agora creates. Set it to use a separate database instead (it must exist). |
| `SIGNUP` | `invite` | no | `invite`: only someone with an invite link may create an account ([invites.md](invites.md)); the provider asks Agora, and `PORTIKO_REGISTRATION` is not consulted. `open`: `PORTIKO_REGISTRATION` decides. Must be unset with an external issuer, whose own setting decides. |
| `ADMIN_EMAILS` | empty | no | Comma-separated addresses that may always create an account, invite or not. Empty: the first account on an instance with no members needs no invite. Set: only these get in without one. Example domains such as `example.com` are refused. Not used [without email](invites.md#without-email). |
| `MEMBERS_CAN_INVITE` | `true` | no | Whether members other than the admin may create sign-up invites. |
| `INVITES_PER_MEMBER` | `5` | no | Usable sign-up invites a member other than the admin may hold at once. |
| `PORTIKO_REGISTRATION` | Portiko's: `open`, or `code` when a bootstrap code is set | no | With `SIGNUP=open` only. Who may create an account: `open` (anyone who can read the emailed code), `code` (the emailed code and `PORTIKO_BOOTSTRAP_CODE`), `closed` (nobody). Existing accounts sign in and recover in every mode. Every account can sign in to Agora, and the first becomes its admin. Portiko `docs/registration.md`. |
| `PORTIKO_BOOTSTRAP_CODE` | empty | with `code` | The invitation code for `PORTIKO_REGISTRATION=code`, at least 16 characters (`openssl rand -hex 16`). Refused with `open`. |
| `PORTIKO_PASSWORDS` | `allow` | no | `allow` lets a person set a password after the emailed code, instead of or as well as a passkey; `off` is passkeys only. (Portiko's own default is `off`; Agora's is `allow`.) |
| `PORTIKO_SERVICE_NAME` | `Agora` | no | Shown on the sign-in page and as the passkey relying party's name. |
| `PORTIKO_EMAIL_FROM` | none | with SMTP | From address of sign-in codes and security notices, e.g. `Agora <noreply@sstools.co>`. |
| `PORTIKO_SMTP_HOST` | none | no | SMTP server, e.g. `email-smtp.us-east-1.amazonaws.com` for SES. Without it Agora sends no email, and people join and recover by link ([invites.md](invites.md#without-email)); with `INSECURE=1`, codes are printed to the log instead. Agora also sends the [evening email](notifications.md#evening-email) through it, and has none without it. |
| `PORTIKO_NO_MAIL` | off | no | `1` runs without email with `INSECURE=1` too, to try it in development. Refused with `PORTIKO_SMTP_HOST`. |
| `PORTIKO_SMTP_PORT` | `587` | no | STARTTLS port. |
| `PORTIKO_SMTP_USERNAME` | none | with SES | SMTP user name, such as an SES SMTP credential made for Agora. |
| `PORTIKO_SMTP_PASSWORD` | none | with SES | Its password. |
| `PORTIKO_TRUSTED_PROXIES` | `127.0.0.1,::1` | no | Addresses or CIDRs whose `X-Forwarded-For` the provider's per-IP rate limits believe. The default fits Agora behind Apache on the same host. |
| `PORTIKO_MAX_EMAILS` | `3` | no | Verified addresses one account may hold (1–10). |
| `PORTIKO_TEMPLATE_DIR` | empty | no | Directory of Portiko page (`*.html`) and mail (`mail-*.txt`) overrides. |
| `PORTIKO_TEST_MAIL_DOMAINS` | empty | no | Development only (`INSECURE=1`): reserved test domains (e.g. `example.test`) whose codes are logged instead of mailed, for `scripts/e2e.py`. |
| `PORTIKO_RATE_LIMIT_EXEMPT` | empty | no | Development only (`INSECURE=1`): addresses that skip the provider's endpoint rate limits, so the end-to-end suite can run repeatedly. |

The provider's routes, cookie and checks are Portiko's (Portiko `docs/path-prefix.md`): its cookie `accounts_sso` has `Path=/id`, it checks the Origin of its own posts, and its health check is `/id/health`. Pages under `/id/` get only `frame-ancestors 'none'; base-uri 'none'; object-src 'none'` from Agora's Content-Security-Policy, because Portiko's pages use inline scripts.

**External (`PORTIKO_ISSUER`).** Agora signs in with a separately running Portiko: set `PORTIKO_ISSUER`, `PORTIKO_CLIENT_ID` and `PORTIKO_CLIENT_SECRET`, and register the client there (below, "A separate Portiko"). None of the other `PORTIKO_*` settings apply.

The build stamps the version (`-X github.com/Kolonnade/Agora/internal/server.Version=…`, see `deploy/build-release.sh`). `agora version` and `/healthz` both report it.

### Credentials for S3

On AWS, Agora never needs an access key:

- **On EC2**, use the instance role through IMDSv2, with the permissions in `deploy/iam-policy.json` as a policy on the role.
- **A Mac against real AWS:** set `AWS_PROFILE` to a profile allowed to do what `deploy/iam-policy.json` allows, and use a separate `BUCKET_PREFIX` such as `agora-dev-`. That prefix still matches `agora-*`.
- **MinIO:** `S3_ENDPOINT`, `S3_ACCESS_KEY` and `S3_SECRET_KEY`.

## Web Push

Browser push notifications ([notifications.md](notifications.md#web-push)) are off until all three VAPID settings are set; setting only some of them is an error. Make the key pair once per deployment:

```sh
agora vapid-keys        # or: GOWORK=off go run ./cmd/agora vapid-keys
```

It prints `VAPID_PUBLIC_KEY=…`, `VAPID_PRIVATE_KEY=…` and a `VAPID_SUBJECT=` line to edit. Put them in `/etc/agora/agora.env` (locally, `.env.dev`). **Keep the pair.** Every browser subscription is tied to the public key, so a new pair silently ends every device's notifications until each person turns them on again.

Push works only over HTTPS, or on `http://localhost` and `http://127.0.0.1` for development. The server sends pushes only to the known push services (Google, Mozilla, Apple and Microsoft), never to another URL a browser names.

## Update check

Once a day, Agora fetches <https://kolonnade.sstools.co/agora/versions.json>, which lists the newest releases of Agora and its packages. When there is a newer Agora, admins see **Update to 1.1.0** in the sidebar's Account section, linked to the release notes. Agora never installs anything by itself.

**What is sent:** the version this Agora runs, as `?agora=v1.0.0` and in the `User-Agent`. Like any web request, it also shows the website your server's IP address. Nothing else is sent: not your Agora's address, no id, and nothing about its people, rooms or messages. The website's access logs are used to count how many Agoras run, and on which releases.

**To turn it off,** set `UPDATE_CHECK=off` and restart. You then have to look for [new releases](https://github.com/Kolonnade/Agora/releases) yourself.

- Restarts make no extra requests, and servers sharing a database make one between them.
- If the website can't be reached, Agora tries again an hour later and says so in its log. Nothing else is affected.
- A build with no release in its version, such as `dev` or a bare commit, checks but never shows an update.

### When you release Agora

Tag the release and publish its notes first. Then update `agora/versions.json` in the website and deploy it: every Agora shows the release within about a day. `agora.version` must be a release tag such as `v1.1.0` (not a pre-release), and `agora.notes` the release's page on GitHub. The `packages` are the versions in the release's `go.mod`; Agora doesn't read them.

## Local development

You need Go 1.26 or later, PostgreSQL, and either MinIO or a directory for `STORAGE_DIR`. Agora runs its own identity provider by default, so you need no separate Portiko. Go fetches the Kolonnade libraries at the versions pinned in `go.mod`.

To work on Portiko or Poikile at the same time, check them out beside Agora and put a `go.work` in the folder above with `use ./Agora ./Portiko ./Poikile`. Go then builds with those checkouts instead of the pinned versions. `deploy/build-release.sh` needs this layout.

### 1. PostgreSQL

On macOS with Homebrew Postgres, connect over the socket in `/tmp` as your own user:

```sh
createdb agora_dev
```

### 2. Optional: a separate Portiko

Skip this unless you want to test external-issuer mode. Run it on port 8080, with mail printed to stdout, from `../Portiko` (`createdb portiko_dev` first):

```sh
cd ../Portiko
export ISSUER=http://localhost:8080 PORT=8080 DEV_INSECURE=true \
       WEBAUTHN_RP_ID=localhost WEBAUTHN_RP_ORIGINS=http://localhost:8080 \
       DATABASE_URL='postgres:///portiko_dev?host=/tmp' \
       CRYPTO_KEY=$(openssl rand -hex 32) \
       REGISTRATION=open PASSWORDS=allow
go run ./cmd/portiko migrate
SECRET=$(openssl rand -hex 32)
go run ./cmd/portiko register-client -first-party -scopes openid,profile,email,offline_access \
  agora-dev http://localhost:8090 http://localhost:8090/auth/callback "$SECRET"
go run ./cmd/portiko set-logout-uri agora-dev http://localhost:8090/auth/backchannel-logout
go run ./cmd/portiko set-events-uri agora-dev http://localhost:8090/auth/events
echo "PORTIKO_CLIENT_SECRET=$SECRET"    # for Agora's .env.dev
go run ./cmd/portiko serve
```

Then write Agora's `.env.dev` for it with `PORTIKO_ISSUER=http://localhost:8080 PORTIKO_CLIENT_SECRET=$SECRET scripts/dev-env.sh`.

- **Keep `CRYPTO_KEY` the same across restarts**, or codes issued just before a restart stop working. Store it in a file you `source`.
- **Mail goes to stdout.** With no `SMTP_HOST` set, Portiko prints sign-in codes to its log.
- **Passkeys work on `localhost`.** The browser treats `http://localhost` as a secure context.
- **Clients must include `email`.** Portiko's default allowed scopes leave it out, and Agora asks for `profile email`. That is why the `register-client` call above passes `-scopes`.

### 3. Storage: MinIO or a directory

MinIO, with the credentials `scripts/dev-env.sh` writes:

```sh
brew install minio/stable/minio
MINIO_ROOT_USER=agoradev MINIO_ROOT_PASSWORD=agoradev-local-only-secret \
  minio server ~/.local/share/minio --address 127.0.0.1:9000 --console-address 127.0.0.1:9001
```

That matches `S3_ENDPOINT=http://127.0.0.1:9000`, `S3_ACCESS_KEY=agoradev`, `S3_SECRET_KEY=agoradev-local-only-secret`, and `BUCKET_PREFIX=agora-dev-`. MinIO does not implement the public access block, encryption without a KMS, CORS or access logging, so Poikile skips those steps there. A bucket that works on MinIO can still fail on AWS if the IAM policy is missing an action.

Without MinIO, delete the four `S3_*` lines from `.env.dev` and set `STORAGE_DIR=$PWD/build/storage` instead.

### 4. Agora

```sh
scripts/dev-env.sh      # writes .env.dev (git-ignored); keeps existing keys
scripts/dev-run.sh      # builds and serves http://localhost:8090, sign-in at /id
```

`.env.dev` sets `INSECURE=1`, `BASE_URL=http://localhost:8090`, `PORTIKO_EMBEDDED=1` and `SIGNUP=open` (so `scripts/e2e.py` can sign up its accounts; set `SIGNUP=invite` before running `dev-env.sh` to try invites), with a kept `PORTIKO_CRYPTO_KEY`, `PORTIKO_REGISTRATION=open`, `PORTIKO_PASSWORDS=allow`, and `PORTIKO_TEST_MAIL_DOMAINS=example.test`. With no SMTP, sign-in codes are printed to Agora's log. The first person who signs in becomes Agora's admin. `PORT`, `DATABASE_URL` and `ENV_FILE` change where it listens, which database it uses and which file it writes, for a second instance beside the first. With `PORTIKO_ISSUER` set, it writes external-issuer settings instead (step 2).

End-to-end test, against a running instance (it signs up `*@example.test` accounts with passwords):

```sh
AGORA=http://localhost:8090 PORTIKO_LOG=/path/to/agora.log scripts/e2e.py
```

It finds the embedded provider at `AGORA/id`; for a separate Portiko set `PORTIKO` to its issuer and `PORTIKO_LOG` to its log.

UI tests (Chromium desktop and phone, and iOS Safari in a Tart VM) start their own instance; see [ui-testing.md](ui-testing.md):

```sh
scripts/ui-test.sh             # all suites
scripts/ui-test.sh --chromium  # the host suites only
```

Smoke test:

```sh
curl -s localhost:8090/healthz              # ok dev
curl -s localhost:8090/id/.well-known/openid-configuration | jq -r .issuer   # http://localhost:8090/id
curl -s localhost:8090/llms.txt | head
open http://localhost:8090/auth/login
```

### Tests

```sh
go test ./...
```

Poikile's S3 conformance test runs against MinIO when the `TEST_S3_*` variables are set (see Poikile's README).
