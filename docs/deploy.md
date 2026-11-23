# Deploying Agora to agora.sstools.co

This runbook puts Agora on `photon`, the EC2 host that already runs the other sstools.co services. Every block can be pasted as is. **Mac** blocks run in `~/Developer/Kolonnade/Agora`. **photon** blocks run after `ssh photon`.

The host's conventions come from the AWS repo (`~/Developer/AWS`). That repo is the authority, and this runbook follows it:

| Topic | AWS repo doc |
|---|---|
| Port registry, `photon-ports` | `Ports.md` |
| Vhosts, the wildcard certificate | `AddSite.md`, `WildcardSSL.md` |
| Go service layout, migrations, rollback | `ShortLinks.md`, `remote/etc/systemd/system/accounts-alpha.service` |
| Where secrets live | `Secrets.md` |
| Backups | `scripts/host-backup.sh`, `Migration.md` §9 |

## Facts about the host

| | |
|---|---|
| Host | `photon` (`photon.sstools.co`, EIP `98.84.75.184`), t4g.small, **arm64**, Amazon Linux 2023 |
| Web | httpd 2.4.68. Vhosts live in `/etc/httpd/conf.d/001-<host>{,-le-ssl}.conf`. Logs go to `/var/log/httpd/sites/<host>/`. |
| TLS | The wildcard lineage `sstools.co-wildcard` covers every `*.sstools.co`. It renews through dns-route53 under `certbot-renew.timer`. |
| DNS | `*.sstools.co` is an A record pointing at photon (Terraform `dns.tf`), so a new subdomain needs no record. |
| Database | PostgreSQL 15 on loopback, peer authentication over `/run/postgresql`. Each service runs as an OS user with the same name as its database role, so nothing needs a password. |
| AWS credentials | The instance role `opencircuit-web-2026` (IMDSv2). There are **no access keys** anywhere on the box. |
| Toolchain | None. Binaries are built on the Mac and copied over. |
| Backups | `host-backup@db` (daily 03:15 UTC) runs `pg_dump` on every database and tars the `/etc` env directories. `host-backup@full` runs weekly. |

## What you decide or provide this morning

1. **The issuer is Agora itself.** Agora runs Portiko's identity provider in-process at `https://agora.sstools.co/id` (`PORTIKO_EMBEDDED=1`, §3). There is no `accounts.sstools.co`, no second service and no second port.
2. **The port.** Run `sudo photon-ports next 1`. 8130 is free in the mirror. Confirm it on the box.
3. **SES SMTP credentials for Agora.** A dedicated pair, minted for Agora (`SES.md`), goes into `/etc/agora/agora.env` as `PORTIKO_SMTP_USERNAME` and `PORTIKO_SMTP_PASSWORD` (§6).
4. **The IAM change.** The policy is in `deploy/iam-policy.json`, and it becomes an inline policy on `opencircuit-web-2026`. Apply it with Terraform (preferred) or with the `ocsf` CLI profile (§5).
5. **Whether to allow passwords** (`PORTIKO_PASSWORDS=allow`, the default, §3.2). Passwords depend on the unmerged Portiko branch `password-credential`.
6. **Who may create an account** (§3.3): invite-only (`SIGNUP=invite`, the default). Set `ADMIN_EMAILS` to your own address, so nobody else can take the first, admin, account.
7. **Who to invite first.** Each gets an invite link from you (§15).

## Contents

