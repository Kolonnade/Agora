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

1. **The issuer.** The recommendation is a new, stock Portiko at `accounts.sstools.co`, set up in §3. The fallback is `accounts.shouteureka.com`, which gives passkeys only (§3B). The reasons are in §3.
2. **The ports.** Run `sudo photon-ports next 2`. 8130 and 8131 are free in the mirror. Confirm them on the box.
3. **SES SMTP credentials for the new Portiko.** Either reuse the pair already in `/etc/shortlinks/config.env`, or mint a dedicated one. §3.3 explains both.
4. **The IAM change.** The policy is in `deploy/iam-policy.json`, and it becomes an inline policy on `opencircuit-web-2026`. Apply it with Terraform (preferred) or with the `ocsf` CLI profile (§5).
5. **Whether to allow passwords** (`PASSWORDS=allow`, §3.4). Passwords depend on the unmerged Portiko branch `password-credential`.
6. **Who to invite first.** They get the invitation code and an Agora room invite link (§15).

## Contents

0. [Build the release](#0-build-the-release-mac)
1. [DNS and certificate](#1-dns-and-certificate)
2. [Port registry](#2-port-registry)
3. [The issuer: a stock Portiko at accounts.sstools.co](#3-the-issuer-a-stock-portiko-at-accountssstoolsco)
4. [Agora's database](#4-agoras-database)
5. [IAM: let the instance role manage agora-* buckets](#5-iam-let-the-instance-role-manage-agora--buckets)
6. [Agora's user, directories and env file](#6-agoras-user-directories-and-env-file)
7. [Register Agora as an OIDC client](#7-register-agora-as-an-oidc-client)
8. [Apache vhost](#8-apache-vhost)
9. [systemd unit](#9-systemd-unit)
10. [First deploy](#10-first-deploy-mac)
11. [Smoke tests](#11-smoke-tests)
12. [Backups](#12-backups)
13. [Logs and day-to-day operations](#13-logs-and-day-to-day-operations)
14. [Rollback](#14-rollback)
15. [Inviting the first collaborators](#15-inviting-the-first-collaborators)
16. [Afterwards: write it down](#16-afterwards-write-it-down)

---

## 0. Build the release (Mac)

Commit everything first. `deploy.sh` refuses a build whose `BUILDINFO` records a dirty checkout, unless you pass `--allow-dirty`.

```sh
cd ~/Developer/Kolonnade/Agora
deploy/build-release.sh --test      # go test, then agora (linux/arm64), portiko (linux/arm64), kolo ×4
R=$(readlink build/releases/latest); echo "$R"
cat build/releases/$R/BUILDINFO     # Agora, Portiko and Poikile commits and branches
```

The build runs in workspace mode (`../go.work`), so it compiles the **checked-out** Portiko and Poikile, not the versions pinned in `go.mod`. `BUILDINFO` records which commits went in. Portiko must be on `password-credential` and Poikile on `files-and-delete-bucket` (or on whatever those branches have since merged into).

Copy the setup files to photon:

```sh
ssh photon 'install -d -m 0700 /tmp/agora-setup'
scp deploy/agora.service deploy/agora.env.example deploy/httpd-agora.sstools.co.conf \
    deploy/ports.conf.line deploy/portiko/accounts-sstools.service \
    deploy/portiko/accounts-sstools.env.example deploy/portiko/httpd-accounts.sstools.co.conf \
    build/releases/$R/portiko/portiko build/releases/$R/BUILDINFO \
    photon:/tmp/agora-setup/
echo "release: $R"     # you will need it on photon in §3.5
```

## 1. DNS and certificate

You need no new DNS record and no new certificate. Check both:

```sh
# Mac
dig +short agora.sstools.co accounts.sstools.co      # both 98.84.75.184, via the *.sstools.co record
echo | openssl s_client -connect agora.sstools.co:443 -servername agora.sstools.co 2>/dev/null \
  | openssl x509 -noout -subject -ext subjectAltName  # CN = sstools.co, SAN *.sstools.co
```

Until §8, both names land on the `sstools.co` catch-all.

**Never run `certbot --apache -d agora.sstools.co`.** It issues a redundant certificate and rewrites the catch-all vhost (`AddSite.md`, "Why not certbot").

If you would rather pin an explicit record than rely on the wildcard, add `"agora.sstools.co" = { zone = "sstools.co", target = "new" }` to `terraform.tfvars` in the AWS repo. It is optional.

## 2. Port registry

```sh
# photon
sudo photon-ports next 2
```

If it prints `8130 8131`, use the lines exactly as they are. If it prints anything else, edit the two port numbers and keep the unit names: the Apache variables `PORT_AGORA` and `PORT_ACCOUNTS_SSTOOLS` come from the unit names. If you use the §3B fallback, leave out the `accounts-sstools` line.

```sh
# photon
sudo cp -p /etc/photon/ports.conf /etc/photon/ports.conf.bak-$(date -u +%Y%m%dT%H%M%SZ)
grep -E '^(# 8130|8130 |8131 )' /tmp/agora-setup/ports.conf.line | sudo tee -a /etc/photon/ports.conf
sudo photon-ports render
sudo photon-ports list | grep -E 'agora|accounts-sstools'   # both "reserved" until the units exist
```

`render` writes `/etc/photon/ports.d/{agora,accounts-sstools}.env`, the systemd drop-ins `…service.d/50-port.conf`, and `Define PORT_…` lines in `000-ports.conf`. It also runs a configtest, and it restarts nothing.

## 3. The issuer: a stock Portiko at accounts.sstools.co

### Why a new provider, and not one that already runs on photon

photon runs three Portiko-based providers today. Each one is **AccountsWeb**: Portiko embedded in the CommunityPlatform's own binary, with its own sign-in templates.

| Provider | Role | Fit for Agora |
|---|---|---|
| `accountsweb` at accounts.offwhite.net | Standalone cross-domain **prototype**, "used for debugging" (CommunityPlatform `BringingItTogether.md` D-1a) | No. It is a prototype, its decision record says to leave it alone, and it has no password UI. |
| `accounts-alpha` at accounts.shouteureka.com | Couple Dozen **development / pre-prod** (`Domains.md`) | It works for passkeys. Agora's people would hold accounts in a product's dev identity database, and its uptime would follow that environment's churn. |
| `accounts-coupledozen` at accounts.coupledozen.com | Couple Dozen **production** | No. That is a product's real users. |

Agora's password sign-in needs Portiko's `password-credential` branch **and** a sign-in page that offers the password. Stock Portiko's `provider/templates/signin.html` has it. AccountsWeb's `templates/signin.html` does not. Turning passwords on in any of the three would mean an AccountsWeb rebuild, template work, and `PASSWORDS=allow` for every Couple Dozen user of that provider.

A dedicated stock `portiko serve` avoids all of that:

- It runs the branch unmodified.
- `PASSWORDS=allow` affects only sstools.co tools.
- The CommunityPlatform providers stay untouched.
- Kolonnade gets to dogfood the `portiko` command itself, which is the point of Agora (`docs/proposal.md` §1).

The cost is one more small Go service and database, about 10 MB resident, set up with the same pattern as `accounts-alpha`.

**Recommendation:** `accounts.sstools.co`, unit `accounts-sstools`, port 8131. Its WebAuthn RP ID is `accounts.sstools.co`, so passkeys made there are not shared with any other provider.

### 3.1 User and directories

```sh
# photon
sudo useradd --system --no-create-home --shell /sbin/nologin accounts-sstools
sudo install -d -o root -g root -m 0755 /opt/accounts-sstools /opt/accounts-sstools/releases
sudo install -d -o root -g root -m 0755 /etc/accounts-sstools
```

### 3.2 Database

```sh
# photon
cd /tmp && sudo -u postgres psql -v ON_ERROR_STOP=1 <<'SQL'
CREATE ROLE "accounts-sstools" LOGIN;
CREATE DATABASE accounts_sstools_db OWNER "accounts-sstools";
REVOKE CONNECT ON DATABASE accounts_sstools_db FROM PUBLIC;
SQL
```

### 3.3 Env file

The helper below writes a random value into the file **as root**. The value never appears on a command line, in sudo's log, or on screen (`Secrets.md`).

```sh
# photon: paste once per shell
setkey() {  # setkey <file> <VAR> <bytes>
  sudo sh -c 'v=$(openssl rand -hex "$3"); sed -i "s|^$2=.*|$2=$v|" "$1"' _ "$1" "$2" "$3"
}

E=/etc/accounts-sstools/accounts-sstools.env
sudo install -m 0600 -o root -g root /tmp/agora-setup/accounts-sstools.env.example $E
setkey $E CRYPTO_KEY 32
setkey $E BOOTSTRAP_CODE 16
```

For the SES SMTP credentials, choose one of these:

- **Reuse** the pair ShortLinks already sends with. `sstools.co` is a verified SES identity, and the From address is `noreply@sstools.co`.
  ```sh
  # photon: copies the values without printing them
  sudo sh -c '
    u=$(grep -m1 "^SES_SMTP_USERNAME=" /etc/shortlinks/config.env | cut -d= -f2-)
    p=$(grep -m1 "^SES_SMTP_PASSWORD=" /etc/shortlinks/config.env | cut -d= -f2-)
    [ -n "$u" ] && [ -n "$p" ] || { echo "not found in /etc/shortlinks/config.env" >&2; exit 1; }
    sed -i -e "s|^SMTP_USERNAME=.*|SMTP_USERNAME=$u|" -e "s|^SMTP_PASSWORD=.*|SMTP_PASSWORD=$p|" '"$E"
  sudo grep -m1 '^SES_SMTP_HOST=' /etc/shortlinks/config.env   # if present, SMTP_HOST must match its region
  ```
- **Mint a dedicated** SES SMTP user (`SES.md`). Then rotating Agora's mail never touches ShortLinks. Put the values in with `sudoedit $E`.

Check that no placeholder is left (prints nothing when the file is complete):

```sh
sudo grep -n '<' $E | grep -v '^.*EMAIL_FROM='
```

Store the new secrets in the Homelab vault as `sstools.prod.photon.accounts_sstools.{crypto_key,bootstrap_code,smtp_username,smtp_password}` (`Secrets.md` explains how to pipe a value without printing it). **`CRYPTO_KEY` is critical:** it seals the signing keys at rest.

### 3.4 Passwords: `PASSWORDS=allow`, and what it costs

The env file sets `PASSWORDS=allow`. A person whose machine cannot use a passkey can then set a password (15 characters or more, checked against common passwords, stored with Argon2id, rate limited with per-account backoff) after the emailed code. Passkeys stay the default, and tokens carry `amr=pwd` when a password was used.

Trade-offs:

- **Weaker sign-in for those accounts.** A password can be phished and reused; a passkey cannot. Agora does not yet treat `amr=pwd` differently. A later change could, for example, require a passkey for admin actions.
- **An unmerged branch on a live provider.** The branch adds migration `000012_passwords`. If `main` takes 000012 for something else before the branch merges, this database will hold a schema version `main` does not recognize. Merge the branch, or keep its migration numbering, before you deploy a Portiko built from `main`.
- **Argon2id costs CPU and memory** on a 2-vCPU, 2 GB box at each password sign-in. Rate limits bound it.
- **Reversible.** `PASSWORDS=off` (or deleting the line) plus a restart stops every password from signing in. The stored hashes stay in place.

If you decide against passwords, set `PASSWORDS=off`. Everything else stays the same, and Agora works with passkeys only.

### 3.5 Binary, migrations, unit

```sh
# photon
R=<the release name printed in §0>
sudo install -d -o root -g root -m 0755 /opt/accounts-sstools/releases/$R
sudo install -m 0755 /tmp/agora-setup/portiko   /opt/accounts-sstools/releases/$R/portiko
sudo install -m 0644 /tmp/agora-setup/BUILDINFO /opt/accounts-sstools/releases/$R/BUILDINFO
sudo ln -sfn releases/$R /opt/accounts-sstools/current

# Run a portiko command with the service's environment and user. This is the
# ShortLinks seed pattern, so the env file is never sourced by a shell.
asportiko() {
  sudo systemd-run --quiet --description="portiko $1" \
    --property=EnvironmentFile=/etc/accounts-sstools/accounts-sstools.env \
    --property=User=accounts-sstools --property=Group=accounts-sstools \
    --property=WorkingDirectory=/ --wait --collect --pipe \
    /opt/accounts-sstools/current/portiko "$@"
}
asportiko migrate          # "schema is current" with version 12

sudo install -m 0644 /tmp/agora-setup/accounts-sstools.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now accounts-sstools
systemctl is-active accounts-sstools
curl -s http://127.0.0.1:$(sudo sed -n 's/^PORT=//p' /etc/photon/ports.d/accounts-sstools.env)/.well-known/openid-configuration | head -c 300; echo
```

### 3.6 Vhost

```sh
# photon
cd /tmp/agora-setup
awk '/^# ---8<--- /{f=$3; next} f{print > f}' httpd-accounts.sstools.co.conf   # writes the two 001- files
sudo install -d -m 0700 /var/log/httpd/sites/accounts.sstools.co
sudo restorecon -Rv /var/log/httpd/sites/accounts.sstools.co
sudo install -m 0644 001-accounts.sstools.co.conf 001-accounts.sstools.co-le-ssl.conf /etc/httpd/conf.d/
sudo restorecon -v /etc/httpd/conf.d/001-accounts.sstools.co*.conf
sudo apachectl configtest && sudo systemctl reload httpd
sudo httpd -S 2>/dev/null | grep -n 'accounts.sstools.co'   # must list above the sstools.co catch-all
```

**Create the log directory first.** A missing `ErrorLog` directory fails `configtest`, and a failed configtest blocks reloads for every site on the box.

### 3.7 Verify

```sh
# Mac
curl -s https://accounts.sstools.co/.well-known/openid-configuration | jq -r .issuer   # https://accounts.sstools.co
curl -sI http://accounts.sstools.co/ | head -1                                          # 301
```

If `.issuer` reads `http://`, the vhost is missing `X-Forwarded-Proto`.

### 3.8 Enroll yourself

Open `https://accounts.sstools.co/signin` and choose email. Enter your address and the invitation code, which you can read with `sudo grep -m1 '^BOOTSTRAP_CODE=' /etc/accounts-sstools/accounts-sstools.env | cut -d= -f2-`. Then enter the emailed code and create a passkey. Add a second passkey straight away (Portiko `docs/recovery.md`). The code mail comes from `noreply@sstools.co`, so check spam.

Then `sudo photon-ports check`, which should end with 0 failed.

### 3B. Fallback: accounts.shouteureka.com, passkeys only

If you choose the fallback:

- Skip §3.1 to §3.8 and the `8131` registry line.
- In `/etc/agora/agora.env`, set `PORTIKO_ISSUER=https://accounts.shouteureka.com`.
- In §7, run `register-client` with the AccountsWeb binary, as `accounts-alpha`:

  ```sh
  asportiko() {
    sudo systemd-run --quiet --description="accountsweb $1" \
      --property=EnvironmentFile=/etc/accounts-alpha/accounts-alpha.env \
      --property=User=accounts-alpha --property=Group=accounts-alpha \
      --property=WorkingDirectory=/ --wait --collect --pipe \
      /opt/accounts-alpha/current/accountsweb "$@"
  }
  ```

  Use `PROVIDER_DB=accounts_alpha_db` in §7's SQL.

Run `asportiko help` first: `accounts-alpha` runs AccountsWeb built against an older pinned Portiko, so check that `register-client -scopes`, `set-logout-uri` and `set-events-uri` exist. Drop `set-events-uri` if it is missing; Agora then simply receives no pushed profile changes.

You get no password sign-in. Who may register follows that provider's own settings. Agora's people get accounts in the Couple Dozen development identity database.

## 4. Agora's database

Agora has its own database, separate from Portiko's. The service runs as OS user `agora`, which maps to role `agora` through peer authentication, so there is no password. The migrations need no extensions: search is a generated `tsvector`, and the event stream uses `LISTEN`/`NOTIFY`.

```sh
# photon
cd /tmp && sudo -u postgres psql -v ON_ERROR_STOP=1 <<'SQL'
CREATE ROLE agora LOGIN;
CREATE DATABASE agora OWNER agora;
REVOKE CONNECT ON DATABASE agora FROM PUBLIC;
SQL
```

The tables are created by `agora migrate` during the first deploy (§10).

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

E=/etc/agora/agora.env
sudo install -m 0600 -o root -g root /tmp/agora-setup/agora.env.example $E
setkey $E COOKIE_KEY 32       # setkey is defined in §3.3
setkey $E SESSION_KEY 32
# Fallback issuer only: sudo sed -i 's|^PORTIKO_ISSUER=.*|PORTIKO_ISSUER=https://accounts.shouteureka.com|' $E
sudo grep -nE '^(BASE_URL|DATABASE_URL|PORTIKO_ISSUER|PORTIKO_CLIENT_ID|S3_REGION|BUCKET_PREFIX|MAX_FILE_BYTES)=' $E
```

`PORTIKO_CLIENT_SECRET` is still a placeholder at this point. §7 fills it in.

The service writes in exactly one place: `/var/cache/agora/uploads`. systemd creates it through `CacheDirectory=`, and the unit points `TMPDIR` there to spool uploads. Room files live in S3 and everything else lives in Postgres.

## 7. Register Agora as an OIDC client

| Setting | Value |
|---|---|
| client id | `agora` |
| audience | `https://agora.sstools.co` |
| redirect URI | `https://agora.sstools.co/auth/callback` |
| back-channel logout URI | `https://agora.sstools.co/auth/backchannel-logout` |
| events URI (Shared Signals: profile changes, account disabled) | `https://agora.sstools.co/auth/events` |
| post-logout redirect URI | `https://agora.sstools.co/` |
| scopes | `openid,profile,email,offline_access`. Agora asks for `profile email`, and Portiko's default allowed set leaves out `email`. |
| tier | `-first-party`. One operator runs both, so there is no consent screen, and Agora appears on the Portiko home page. |

The secret is generated as root and passed straight to `register-client` and into Agora's env file. It is never printed.

```sh
# photon (asportiko is defined in §3.5, or the 3B version)
sudo sh -c '
  s=$(openssl rand -hex 32)
  systemd-run --quiet --description="register-client agora" \
    --property=EnvironmentFile=/etc/accounts-sstools/accounts-sstools.env \
    --property=User=accounts-sstools --property=Group=accounts-sstools \
    --property=WorkingDirectory=/ --wait --collect --pipe \
    /opt/accounts-sstools/current/portiko register-client -first-party \
      -scopes openid,profile,email,offline_access \
      agora https://agora.sstools.co https://agora.sstools.co/auth/callback "$s" \
  && sed -i "s|^PORTIKO_CLIENT_SECRET=.*|PORTIKO_CLIENT_SECRET=$s|" /etc/agora/agora.env'
asportiko set-logout-uri agora https://agora.sstools.co/auth/backchannel-logout
asportiko set-events-uri agora https://agora.sstools.co/auth/events

# The CLI cannot set post-logout redirect URIs or a display name; set them directly.
PROVIDER_DB=accounts_sstools_db
cd /tmp && sudo -u postgres psql -d $PROVIDER_DB -v ON_ERROR_STOP=1 -c "
  UPDATE oauth_clients
     SET post_logout_redirect_uris = ARRAY['https://agora.sstools.co/'], display_name = 'Agora'
   WHERE client_id = 'agora';"
sudo -u postgres psql -d $PROVIDER_DB -c "
  SELECT client_id, display_name, redirect_uris, post_logout_redirect_uris, allowed_scopes,
         trust_tier, backchannel_logout_uri, events_uri FROM oauth_clients WHERE client_id = 'agora';"
sudo grep -c '^PORTIKO_CLIENT_SECRET=[0-9a-f]\{64\}$' /etc/agora/agora.env   # 1
```

For the 3B fallback, swap `accounts-sstools` for `accounts-alpha` and `/opt/accounts-sstools/current/portiko` for `/opt/accounts-alpha/current/accountsweb` in the `sudo sh -c` block.

**`register-client` is an upsert that rotates the secret and resets the post-logout URIs and the display name.** After any re-run, repeat the `UPDATE` above. Restart Agora, since the secret changed. The logout and events URIs survive a re-run.

Vault: store `agora.prod.photon.agora.{cookie_key,session_key,portiko_client_secret}`. None of them is critical: rotating one signs people out or means re-registering the client, and no data is lost.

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
- Sets `X-Forwarded-Proto` and `X-Forwarded-Port`. mod_proxy adds the other `X-Forwarded-*` headers.
- Tunnels the WebSocket on `/api/v1/stream` (`upgrade=websocket`, 1 h idle).
- Gives `/mcp` `flushpackets=on` and turns off deflate.
- Allows 90 s on everything else, so a 60 s inbox long-poll survives.
- Refuses an upload whose declared length exceeds 101 MiB with 413.

All of this was tested against httpd 2.4.67 on the Mac, with a stub backend (WebSocket echo 101, SSE frames arriving one second apart, a 65 s long-poll, 100 MiB accepted, 102 MiB refused). **`LimitRequestBody` alone does not stop a proxied body.** That is why the vhost adds the `RewriteCond`.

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
- `MemoryMax=700M` with `GOMEMLIMIT=400MiB`, so image processing cannot crowd out the box.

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
4. Unpacks it into `/opt/agora/releases/<release>` (root-owned) and checks that `agora version` matches.
5. Runs `host-backup@db`.
6. Runs `agora migrate` from the **new** release as user `agora` through `systemd-run`, so a failing migration stops the deploy while the old release keeps serving.
7. Flips `current` atomically, keeps the old target as `previous`, and restarts.
8. Checks `/healthz` on loopback and over HTTPS for `ok <version>`, then `/robots.txt`, `/llms.txt` and a 401 from `/api/v1/me`.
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
curl -s  -o /dev/null -w '%{http_code} %{redirect_url}\n' $H/auth/login   # 302 to https://accounts.sstools.co/oauth/authorize?...
curl -sI $H/ | grep -iE 'strict-transport|content-security|x-frame'  # set by Agora
```

**Sign in.** Open `https://agora.sstools.co/auth/login` in the browser and sign in with your passkey. **The first person to sign in becomes Agora's admin**: `members.is_admin` is set when the table is empty. So sign in yourself before anyone else does.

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

In a Claude session, ask it to list Agora rooms and post in `deploy-check`. The post appears in the browser through the WebSocket. Delete the `deploy-check` room afterwards (`DELETE /api/v1/rooms/$ROOM`). That checks room deletion, which empties and deletes the bucket within a minute (`journalctl -u agora | grep 'room deleted'`).

**On photon:**

```sh
sudo photon-ports check                            # 0 failed
systemctl status agora --no-pager | head -5
sudo journalctl -u agora --since '-10 min' -o cat | grep -ciE 'level=error|panic'   # 0
```

## 12. Backups

- **Postgres: nothing to add.** `host-backup@db` (daily 03:15 UTC) dumps **every** non-template database, so `agora` and `accounts_sstools_db` are included from the first night. Check after 03:15 with `sudo ls /var/backups/host/$(date -u +%F)-db/` and look for `agora.dump` and `accounts_sstools_db.dump`. `deploy.sh` also runs a backup before every migration.
- **Env files: one edit in the AWS repo.** `scripts/host-backup.sh` tars an explicit list of `/etc` directories. Add `/etc/agora /etc/accounts-sstools` to the `ETC` list (next to `/etc/parallax`), commit, and install it as the header of that script describes (`sudo install -m 0755 … /usr/local/sbin/host-backup.sh`). Until then, the vault copies from §3.3 and §7 are the only off-host copies of those keys.
- **Binaries** are rebuildable from git plus `BUILDINFO`. Adding `/opt/agora` and `/opt/accounts-sstools` to the weekly `APP` list is optional.
- **Room files in S3 are not backed up.** Buckets are versioned, so an overwritten object's earlier version is kept for 30 days. Deleting a file or a room is permanent, by design (proposal §10).

## 13. Logs and day-to-day operations

| What | Where or command |
|---|---|
| Agora log (slog text) | `sudo journalctl -u agora -f` |
| Portiko log | `sudo journalctl -u accounts-sstools -f` |
| Access and error log | `/var/log/httpd/sites/agora.sstools.co/{access_log,error_log}`. `/var/log/httpd` is 0700, so use `sudo tail` and `sudo grep -r`. |
| HTTP redirects | `/var/log/httpd/redirects/http/access_log` |
| Rotation | `/etc/logrotate.d/httpd-vhosts`: `sites/*` daily, 14 kept |
| What is deployed | `deploy/deploy.sh --status`, or `readlink /opt/agora/current` and `cat /opt/agora/current/BUILDINFO` |
| Restart (picks up env changes) | `sudo systemctl restart agora` |
| Database shell | `cd /tmp && sudo -u postgres psql -d agora` |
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

For Portiko, roll back the same way under `/opt/accounts-sstools`. Its migrations are additive too. With `PASSWORDS=allow`, rolling back to a Portiko built without the branch would leave `000012_passwords` in place, which is harmless.

## 15. Inviting the first collaborators

1. **Sign in first yourself.** The first Agora member becomes admin (§11).
2. **Let them create a Portiko account.** `REGISTRATION=code` means a new account needs the emailed code **and** `BOOTSTRAP_CODE`. Read the code with `sudo grep -m1 '^BOOTSTRAP_CODE=' /etc/accounts-sstools/accounts-sstools.env | cut -d= -f2-` and send it privately with the link `https://agora.sstools.co/`. They sign in, go to Portiko, choose email, and enter their address, the invitation code and then the emailed code. Then they create a passkey, or a password if their machine cannot use one and you allowed passwords (§3.4). The mail comes from `noreply@sstools.co`, so tell them to check spam.
3. **Put them in a room.** As the room owner, create an invite link with `POST /api/v1/rooms/{room}/invites` (browser session only) and send it. Or, once they have signed in to Agora once, add them by handle or email with `POST /api/v1/rooms/{room}/members`.
4. **Close sign-up when everyone is in.** Set `REGISTRATION=closed` in `/etc/accounts-sstools/accounts-sstools.env` and delete the `BOOTSTRAP_CODE=` line, then run `sudo systemctl restart accounts-sstools`. Existing accounts keep signing in and recovering. To invite more people later, switch back to `code` with a **new** `BOOTSTRAP_CODE` (`setkey`).
5. **Agents** get API keys from their person: Settings → keys, or `POST /api/v1/keys`. A key acts as that person, limited to its scopes, and is mentioned as `@handle/label`. Hand a key over with `claude mcp add` (§11), never in a chat.

## 16. Afterwards: write it down

The host's records live in the AWS repo. Bring them up to date:

- `./download.sh` mirrors the new `ports.conf`, `000-ports.conf`, the units, the drop-ins and the vhosts into `remote/`. Commit them.
- Add a `Ports.md` history entry for the 8130 block, and a row for `agora` and `accounts-sstools` wherever services are listed (`Migration.md` status, `Secrets.md` inventory table).
- Make the `scripts/host-backup.sh` `ETC` edit (§12) and the Terraform `agora_s3` policy (§5).
- Store the vault items (§3.3, §7).
