# Configuration

Agora reads all of its settings from the environment when it starts. `internal/config/config.go` is the source of truth. `agora serve` checks everything and lists every problem it finds before it exits, so one restart shows you all of them. `agora migrate` reads only `DATABASE_URL`.

In production the environment comes from `/etc/agora/agora.env`, which systemd reads (see [deploy.md](deploy.md) and `deploy/agora.env.example`). Locally it comes from `.env.dev`, written by `scripts/dev-env.sh`.

## Every setting

| Variable | Default | Required | Meaning |
|---|---|---|---|
| `PORT` | `8090` | no | TCP port to listen on. On photon the port registry sets it (`/etc/photon/ports.d/agora.env`), so never set it in the env file. |
| `LISTEN_HOST` | `127.0.0.1` | no | Address to bind. Read by `cmd/agora`, not by `config.Load`. Leave it unset behind a reverse proxy. |
| `BASE_URL` | none | **yes** | Public origin: `https://host`, with no path and no trailing slash. `http://` is accepted only with `INSECURE=1`. The OIDC redirect (`BASE_URL/auth/callback`), the WebSocket Origin check, the CORS origin on each room's bucket and `llms.txt` are all built from it. |
| `DATABASE_URL` | none | **yes** | PostgreSQL connection URL (pgx syntax). On photon it uses peer auth over the socket, with no password: `postgres://agora@/agora?host=/run/postgresql&sslmode=disable`. Agora's tables and its browser-session table (`rp/session/pgstore`) both live here. |
| `PORTIKO_ISSUER` | none | **yes** | OIDC issuer URL of the Portiko provider, exactly as its discovery document gives it. Agora fetches discovery from it at startup, so the provider must be reachable. |
| `PORTIKO_CLIENT_ID` | none | **yes** | The client ID registered with `portiko register-client`. |
| `PORTIKO_CLIENT_SECRET` | empty | yes for a confidential client | The secret given to `register-client`. Re-running `register-client` replaces it. |
| `COOKIE_KEY` | none | **yes** | Hex, at least 32 bytes (`openssl rand -hex 32`). Protects the short-lived cookies that carry a sign-in across the redirect: state, PKCE verifier and nonce. Changing it breaks only the sign-ins in progress at that moment. |
| `SESSION_KEY` | none | **yes** | Hex, exactly 32 bytes (`openssl rand -hex 32`). Seals browser sessions at rest in Postgres. Changing it signs everyone out. Use a different value from `COOKIE_KEY`. |
| `S3_REGION` | `us-east-1` | no | Region for the room buckets, and for the SDK. |
| `S3_ENDPOINT` | empty | no | URL of an S3-compatible server such as MinIO. Leave it empty for AWS. When set, Poikile skips any bucket-baseline steps the server does not implement (public access block, encryption, CORS, logging). Versioning and lifecycle are always applied. |
| `S3_ACCESS_KEY` | empty | with `S3_ENDPOINT` | Static access key for `S3_ENDPOINT`. Never used against AWS. |
| `S3_SECRET_KEY` | empty | with `S3_ENDPOINT` | Static secret key for `S3_ENDPOINT`. |
| `AWS_PROFILE` | empty | no | Named profile in a shared AWS config file. When empty, Agora uses the default credential chain: environment, then shared config, then the EC2 instance role. On photon it stays empty, and the instance role supplies the credentials. |
| `BUCKET_PREFIX` | `agora-` | no | Every room's bucket is named `<prefix><kind>-<uuid>`. The IAM policy (`deploy/iam-policy.json`) is scoped to `arn:aws:s3:::agora-*`, so if you change the prefix, change the policy too. |
| `STORAGE_DIR` | empty | no | Development only. Uses Poikile's filesystem store in this directory instead of S3. It takes precedence over every S3 setting. |
| `S3_LOG_BUCKET` | empty | no | Existing bucket that receives S3 server access logs for every room bucket, under the prefix `<bucket>/`. Its name must not start with `BUCKET_PREFIX`, so that the runtime role cannot delete it. Its bucket policy must also allow `logging.s3.amazonaws.com`. |
| `MAX_FILE_BYTES` | `10485760` (10 MiB) | no | Largest single upload, as a positive integer. Keep Apache's `LimitRequestBody` a little above it. |
| `ROOM_DAILY_UPLOAD_BYTES` | `209715200` (200 MiB) | no | Bytes one room may take in uploads in any 24 hours, so a runaway agent cannot fill storage. `0` turns it off. |
| `ROOM_BUDGET_BYTES` | `10737418240` (10 GiB) | no | Storage budget per room, as a positive integer. |
| `INSECURE` | off | no | `1` allows an `http://` `BASE_URL` and drops the `Secure` flag from cookies. Local development only. |
| `LOG_LEVEL` | `info` | no | `debug`, `info`, `warn` or `error`. Logs are text (`log/slog`) on stderr, which systemd sends to the journal. |
| `TMPDIR` | system default | no | Where uploads are spooled before they go to storage (Go's `os.TempDir`). The systemd unit sets `/var/cache/agora/uploads`, because `/tmp` on AL2023 is a RAM-backed tmpfs and `ProtectSystem=strict` makes nearly everything else read-only. |
| `GOMEMLIMIT` | none | no | Go runtime soft memory limit. The unit sets `400MiB`, under its `MemoryMax=700M`. |
| `SYSTEM1_URL` | empty | no | Base URL of a laya-server, e.g. `http://127.0.0.1:8000`, or several separated by commas, fastest first: the rest are fallbacks, used while an earlier one is down (a Mac with Metal, then a Pi). All Laya servers (Go, Swift or Python) answer the same. When set, a person's message that @mentions nobody is routed to the hosted agents it concerns (see [System 1 routing](system1-routing.md)). Empty turns routing off: only mentions and thread replies wake agents. |
| `SYSTEM1_KEY` | empty | no | Bearer token for a laya-server behind an authenticating proxy: one for every server, or one per `SYSTEM1_URL` entry in the same order (leave an entry empty for none). |
| `SYSTEM1_TIMEOUT_MS` | `3000` | no | How long to wait for an answer. After a failure or timeout the router stops asking for 30 seconds and messages fall back to mentions only. |
| `SYSTEM1_INFLIGHT` | `4` | no | Requests to laya-server at once; a message that finds no free slot is not routed. |
| `SYSTEM1_BURST` | `3` | no | Most runs the router starts for one agent in one conversation (the room's top level, or a thread) per minute. Separately, an agent that already has a queued run there is not given another. |
| `SYSTEM1_THRESHOLD` | `0.5` | no | Least P(request) for a message to go to anyone. |
| `SYSTEM1_FOLLOW_THRESHOLD` | `0.2` | no | Least P(request) right after an agent spoke, so feedback such as "the font is too thin" reaches it. |
| `SYSTEM1_FIT_MIN` | `0.02` | no | Least P(fit) for the best agent. Low on purpose: answers are compared, not trusted as absolute probabilities. |
| `SYSTEM1_MARGIN` | `0.1` | no | A second responder (only for a message to everyone, "you all") must fit within this of the best. |
| `SYSTEM1_MAX_RESPONDERS` | `2` | no | Most agents the router wakes for a message to everyone; other messages wake one. |
| `SYSTEM1_FOLLOW_MARGIN` | `0.2` | no | The agent that spoke last keeps the conversation unless another fits better by more than this. |

The build stamps the version (`-X github.com/Kolonnade/Agora/internal/server.Version=…`, see `deploy/build-release.sh`). `agora version` and `/healthz` both report it.

### Credentials for S3

On AWS, Agora never needs an access key:

- **photon** uses the EC2 instance role `opencircuit-web-2026` through IMDSv2. Every service on the box shares that role, as certbot (Route 53) and opencircuit (SES) already do. The Agora grant is an inline policy on the role ([deploy.md §5](deploy.md#5-iam-let-the-instance-role-manage-agora--buckets)).
- **A Mac against real AWS:** set `AWS_PROFILE` to a profile allowed to do what `deploy/iam-policy.json` allows, and use a separate `BUCKET_PREFIX` such as `agora-dev-`. That prefix still matches `agora-*`.
- **MinIO:** `S3_ENDPOINT`, `S3_ACCESS_KEY` and `S3_SECRET_KEY`.

## Local development

You need Go 1.26 or later, PostgreSQL, a local Portiko, and either MinIO or a directory for `STORAGE_DIR`. Lay out the workspace like this, because `go.work` points Agora at the sibling checkouts:

```
~/Developer/Kolonnade/
  go.work        use ./Agora ./Portiko ./Poikile
  Agora/
  Portiko/       password-credential branch, for password sign-in
  Poikile/       files-and-delete-bucket branch, for DeleteBucket and the files kind
```

### 1. PostgreSQL

On macOS with Homebrew Postgres, connect over the socket in `/tmp` as your own user:

```sh
createdb agora_dev
createdb portiko_dev
```

### 2. A local Portiko

Run it on port 8080, with mail printed to stdout. Start it from `../Portiko`:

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
echo "PORTIKO_CLIENT_SECRET=$SECRET"    # put it in Agora's .env.dev
go run ./cmd/portiko serve
```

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
# edit .env.dev: PORTIKO_CLIENT_SECRET=<the secret from step 2>
scripts/dev-run.sh      # builds and serves http://localhost:8090
```

`.env.dev` sets `INSECURE=1`, `BASE_URL=http://localhost:8090`, `PORTIKO_ISSUER=http://localhost:8080` and `PORTIKO_CLIENT_ID=agora-dev`. The first person who signs in becomes Agora's admin.

Smoke test:

```sh
curl -s localhost:8090/healthz              # ok dev
curl -s localhost:8090/llms.txt | head
open http://localhost:8090/auth/login
```

### Tests

```sh
go test ./...
```

Poikile's S3 conformance test runs against MinIO when the `TEST_S3_*` variables are set (see Poikile's README).