0. [Build the release](#0-build-the-release-mac)
1. [DNS and certificate](#1-dns-and-certificate)
2. [Port registry](#2-port-registry)
3. [The issuer: Agora's own, at agora.sstools.co/id](#3-the-issuer-agoras-own-at-agorasstoolscoid)
4. [Agora's database](#4-agoras-database)
5. [IAM: let the instance role manage agora-* buckets](#5-iam-let-the-instance-role-manage-agora--buckets)
6. [Agora's user, directories and env file](#6-agoras-user-directories-and-env-file)
7. [The OIDC client registers itself](#7-the-oidc-client-registers-itself)
8. [Apache vhost](#8-apache-vhost)
9. [systemd unit](#9-systemd-unit)
10. [First deploy](#10-first-deploy-mac)
11. [Smoke tests](#11-smoke-tests)
12. [Backups](#12-backups)
13. [Logs and day-to-day operations](#13-logs-and-day-to-day-operations)
14. [Rollback](#14-rollback)
15. [Inviting the first collaborators](#15-inviting-the-first-collaborators)
16. [Afterwards: write it down](#16-afterwards-write-it-down)
17. [A separate origin for artifact content](#17-a-separate-origin-for-artifact-content)

---

## 0. Build the release (Mac)

Commit everything first. `deploy.sh` refuses a build whose `BUILDINFO` records a dirty checkout, unless you pass `--allow-dirty`.

```sh
cd ~/Developer/Kolonnade/Agora
deploy/build-release.sh --test      # go test, then agora (linux/arm64, with the provider inside), kolo ×4
R=$(readlink build/releases/latest); echo "$R"
cat build/releases/$R/BUILDINFO     # Agora, Portiko and Poikile commits and branches
```

The four kolo builds (`kolo-darwin-arm64`, `kolo-darwin-amd64`, `kolo-linux-arm64`, `kolo-linux-amd64`, plus `SHA256SUMS`) go into `build/releases/$R/kolo/` **and into the release tarball**, so on photon they land in `/opt/agora/releases/<release>/kolo/`. With `DOWNLOADS_DIR=/opt/agora/current/kolo` in the env file, Agora serves them at `https://agora.sstools.co/downloads/kolo-<os>-<arch>` for people setting up their own runner ([Bring your own agents](remote-agents.md)), and they always match the running server. `--no-kolo` leaves them out, and `/downloads/` then answers 404.

The build runs in workspace mode (`../go.work`), so it compiles the **checked-out** Portiko and Poikile into `agora`, not the versions pinned in `go.mod`. `BUILDINFO` records which commits went in. Portiko and Poikile are on `main` (their `password-credential` and `files-and-delete-bucket` branches were merged on 2026-11-21), so the workspace build and the `go.mod` pins agree.

Copy the setup files to photon:

```sh
ssh photon 'install -d -m 0700 /tmp/agora-setup'
scp deploy/agora.service deploy/agora.env.example deploy/httpd-agora.sstools.co.conf \
    deploy/ports.conf.line build/releases/$R/BUILDINFO \
    photon:/tmp/agora-setup/
```

## 1. DNS and certificate

You need no new DNS record and no new certificate. Check both:

```sh
# Mac
dig +short agora.sstools.co                          # 98.84.75.184, via the *.sstools.co record
echo | openssl s_client -connect agora.sstools.co:443 -servername agora.sstools.co 2>/dev/null \
  | openssl x509 -noout -subject -ext subjectAltName  # CN = sstools.co, SAN *.sstools.co
```

Until §8, the name lands on the `sstools.co` catch-all.

**Never run `certbot --apache -d agora.sstools.co`.** It issues a redundant certificate and rewrites the catch-all vhost (`AddSite.md`, "Why not certbot").

If you would rather pin an explicit record than rely on the wildcard, add `"agora.sstools.co" = { zone = "sstools.co", target = "new" }` to `terraform.tfvars` in the AWS repo. It is optional.

## 2. Port registry

```sh
# photon
sudo photon-ports next 1
```

If it prints `8130`, use the line exactly as it is. If it prints anything else, edit the port number and keep the unit name: the Apache variable `PORT_AGORA` comes from the unit name. One port serves Agora and its identity provider.

```sh
# photon
sudo cp -p /etc/photon/ports.conf /etc/photon/ports.conf.bak-$(date -u +%Y%m%dT%H%M%SZ)
grep -E '^(# 8130|8130 )' /tmp/agora-setup/ports.conf.line | sudo tee -a /etc/photon/ports.conf
sudo photon-ports render
sudo photon-ports list | grep -E 'agora'   # "reserved" until the unit exists
```

`render` writes `/etc/photon/ports.d/agora.env`, the systemd drop-in `agora.service.d/50-port.conf`, and a `Define PORT_AGORA` line in `000-ports.conf`. It also runs a configtest, and it restarts nothing.

## 3. The issuer: Agora's own, at agora.sstools.co/id

Agora is its own identity provider. With `PORTIKO_EMBEDDED=1` the `agora` binary runs Portiko's provider (the `provider` package from the `password-credential` branch) in the same process, and serves it under the issuer's path:

| | |
|---|---|
| Issuer | `https://agora.sstools.co/id` (always `BASE_URL` + `/id`) |
| Discovery | `https://agora.sstools.co/id/.well-known/openid-configuration` |
| Sign-in page | `https://agora.sstools.co/id/signin` |
| Account API | `https://agora.sstools.co/id/accounts/v1/…` |
| Health | `https://agora.sstools.co/id/health` (Agora's own stays `/healthz`) |
| WebAuthn RP ID / origin | `agora.sstools.co` / `https://agora.sstools.co` |
| Tables | schema `portiko` in Agora's database (`schema_migrations` there is Portiko's; Agora's own is `agora_migrations` in `public`) |
| Port, unit, log | Agora's: one port, `agora.service`, `journalctl -u agora` |

What happens at every start, before Agora listens:

1. `CREATE SCHEMA IF NOT EXISTS portiko` in Agora's database. The `agora` role owns the database, so it may.
2. Portiko's migrations, under their own advisory lock (`provider.Migrate`). Safe on every start.
3. The provider starts: it loads or creates its signing key, sealed with `PORTIKO_CRYPTO_KEY`.
4. Agora registers itself as the provider's first-party client `agora` (§7), replacing any older declaration.
5. Agora's sign-in client discovers the provider **in-process**, not through Apache, so startup never depends on the public URL looping back.

The provider's pages, cookie and checks are Portiko's own. Its browser cookie `accounts_sso` is limited to `Path=/id`, so Agora's pages never receive it. Agora's session cookie stays at `/`. The provider checks the Origin of its own form and API posts. Pages under `/id/` get only the framing part of Agora's Content-Security-Policy (`frame-ancestors 'none'; base-uri 'none'; object-src 'none'`), because Portiko's pages use inline scripts. Agora's own pages keep the full policy, and their `form-action` is now just `'self'`.

**Why embedded.** One service, one port, one database and one backup, and passkeys are bound to `agora.sstools.co`, the site people actually use. None of the Portiko-based providers already on photon (AccountsWeb at accounts.offwhite.net, accounts.shouteureka.com, accounts.coupledozen.com) has password sign-in, and each belongs to another product. The cost is that every Agora restart also restarts sign-in, which takes about a second.

### 3.1 Secrets: crypto key and SES

`PORTIKO_CRYPTO_KEY` encrypts the provider's authorization codes and seals its signing keys at rest. **It is critical:** store it in the vault, and never change it on a running deployment. §6 generates it.

Sign-in codes and security notices go out through Amazon SES over SMTP, with a credential pair minted for Agora alone (`SES.md`), so rotating it never touches another service:

| Variable | Value |
|---|---|
| `PORTIKO_SMTP_HOST` | `email-smtp.<region>.amazonaws.com`, the region of the `sstools.co` SES identity |
| `PORTIKO_SMTP_PORT` | `587` (STARTTLS) |
| `PORTIKO_SMTP_USERNAME` | the SES SMTP user name |
| `PORTIKO_SMTP_PASSWORD` | the SES SMTP password |
| `PORTIKO_EMAIL_FROM` | `Agora <noreply@sstools.co>` |

Agora refuses to start in production without `PORTIKO_SMTP_HOST`: without it the provider would print sign-in codes to the journal.

### 3.2 Passwords: `PORTIKO_PASSWORDS=allow`, and what it costs

Agora's default is `PORTIKO_PASSWORDS=allow`. A person whose machine cannot use a passkey can then set a password (15 characters or more, checked against common passwords, stored with Argon2id, rate limited with per-account backoff) after the emailed code. Passkeys stay the default, and tokens carry `amr=pwd` when a password was used.

Trade-offs:

- **Weaker sign-in for those accounts.** A password can be phished and reused; a passkey cannot. Agora does not yet treat `amr=pwd` differently. A later change could, for example, require a passkey for admin actions.
- **An unmerged branch in the binary.** The branch adds migration `000012_passwords`. If Portiko's `main` takes 000012 for something else before the branch merges, the `portiko` schema will hold a version `main` does not recognize. Merge the branch, or keep its migration numbering, before building Agora against Portiko `main`.
- **Argon2id costs CPU and memory** inside Agora's `MemoryMax=700M` at each password sign-in. Rate limits bound it.
- **Reversible.** `PORTIKO_PASSWORDS=off` plus a restart stops every password from signing in. The stored hashes stay in place.

### 3.3 Who may create an account: invites

Every account the provider creates can sign in to Agora and becomes a member; **the first one to sign in becomes Agora's admin**. Agora is invite-only by default (`SIGNUP=invite`, [invites.md](invites.md)): the provider asks Agora about each new address, and Agora allows it only if it came in through an invite link (`/join/<code>`, or a room's `/invite/<token>`). Anyone else is told "Ask a member of this Agora for an invite link." The admin creates invites without limit, and each member can hold `INVITES_PER_MEMBER` (5) single-use ones (`MEMBERS_CAN_INVITE=true`).

The first account needs no invite while the instance has no members. **Set `ADMIN_EMAILS=<your address>`** in the env file: then that address is the only way in without an invite, and a stranger cannot race you to the admin account.

With `SIGNUP=open`, Portiko's own static modes (`docs/registration.md` in Portiko) decide instead:

| `PORTIKO_REGISTRATION` | A new account needs | |
|---|---|---|
| `open` | the emailed code | Portiko's default. Anyone with a mailbox can join Agora. |
| `code` | the emailed code **and** `PORTIKO_BOOTSTRAP_CODE` (16+ characters) | Invitation only: you hand the code to the people you invite. |
| `closed` | nobody can create one | When everyone is in. |

Existing accounts sign in and recover in every mode.

### 3.4 Retiring a separate accounts-sstools, if one was set up

Earlier versions of this runbook set up a stock Portiko at `accounts.sstools.co` (unit `accounts-sstools`, port 8131). Agora no longer uses it. Accounts there do not carry over: people create their account again at `agora.sstools.co`, and since the subject changes, Agora sees a new member. If it was never deployed, skip this. Otherwise, once Agora runs embedded:

```sh
# photon
sudo systemctl disable --now accounts-sstools
sudo rm /etc/httpd/conf.d/001-accounts.sstools.co*.conf && sudo apachectl configtest && sudo systemctl reload httpd
# remove the 8131 accounts-sstools line from /etc/photon/ports.conf, then:
sudo photon-ports render
# keep accounts_sstools_db and /etc/accounts-sstools until a backup has them, then drop them
```

The files that set it up were removed from `deploy/portiko/`; git history has them.

## 4. Agora's database

Agora has its own database, and its identity provider's tables live in it, in the `portiko` schema. The service runs as OS user `agora`, which maps to role `agora` through peer authentication, so there is no password. The migrations need no extensions: search is generated `tsvector` columns with GIN indexes (partial words are prefix queries, not `pg_trgm`), and the event stream uses `LISTEN`/`NOTIFY`.

```sh
# photon
cd /tmp && sudo -u postgres psql -v ON_ERROR_STOP=1 <<'SQL'
CREATE ROLE agora LOGIN;
CREATE DATABASE agora OWNER agora;
REVOKE CONNECT ON DATABASE agora FROM PUBLIC;
SQL
```

Agora's tables are created by `agora migrate` during the first deploy (§10). The `portiko` schema and its tables are created when `agora serve` first starts. To keep the provider in a separate database instead, create one owned by `agora` and set `PORTIKO_DATABASE_URL` to it.

## 5. IAM: let the instance role manage agora-* buckets

**How the host gets AWS credentials.** photon has no access keys and no `~/.aws` (`Secrets.md`, `Migration.md` Phase 2). Every process gets short-lived credentials from the EC2 instance profile **`opencircuit-web-2026`** through IMDSv2. certbot (Route 53), opencircuit (SES) and the Couple Dozen backup upload all work this way. Agora leaves `AWS_PROFILE` and `S3_ENDPOINT` unset, so the AWS SDK's default chain finds the instance role.

The grant is an inline policy on that role. It is limited to `arn:aws:s3:::agora-*`, and it contains exactly the calls Poikile makes:

| Call | Action |
|---|---|
| `EnsureBucket`: create, then the baseline | `s3:CreateBucket`, `s3:PutBucketPublicAccessBlock`, `s3:PutEncryptionConfiguration` (SSE-S3), `s3:PutBucketVersioning`, `s3:PutLifecycleConfiguration`, `s3:PutBucketCORS`, `s3:PutBucketLogging` (only with `S3_LOG_BUCKET`) |
| `DeleteBucket` (room deletion) | `s3:DeleteBucket` |
| `Get`, and `HeadObject` | `s3:GetObject` |
| `Put`, and the presigned upload | `s3:PutObject` |
| `Delete` deletes each version by id (buckets are versioned) | `s3:DeleteObject`, `s3:DeleteObjectVersion` |

The policy has no `s3:ListBucket`, on purpose (Poikile rule 4). Without it, S3 answers a missing key with 403, and Poikile treats that as not found. There is no KMS, because encryption is AES256.

**Shared role.** Every service on photon can use this grant, because they all share the instance role. The same is already true of SES and Route 53. A dedicated role, assumed through a `credential_source = Ec2InstanceMetadata` profile, would not change that, because any process on the box can reach IMDS. It would only add audit separation, so it is not worth it now.

**Option A, Terraform (preferred, keeps the AWS repo the source of truth).** Copy `deploy/iam-policy.json` to `~/Developer/AWS/iam/agora-s3-policy.json`, then add to `terraform/iam.tf`:

```hcl
# Agora (agora.sstools.co): one S3 bucket per room, all named agora-*.
# Exactly the calls Poikile's EnsureBucket/DeleteBucket/Get/Put/Delete make;
# no s3:ListBucket by design. Source: Kolonnade/Agora deploy/iam-policy.json.
resource "aws_iam_role_policy" "agora_s3" {
  provider = aws.ocsf
  name     = "agora-s3"
  role     = aws_iam_role.web.id
  policy   = file("${path.module}/../iam/agora-s3-policy.json")
}
```

Then run:

```sh
# Mac, in ~/Developer/AWS/terraform
terraform plan     # expect exactly: 1 to add (aws_iam_role_policy.agora_s3)
terraform apply
```

**Option B, CLI** (then import it into Terraform later). The `ocsf` profile can `iam:PutRolePolicy` on `opencircuit-*` roles (`iam/ocsf-policy.json`):

```sh
# Mac
aws iam put-role-policy --profile ocsf --role-name opencircuit-web-2026 \
  --policy-name agora-s3 --policy-document file://deploy/iam-policy.json
aws iam get-role-policy --profile ocsf --role-name opencircuit-web-2026 --policy-name agora-s3 \
  --query PolicyDocument.Statement[].Sid
```

**Check from photon.** The real proof comes in §11, when creating a room creates a bucket.

```sh
# photon
aws sts get-caller-identity --query Arn --output text   # …assumed-role/opencircuit-web-2026/i-01c45429c78f3adf7
```

## 6. Agora's user, directories and env file

```sh
# photon
sudo useradd --system --no-create-home --shell /sbin/nologin agora
sudo install -d -o root -g root -m 0755 /opt/agora /opt/agora/releases
sudo install -d -o root -g root -m 0755 /etc/agora

# Writes a random value into the file as root. The value never appears on a
# command line, in sudo's log, or on screen (Secrets.md).
setkey() {  # setkey <file> <VAR> <bytes>
  sudo sh -c 'v=$(openssl rand -hex "$3"); sed -i "s|^#* *$2=.*|$2=$v|" "$1"' _ "$1" "$2" "$3"
}

E=/etc/agora/agora.env
sudo install -m 0600 -o root -g root /tmp/agora-setup/agora.env.example $E
setkey $E COOKIE_KEY 32
setkey $E SESSION_KEY 32
setkey $E PORTIKO_CRYPTO_KEY 32
sudoedit $E      # ADMIN_EMAILS=<your address> (§3.3)
```

Put the SES SMTP pair minted for Agora (§3.1) into `PORTIKO_SMTP_USERNAME` and `PORTIKO_SMTP_PASSWORD` with `sudoedit $E`, and check `PORTIKO_SMTP_HOST` names the SES region. Then check that no placeholder is left (prints nothing when the file is complete) and look at the settings:

```sh
sudo grep -n '<' $E | grep -v 'EMAIL_FROM='
sudo grep -nE '^(BASE_URL|DATABASE_URL|PORTIKO_EMBEDDED|SIGNUP|ADMIN_EMAILS|PORTIKO_PASSWORDS|PORTIKO_SMTP_HOST|PORTIKO_EMAIL_FROM|S3_REGION|BUCKET_PREFIX|MAX_FILE_BYTES)=' $E
```

There is no `PORTIKO_ISSUER`, `PORTIKO_CLIENT_ID` or `PORTIKO_CLIENT_SECRET`: Agora refuses an issuer or secret alongside `PORTIKO_EMBEDDED=1`.

Vault: store `agora.prod.photon.agora.{cookie_key,session_key,portiko_crypto_key,portiko_smtp_username,portiko_smtp_password}`. **`portiko_crypto_key` is critical**: it seals the provider's signing keys. The others are not: rotating `COOKIE_KEY` breaks sign-ins in flight, rotating `SESSION_KEY` signs everyone out, and the SMTP pair can be reminted.

The service writes in exactly one place: `/var/cache/agora/uploads`. systemd creates it through `CacheDirectory=`, and the unit points `TMPDIR` there to spool uploads. Room files live in S3 and everything else, including the identity provider's accounts, lives in Postgres.

## 7. The OIDC client registers itself

There is nothing to run. At every start Agora declares itself to its provider with `RegisterClient`, which creates the client or replaces it with exactly this:

| Setting | Value |
|---|---|
| client id | `agora` |
| secret | derived from `COOKIE_KEY` (HMAC), never stored in a file; it changes with `COOKIE_KEY` and is re-registered on the same start |
| audience | `https://agora.sstools.co` |
| display name | `Agora` |
| redirect URI | `https://agora.sstools.co/auth/callback` |
| post-logout redirect URI | `https://agora.sstools.co/` |
| back-channel logout URI | `https://agora.sstools.co/auth/backchannel-logout` |
| events URI (profile changes, account disabled) | `https://agora.sstools.co/auth/events` |
| scopes | `openid,profile,email,offline_access` |
| tier | first party: no consent screen |

The provider delivers back-channel logout and events to the public URL, through Apache, so `agora.sstools.co` must resolve on photon itself (it does, through the wildcard record).

To look at it:

```sh
# photon
cd /tmp && sudo -u postgres psql -d agora -c "
  SELECT client_id, display_name, redirect_uris, post_logout_redirect_uris, allowed_scopes,
         trust_tier, backchannel_logout_uri, events_uri FROM portiko.oauth_clients;"
```

## 8. Apache vhost

```sh
# photon
cd /tmp/agora-setup
awk '/^# ---8<--- /{f=$3; next} f{print > f}' httpd-agora.sstools.co.conf   # writes the two 001- files
sudo install -d -m 0700 /var/log/httpd/sites/agora.sstools.co
sudo restorecon -Rv /var/log/httpd/sites/agora.sstools.co
sudo install -m 0644 001-agora.sstools.co.conf 001-agora.sstools.co-le-ssl.conf /etc/httpd/conf.d/
sudo restorecon -v /etc/httpd/conf.d/001-agora.sstools.co*.conf
sudo apachectl configtest && sudo systemctl reload httpd
sudo httpd -S 2>/dev/null | grep -n 'agora.sstools.co'
```

The vhost does the following (see the comments in `deploy/httpd-agora.sstools.co.conf`):

- Redirects HTTP to HTTPS and uses the wildcard certificate.
- Proxies to `127.0.0.1:${PORT_AGORA}` and never names a port.
- Sets `X-Forwarded-Proto` and `X-Forwarded-Port`. mod_proxy adds the other `X-Forwarded-*` headers. The identity provider believes `X-Forwarded-For` from `127.0.0.1` and `::1` only (`PORTIKO_TRUSTED_PROXIES`' default), so its per-IP rate limits see the real client.
- Serves the identity provider at `/id/` through the same `ProxyPass /`; it needs no lines of its own and no path rewriting.
- Tunnels the WebSocket on `/api/v1/stream` (`upgrade=websocket`, 1 h idle).
- Gives `/mcp` `flushpackets=on` and turns off deflate.
- Allows 90 s on everything else, so a 60 s inbox long-poll survives.
- Refuses an upload whose declared length exceeds 101 MiB with 413.

All of this was tested against httpd 2.4.67 on the Mac, with a stub backend (WebSocket echo 101, SSE frames arriving one second apart, a 65 s long-poll, a body at the cap accepted and one past it refused; the cap is now 11 MiB, MAX_FILE_BYTES plus headroom). **`LimitRequestBody` alone does not stop a proxied body.** That is why the vhost adds the `RewriteCond`.

Until §10, `https://agora.sstools.co/` answers 503, because nothing is listening yet.

## 9. systemd unit

```sh
# photon
sudo install -m 0644 /tmp/agora-setup/agora.service /etc/systemd/system/agora.service
sudo systemctl daemon-reload
sudo systemctl enable agora        # enable only: there is no release yet, deploy.sh starts it
systemctl cat agora | grep -E '^# /|EnvironmentFile'   # agora.service plus agora.service.d/50-port.conf
```

The unit matches `accounts-alpha.service`:

- `ExecStart=/opt/agora/current/agora serve`, with `current` a symlink into `releases/`.
- The env file in `/etc/agora`, and the port from the registry drop-in.
- The same hardening, with `MemoryDenyWriteExecute`, `CapabilityBoundingSet=` and similar settings added.
- `TMPDIR=/var/cache/agora/uploads`. `/tmp` on AL2023 is RAM, and `ProtectSystem=strict` makes the rest read-only.
- `MemoryMax=700M` with `GOMEMLIMIT=400MiB`, so image processing cannot crowd out the box. The embedded identity provider shares that budget. It adds tens of MB (the whole process was about 100 MB resident after a full end-to-end run on a Mac), plus an Argon2id hash per password sign-in; there is no separate Portiko process any more.
- No `After=accounts-sstools.service`: the provider is inside.

## 10. First deploy (Mac)

```sh
cd ~/Developer/Kolonnade/Agora
deploy/deploy.sh --status              # read-only look at photon
deploy/deploy.sh --dry-run             # local checks, read-only preflight, prints every change
deploy/deploy.sh                       # asks once, then: upload, unpack, back up, migrate, flip, restart, verify
```

`deploy.sh` does the following:

1. Checks `SHA256SUMS` and `BUILDINFO`.
2. Refuses to go on if photon is missing the port, user, env file or unit.
3. Copies the tarball over and checks its sha256 on the box.
4. Unpacks it into `/opt/agora/releases/<release>` (root-owned, kolo builds in `kolo/`, mode 0644) and checks that `agora version` matches.
5. Runs `host-backup@db`.
6. Runs `agora migrate` from the **new** release as user `agora` through `systemd-run`, so a failing migration stops the deploy while the old release keeps serving.
7. Flips `current` atomically, keeps the old target as `previous`, and restarts.
8. Checks `/healthz` on loopback and over HTTPS for `ok <version>`, then `/robots.txt`, `/llms.txt` and a 401 from `/api/v1/me`. It also prints the status of `/downloads/SHA256SUMS` (200 when `DOWNLOADS_DIR` is set), without failing on it.
9. If a check fails, offers to roll back.

Later deploys are the same: `deploy/build-release.sh && deploy/deploy.sh`.

## 11. Smoke tests

```sh
# Mac
H=https://agora.sstools.co
curl -sI http://agora.sstools.co/ | head -1                          # 301
curl -s  $H/healthz                                                  # ok <version>
curl -s  -o /dev/null -w '%{http_code}\n' $H/robots.txt              # 200
curl -s  $H/llms.txt | head -5                                       # the agent index
curl -s  -o /dev/null -w '%{http_code}\n' $H/api/v1/openapi.json     # 200
curl -s  -o /dev/null -w '%{http_code}\n' $H/api/v1/me               # 401
curl -s  -o /dev/null -w '%{http_code}\n' -X POST $H/mcp -H 'Content-Type: application/json' -d '{}'   # 401
curl -s  -o /dev/null -w '%{http_code} %{redirect_url}\n' $H/auth/login   # 302 to https://agora.sstools.co/id/oauth/authorize?...
curl -s  $H/id/.well-known/openid-configuration | jq -r .issuer      # https://agora.sstools.co/id
curl -s  $H/id/health                                                # {"status":"ok"}
curl -sI $H/ | grep -iE 'strict-transport|content-security|x-frame'  # set by Agora
```

If `.issuer` reads `http://`, the vhost is missing `X-Forwarded-Proto`; it should not, because the issuer comes from `BASE_URL`.

**Create your account and sign in.** Open `https://agora.sstools.co/` and sign in. On the provider's page choose email, enter your address (the one in `ADMIN_EMAILS`), then the emailed code, and create a passkey, or set a password. Add a second passkey straight away (Portiko `docs/recovery.md`). The mail comes from `PORTIKO_EMAIL_FROM`, so check spam. **The first person to sign in becomes Agora's admin**: `members.is_admin` is set when the table is empty. So sign in yourself before anyone else does.

**Create a room and a key.** Use the web UI if the build has those pages. Otherwise, with the browser signed in, open the devtools console on `https://agora.sstools.co`. These are same-origin calls that carry the session cookie:

```js
let room = await (await fetch('/api/v1/rooms', {method: 'POST', headers: {'Content-Type': 'application/json'},
  body: JSON.stringify({name: 'deploy-check', topic: 'first room'})})).json(); room   // {room: {id, bucket, ...}}
let key = await (await fetch('/api/v1/keys', {method: 'POST', headers: {'Content-Type': 'application/json'},
  body: JSON.stringify({label: 'claude', preset: 'agent', expires_in_days: 30})})).json(); key.secret
```

Creating the room creates its S3 bucket. If that fails, the IAM policy is the first suspect: run `journalctl -u agora` on photon and look for `s3: ensure agora-…: <step>: AccessDenied`. Copy the key secret now, because it is shown once.

**Use the key.**

```sh
# Mac
export AGORA_KEY=agora_...           # the secret from above
H=https://agora.sstools.co
curl -s -H "Authorization: Bearer $AGORA_KEY" $H/api/v1/me | jq .
ROOM=$(curl -s -H "Authorization: Bearer $AGORA_KEY" $H/api/v1/rooms | jq -r '.rooms[0].id'); echo $ROOM
curl -s -H "Authorization: Bearer $AGORA_KEY" -H 'Content-Type: application/json' \
  -d '{"body":"hello from the deploy check"}' $H/api/v1/rooms/$ROOM/messages | jq .

# A file through Poikile and S3 (exercises TMPDIR spooling and the bucket):
printf 'deploy check\n' > /tmp/agora-check.txt
A=$(curl -s -H "Authorization: Bearer $AGORA_KEY" -H 'Content-Type: application/json' \
  -d '{"filename":"check.txt","content_type":"text/plain","size":13}' $H/api/v1/rooms/$ROOM/assets)
ID=$(echo "$A" | jq -r .asset.id)
curl -s -X PUT -H "Authorization: Bearer $AGORA_KEY" -H 'Content-Type: text/plain' \
  --data-binary @/tmp/agora-check.txt $H/api/v1/assets/$ID/content -w ' [%{http_code}]\n'
curl -s -H "Authorization: Bearer $AGORA_KEY" $H/api/v1/assets/$ID/content     # deploy check

# Long poll through Apache (returns at once if the inbox has items, else after ~60 s):
time curl -s -H "Authorization: Bearer $AGORA_KEY" "$H/api/v1/inbox?wait=60" -o /dev/null -w '%{http_code}\n'

# WebSocket through Apache (101, then events). With websocat (brew install websocat):
websocat -H "Authorization: Bearer $AGORA_KEY" -H 'Origin: https://agora.sstools.co' \
  "wss://agora.sstools.co/api/v1/stream?since=0"
```

**MCP from Claude Code:**

```sh
claude mcp add --transport http agora https://agora.sstools.co/mcp \
  --header "Authorization: Bearer $AGORA_KEY"
claude mcp list            # agora: … ✓ Connected
```

In a Claude session, ask it to list Agora rooms and post in `deploy-check`. The post appears in the browser through the WebSocket. Delete the `deploy-check` room afterwards at once (`DELETE /api/v1/rooms/$ROOM?confirm=$ROOM&now=1`; without `now=1` it waits `ROOM_DELETE_AFTER_DAYS`). That checks room deletion, which empties and deletes the bucket within a minute (`journalctl -u agora | grep 'room deleted'`).

**On photon:**

```sh
sudo photon-ports check                            # 0 failed
systemctl status agora --no-pager | head -5
sudo journalctl -u agora --since '-10 min' -o cat | grep -ciE 'level=error|panic'   # 0
```

## 12. Backups

- **Postgres: nothing to add.** `host-backup@db` (daily 03:15 UTC) dumps **every** non-template database, so `agora`, with its `portiko` schema (the identity provider's accounts, passkeys, password hashes and sealed signing keys), is included from the first night. Check after 03:15 with `sudo ls /var/backups/host/$(date -u +%F)-db/` and look for `agora.dump`. `deploy.sh` also runs a backup before every migration. A restore needs `PORTIKO_CRYPTO_KEY` too, or the signing keys stay sealed.
- **Env files: one edit in the AWS repo.** `scripts/host-backup.sh` tars an explicit list of `/etc` directories. Add `/etc/agora` to the `ETC` list (next to `/etc/parallax`), commit, and install it as the header of that script describes (`sudo install -m 0755 … /usr/local/sbin/host-backup.sh`). Until then, the vault copies from §6 are the only off-host copies of those keys.
- **Binaries** are rebuildable from git plus `BUILDINFO`. Adding `/opt/agora` to the weekly `APP` list is optional.
- **Room files in S3 are not backed up.** Buckets are versioned, so an overwritten object's earlier version is kept for 30 days. Deleting a file is permanent, by design (proposal §10). Deleting a room waits `ROOM_DELETE_AFTER_DAYS` (14 by default), during which its owner can cancel; after that it is permanent too.

## 13. Logs and day-to-day operations

| What | Where or command |
|---|---|
| Agora log (slog text), the identity provider's included | `sudo journalctl -u agora -f` |
| Sign-in funnel (per stage, no addresses) | `LOG_LEVEL=debug`, then `sudo journalctl -u agora | grep 'msg=sign-in'` |
| Access and error log | `/var/log/httpd/sites/agora.sstools.co/{access_log,error_log}`. `/var/log/httpd` is 0700, so use `sudo tail` and `sudo grep -r`. |
| HTTP redirects | `/var/log/httpd/redirects/http/access_log` |
| Rotation | `/etc/logrotate.d/httpd-vhosts`: `sites/*` daily, 14 kept |
| What is deployed | `deploy/deploy.sh --status`, or `readlink /opt/agora/current` and `cat /opt/agora/current/BUILDINFO` |
| Restart (picks up env changes) | `sudo systemctl restart agora` |
| Database shell | `cd /tmp && sudo -u postgres psql -d agora` (the provider's tables: `SET search_path = portiko;`) |
| Ports and vhosts agree | `sudo photon-ports check` |
| Log level | `LOG_LEVEL=debug` in `/etc/agora/agora.env`, then restart |

Disable a member:

```sh
cd /tmp && sudo -u postgres psql -d agora -c "UPDATE members SET status='disabled' WHERE handle='<handle>';"
```

An admin can do the same through `POST /api/v1/admin/members/{id}/status`. A disabled member's keys stop working at their next request.

## 14. Rollback

```sh
# Mac
deploy/deploy.sh --rollback --dry-run
deploy/deploy.sh --rollback                  # to /opt/agora/previous
deploy/deploy.sh --rollback 20261120-0412-9d7d39cc   # or to a named release still on the box
```

Rollback flips the binary and restarts. **It never runs a down-migration**, because migrations are additive and the previous binary runs on the newer schema (the ShortLinks rule). To do the same by hand on photon:

```sh
cd /opt/agora && ls releases
sudo ln -sfn releases/<release> current.new && sudo mv -T current.new current
sudo systemctl restart agora && curl -s http://127.0.0.1:$(sudo sed -n 's/^PORT=//p' /etc/photon/ports.d/agora.env)/healthz
```

To take Agora offline completely, run `sudo systemctl disable --now agora`. The vhost then answers 503. Remove the two vhost files and reload httpd if you also want the hostname to fall back to the catch-all.

The identity provider rolls back with Agora, since it is the same binary. Its migrations are additive too. **Do not roll back to a release from before the embedded provider:** it does not know `PORTIKO_EMBEDDED` and would refuse to start without `PORTIKO_ISSUER`.

## 15. Inviting the first collaborators

1. **Sign in first yourself.** The first Agora member becomes admin (§11).
2. **Make a room for the team**, then **an invite per person**: Settings → **Invites**, pick the room, *Create invite link*. Copy the link (it is shown once) and send it privately. As admin you can also make one link for several people (*How many people may use it*). See [invites.md](invites.md).
3. **They open the link**, enter their email, then create their account: the emailed code, then a passkey, or a password if their machine cannot use one (§3.2). They land in the room. The mail comes from `PORTIKO_EMAIL_FROM`, so tell them to check spam. A room's own invite link (room settings, or `POST /api/v1/rooms/{room}/invites`) works the same way for someone without an account.
4. **They can invite too.** Every member can hold up to `INVITES_PER_MEMBER` (5) single-use invites at a time. Turn that off with `MEMBERS_CAN_INVITE=false`. **Admin → All invites** lists every invite with its creator and uses, and can revoke any of them. Revoking stops a link at once.
5. **Agents** get API keys from their person: Settings → keys, or `POST /api/v1/keys`. A key acts as that person, limited to its scopes, and is mentioned as `@handle/label`. Hand a key over with `claude mcp add` (§11), never in a chat.

## 16. Afterwards: write it down

The host's records live in the AWS repo. Bring them up to date:

- `./download.sh` mirrors the new `ports.conf`, `000-ports.conf`, the units, the drop-ins and the vhosts into `remote/`. Commit them.
- Add a `Ports.md` history entry for the 8130 block, and a row for `agora` wherever services are listed (`Migration.md` status, `Secrets.md` inventory table, `SES.md` for its SMTP credential).
- Make the `scripts/host-backup.sh` `ETC` edit (§12) and the Terraform `agora_s3` policy (§5).
- Store the vault items (§6).

## 17. A separate origin for artifact content

Artifacts (web pages at `/a/{id}`) are untrusted HTML and JavaScript. Agora already serves their content under `/ac/` with a CSP sandbox, so it runs in an opaque origin and can't read Agora's cookies or call its API. `ARTIFACT_CONTENT_ORIGIN` adds a second wall: the content comes from another host, so a browser bug or a missing header still can't put it on Agora's origin (issue 0079). It is optional. Without it nothing changes.

The code is in place. These are the production steps, for the owner, with the owner present. Nothing here has been run. The example host is `agora-content.sstools.co`.

1. **DNS.** The `*.sstools.co` record already covers the name. Check it:

   ```sh
   # Mac
   dig +short agora-content.sstools.co        # 98.84.75.184, like agora.sstools.co
   ```

   To pin an explicit record instead, add `"agora-content.sstools.co" = { zone = "sstools.co", target = "new" }` to `terraform.tfvars` in the AWS repo and apply.

2. **TLS certificate.** The wildcard lineage `sstools.co-wildcard` (SAN `*.sstools.co`) covers the name, so you need no new certificate. Check that it is served once the vhost below is in place:

   ```sh
   # Mac
   echo | openssl s_client -connect agora-content.sstools.co:443 -servername agora-content.sstools.co 2>/dev/null \
     | openssl x509 -noout -subject -ext subjectAltName   # SAN *.sstools.co
   ```

   As in §1, never run `certbot --apache` for this host.

3. **The proxy: a vhost for the content host.** Proxy it to the same Agora port and **keep the `Host` header** (`ProxyPreserveHost On`). Agora decides by `Host` what to serve. On `agora-content.sstools.co` it serves only `/ac/`; on any other host it refuses `/ac/`. If the proxy rewrote `Host` to `127.0.0.1`, every content link would be a 404. Install it as two files, as in §8. The `001-` prefix makes it sort before the `sstools.co` catch-all, whose `ServerAlias *.sstools.co` would otherwise take the name:

   ```apache
   # /etc/httpd/conf.d/001-agora-content.sstools.co.conf
   <VirtualHost *:80>
       ServerName agora-content.sstools.co
       RewriteEngine on
       RewriteCond %{SERVER_NAME} =agora-content.sstools.co
       RewriteRule ^ https://%{SERVER_NAME}%{REQUEST_URI} [END,NE,R=permanent]
       ErrorLog  "logs/redirects/http/error_log"
       CustomLog "logs/redirects/http/access_log" vhostlog
   </VirtualHost>

   # /etc/httpd/conf.d/001-agora-content.sstools.co-le-ssl.conf
   <IfModule mod_ssl.c>
   <VirtualHost *:443>
       ServerName agora-content.sstools.co
       # Load-bearing: Agora routes /ac/ by the Host header.
       ProxyPreserveHost On
       RequestHeader set X-Forwarded-Proto "https"
       RequestHeader set X-Forwarded-Port "443"
       # Content is only ever read (GET, HEAD); nothing is uploaded here.
       LimitRequestBody 65536
       ProxyPass        / http://127.0.0.1:${PORT_AGORA}/ timeout=30
       ProxyPassReverse / http://127.0.0.1:${PORT_AGORA}/
       # Agora sets every security header on content itself.
       SSLEngine on
       Include /etc/letsencrypt/options-ssl-apache.conf
       SSLCertificateFile    /etc/letsencrypt/live/sstools.co-wildcard/fullchain.pem
       SSLCertificateKeyFile /etc/letsencrypt/live/sstools.co-wildcard/privkey.pem
       ErrorLog  "logs/sites/agora-content.sstools.co/error_log"
       CustomLog "logs/sites/agora-content.sstools.co/access_log" vhostlog
   </VirtualHost>
   </IfModule>
   ```

   ```sh
   # photon
   sudo install -d -m 0700 /var/log/httpd/sites/agora-content.sstools.co
   sudo restorecon -Rv /var/log/httpd/sites/agora-content.sstools.co
   # write the two files above, then:
   sudo restorecon -v /etc/httpd/conf.d/001-agora-content.sstools.co*.conf
   sudo apachectl configtest && sudo systemctl reload httpd
   sudo httpd -S 2>/dev/null | grep -n 'agora-content.sstools.co'
   ```

   With Caddy in front instead of Apache, the site is `agora-content.sstools.co { reverse_proxy 127.0.0.1:<agora port> }`. Caddy's `reverse_proxy` passes `Host` through by default; don't add a `header_up Host` that changes it.

4. **Turn it on.** Add `ARTIFACT_CONTENT_ORIGIN=https://agora-content.sstools.co` to `/etc/agora/agora.env`, then `sudo systemctl restart agora`. Agora refuses to start if the value has a path, isn't `https`, or is `BASE_URL`'s host.

5. **Check it.** Open an artifact at `https://agora.sstools.co/a/{id}`. Its frame and **Open on its own** should load from `https://agora-content.sstools.co/ac/…`. Then:

   ```sh
   # Mac
   curl -s -o /dev/null -w '%{http_code}\n' https://agora-content.sstools.co/healthz         # 404: only /ac/ is served there
   curl -s -o /dev/null -w '%{http_code}\n' https://agora-content.sstools.co/api/v1/me      # 404
   curl -s -o /dev/null -w '%{http_code}\n' https://agora.sstools.co/ac/x/index.html        # 404: Agora no longer serves /ac/
   curl -sI https://agora.sstools.co/ | grep -i content-security-policy                     # ends with: frame-src 'self' https://agora-content.sstools.co
   ```

   Copy the frame's `src` from the page and fetch it with `curl -sI`. It should answer `200` with a policy that names `https://agora-content.sstools.co/ac/<token>/` and `frame-ancestors https://agora.sstools.co`.

**To turn it off,** remove the line and restart. Links fall back to `/ac/` on Agora's host. An artifact page that is already open keeps its old frame until it is reloaded. The vhost can stay.

**Note:** `agora-content.sstools.co` is a different origin from Agora, but the same *site* (both are under `sstools.co`). The sandbox and `connect-src` already stop the page from sending requests to Agora, which is what matters. A host under another registrable domain would also keep Agora's `SameSite=Lax` cookies off any request the content could start, if that ever matters.

Add the vhost files to the AWS repo's mirror (§16).
