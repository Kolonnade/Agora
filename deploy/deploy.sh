#!/usr/bin/env bash
#
# Deploy an Agora release to photon, or roll back to the previous one.
#
# Run from the Mac, after deploy/build-release.sh. Like the AWS repo's
# deploy-app-site.sh it does everything over ssh to the `photon` alias, checks
# what it uploaded, and proves the result from the outside. Unlike a static
# site it has a database and a service, so the order is:
#
#   0. preflight      local release + checksums; read-only look at the box
#   1. upload         the release tarball to /tmp, sha256 checked on the box
#   2. unpack         into /opt/agora/releases/<release>, owned by root
#   3. back up        host-backup@db (every database + /etc env dirs)
#   4. migrate        `agora migrate` from the NEW release, as user agora,
#                     while the old release keeps serving
#   5. flip           /opt/agora/current -> releases/<release> (atomic rename);
#                     /opt/agora/previous keeps the old target for --rollback
#   6. restart        systemctl restart agora
#   7. verify         /healthz on loopback and over HTTPS must say "ok <version>";
#                     on failure it offers to roll back
#
# Migrations are written to be additive, so the previous binary keeps working
# on the newer schema; a rollback therefore flips the binary only and never
# runs a down-migration (same rule as ShortLinks.md).
#
# Usage:
#   deploy/deploy.sh [<release>|latest] [--dry-run] [--yes] [--skip-backup] [--allow-dirty]
#   deploy/deploy.sh --rollback [<release>] [--dry-run] [--yes]
#   deploy/deploy.sh --status
#
#   <release>      a directory name under build/releases/ (default: latest)
#   --dry-run      do the local checks and the read-only preflight, then print
#                  every command that would change the box, and stop
#   --yes          do not ask before changing anything
#   --skip-backup  skip step 3 (a backup already ran minutes ago)
#   --allow-dirty  deploy a build whose BUILDINFO says a checkout was dirty
#   --rollback     point current at <release> (default: /opt/agora/previous)
#   --status       show what photon is running, and stop
#
# Environment:
#   EC2_HOST   ssh alias of the target box. Default `photon`.
#   SITE_URL   public origin. Default https://agora.sstools.co.

# The remote scripts are single-quoted on purpose: they expand on photon.
# shellcheck disable=SC2016

set -euo pipefail

die()  { printf 'error: %s\n' "$*" >&2; exit 1; }
say()  { printf '\n==> %s\n' "$*"; }
note() { printf '    %s\n' "$*"; }

EC2_HOST="${EC2_HOST:-photon}"
SITE_URL="${SITE_URL:-https://agora.sstools.co}"
UNIT=agora
APP_ROOT=/opt/agora

MODE=deploy
RELEASE=""
DRY_RUN=0
YES=0
SKIP_BACKUP=0
ALLOW_DIRTY=0
for arg in "$@"; do
    case "$arg" in
        --dry-run)     DRY_RUN=1 ;;
        --yes|-y)      YES=1 ;;
        --skip-backup) SKIP_BACKUP=1 ;;
        --allow-dirty) ALLOW_DIRTY=1 ;;
        --rollback)    MODE=rollback ;;
        --status)      MODE=status ;;
        -h|--help)     sed -n '2,45p' "$0"; exit 0 ;;
        -*)            die "unknown option: $arg" ;;
        *)             [[ -z "$RELEASE" ]] || die "give one release, not two: $RELEASE and $arg"
                       RELEASE="$arg" ;;
    esac
done
[[ -z "$RELEASE" || "$RELEASE" == latest || "$RELEASE" =~ ^[0-9]{8}-[0-9]{4}-[A-Za-z0-9]+$ ]] \
    || die "release should look like 20261120-0412-9d7d39cc, got: $RELEASE"

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

confirm() {
    (( YES )) && return 0
    local answer
    read -r -p "$1 [y/N] " answer
    [[ "$answer" == [yY] || "$answer" == [yY][eE][sS] ]]
}

# remote <script> [args...]: run a bash script on the box. The login shell
# there is zsh, so ask for bash explicitly.
remote() {
    local script="$1"; shift
    # shellcheck disable=SC2029  # the arguments are meant to expand locally
    ssh -o BatchMode=yes "$EC2_HOST" bash -s -- "$@" <<<"set -euo pipefail
$script"
}

# change <description> <script> [args...]: like remote, but only prints the
# script in a dry run.
change() {
    local what="$1" script="$2"; shift 2
    if (( DRY_RUN )); then
        printf '    (dry run) would run on %s: %s\n' "$EC2_HOST" "$what"
        printf '%s\n' "$script" | sed 's/^/        | /'
        (( $# )) && printf '        args: %s\n' "$*"
        return 0
    fi
    remote "$script" "$@"
}

# Read-only: what is installed, what is current, is the unit healthy.
STATUS_SCRIPT='
cur=$(readlink /opt/agora/current 2>/dev/null || echo none)
prev=$(readlink /opt/agora/previous 2>/dev/null || echo none)
port=$(sed -n "s/^PORT=//p" /etc/photon/ports.d/agora.env 2>/dev/null || true)
echo "current   $cur"
echo "previous  $prev"
echo "port      ${port:-UNREGISTERED}"
echo "unit      $(systemctl is-enabled agora 2>/dev/null || echo not-installed) / $(systemctl is-active agora 2>/dev/null || true)"
echo "env file  $(sudo -n test -f /etc/agora/agora.env && echo present || echo MISSING)"
echo "user      $(id -u agora >/dev/null 2>&1 && echo agora || echo MISSING)"
echo "releases  $(ls -1 /opt/agora/releases 2>/dev/null | wc -l | tr -d " ")"
ls -1 /opt/agora/releases 2>/dev/null | tail -5 | sed "s/^/          /"
if [ -n "$port" ]; then
  echo "healthz   $(curl -fsS -m 5 "http://127.0.0.1:$port/healthz" 2>&1 || echo DOWN)"
fi
'

# Verify from both sides. Loopback proves the process; HTTPS proves Apache,
# the vhost, the port variable and the certificate.
health() {
    local want="$1" i out
    say "Verifying /healthz (want: ok ${want})"
    for i in $(seq 1 15); do
        if out=$(remote '
port=$(sed -n "s/^PORT=//p" /etc/photon/ports.d/agora.env)
curl -fsS -m 5 "http://127.0.0.1:$port/healthz"' 2>/dev/null) && [[ "$out" == "ok ${want}"* ]]; then
            note "loopback: $out"
            break
        fi
        (( i == 15 )) && { note "loopback: ${out:-no answer}"; return 1; }
        sleep 2
    done
    out=$(curl -fsS -m 10 "${SITE_URL}/healthz" 2>&1) || { note "https: $out"; return 1; }
    note "https:    $out"
    [[ "$out" == "ok ${want}"* ]] || { note "https answered, but not with version ${want}"; return 1; }
    local code
    for path in /robots.txt /llms.txt; do
        code=$(curl -s -o /dev/null -w '%{http_code}' -m 10 "${SITE_URL}${path}")
        note "${path}  ${code}"
        [[ "$code" == 200 ]] || return 1
    done
    # Not fatal: the downloads are only there when DOWNLOADS_DIR is set.
    code=$(curl -s -o /dev/null -w '%{http_code}' -m 10 "${SITE_URL}/downloads/SHA256SUMS")
    note "/downloads/SHA256SUMS  ${code} (200 when DOWNLOADS_DIR is set)"
    code=$(curl -s -o /dev/null -w '%{http_code}' -m 10 "${SITE_URL}/api/v1/me")
    note "/api/v1/me without credentials  ${code} (want 401)"
    [[ "$code" == 401 ]] || return 1
    note "recent errors in the journal: $(remote "sudo -n journalctl -u ${UNIT} --since '-2 min' -o cat | grep -ciE 'level=error|panic|fatal' || true")"
}

# flip_to <release>: point current at releases/<release>, remember the old
# target as previous, restart.
FLIP_SCRIPT='
rel="$1"
cd /opt/agora
[ -x "releases/$rel/agora" ] || { echo "no releases/$rel/agora on the box" >&2; exit 1; }
old=$(readlink current 2>/dev/null || true)
sudo -n ln -sfn "releases/$rel" current.new
sudo -n mv -T current.new current
if [ -n "$old" ] && [ "$old" != "releases/$rel" ]; then
  sudo -n ln -sfn "$old" previous.new
  sudo -n mv -T previous.new previous
fi
echo "current -> $(readlink current)   previous -> $(readlink previous 2>/dev/null || echo none)"
sudo -n systemctl restart agora
sleep 2
systemctl is-active agora
'

# ---- status --------------------------------------------------------------

if [[ "$MODE" == status ]]; then
    say "${EC2_HOST}: Agora"
    remote "$STATUS_SCRIPT"
    exit 0
fi

# ---- rollback ------------------------------------------------------------

if [[ "$MODE" == rollback ]]; then
    say "Preflight on ${EC2_HOST}"
    remote "$STATUS_SCRIPT"
    if [[ -z "$RELEASE" || "$RELEASE" == latest ]]; then
        RELEASE=$(remote 'readlink /opt/agora/previous 2>/dev/null | sed "s#^releases/##"' || true)
        [[ -n "$RELEASE" ]] || die "no /opt/agora/previous on the box; name a release to roll back to"
    fi
    WANT=$(remote "sed -n 's/^version *//p' /opt/agora/releases/$RELEASE/BUILDINFO" || true)
    [[ -n "$WANT" ]] || die "releases/$RELEASE is not on the box (or has no BUILDINFO)"
    say "Roll back to ${RELEASE} (version ${WANT})"
    note "The schema is left as it is; the older binary runs on it."
    if (( ! DRY_RUN )); then
        confirm "Point ${APP_ROOT}/current at releases/${RELEASE} and restart ${UNIT}?" || die "stopped"
    fi
    change "flip current to ${RELEASE} and restart" "$FLIP_SCRIPT" "$RELEASE"
    (( DRY_RUN )) && { say "Dry run: nothing was changed."; exit 0; }
    health "$WANT" || die "rolled back, but the checks failed: journalctl -u ${UNIT} -n 100"
    say "Rolled back. ${SITE_URL} runs ${WANT}."
    exit 0
fi

# ---- deploy: 0. preflight -----------------------------------------------

[[ -z "$RELEASE" ]] && RELEASE=latest
REL_DIR="$ROOT/build/releases/$RELEASE"
[[ -d "$REL_DIR" ]] || die "no release at $REL_DIR (run deploy/build-release.sh)"
REL_DIR="$(cd "$REL_DIR" && pwd -P)"
RELEASE="$(basename "$REL_DIR")"

say "Preflight: release ${RELEASE}"
TARBALL=$(find "$REL_DIR" -maxdepth 1 -name "agora-${RELEASE}-linux-*.tar.gz" | head -1)
[[ -n "$TARBALL" ]] || die "no agora-${RELEASE}-linux-*.tar.gz in $REL_DIR"
(cd "$REL_DIR" && shasum -a 256 -c SHA256SUMS >/dev/null) || die "SHA256SUMS does not match the files in $REL_DIR"
note "checksums ok"
[[ "$TARBALL" == *linux-arm64.tar.gz ]] || note "WARNING: $(basename "$TARBALL") is not arm64; photon is a t4g (arm64)"
VERSION=$(sed -n 's/^version *//p' "$REL_DIR/BUILDINFO")
[[ -n "$VERSION" ]] || die "no version in BUILDINFO"
sed 's/^/    /' "$REL_DIR/BUILDINFO"
if grep -q ' dirty$' "$REL_DIR/BUILDINFO"; then
    (( ALLOW_DIRTY )) || die "BUILDINFO says a checkout was dirty; commit and rebuild, or pass --allow-dirty"
    note "WARNING: deploying a dirty build (--allow-dirty)"
fi
# No regressions: only a release whose UI tests passed (build-release.sh
# --test; docs/ui-testing.md) goes out. Rollbacks are not gated.
grep -q '^ui-tests  passed' "$REL_DIR/BUILDINFO" \
    || die "BUILDINFO has no UI test pass ($(sed -n 's/^ui-tests  //p' "$REL_DIR/BUILDINFO" | head -1)); rebuild with deploy/build-release.sh --test"
note "UI tests passed: $(sed -n 's/^ui-tests  passed //p' "$REL_DIR/BUILDINFO")"
SHA=$(shasum -a 256 "$TARBALL" | awk '{print $1}')

say "Preflight: ${EC2_HOST}"
ssh -o BatchMode=yes -o ConnectTimeout=10 "$EC2_HOST" true || die "cannot ssh to ${EC2_HOST}"
STATUS=$(remote "$STATUS_SCRIPT")
printf '%s\n' "$STATUS" | sed 's/^/    /'
for need in "port      UNREGISTERED" "env file  MISSING" "user      MISSING" "unit      not-installed"; do
    if [[ "$STATUS" == *"$need"* ]]; then
        die "photon is not set up for Agora yet (${need% *}); follow docs/deploy.md first"
    fi
done
CURRENT=$(printf '%s\n' "$STATUS" | sed -n 's/^current *//p')
if [[ "$CURRENT" == "releases/$RELEASE" ]]; then
    die "${RELEASE} is already current; nothing to do"
fi

say "Plan"
note "deploy ${RELEASE} (version ${VERSION}) to ${EC2_HOST}:${APP_ROOT}/releases/${RELEASE}"
note "replacing ${CURRENT}"
(( SKIP_BACKUP )) && note "skipping the database backup (--skip-backup)"
if (( ! DRY_RUN )); then
    confirm "Go ahead?" || die "stopped; nothing was changed"
fi

# ---- 1. upload ------------------------------------------------------------

REMOTE_TMP="/tmp/agora-${RELEASE}.tar.gz"
say "1. Upload $(basename "$TARBALL") to ${EC2_HOST}:${REMOTE_TMP}"
if (( DRY_RUN )); then
    note "(dry run) would run: scp $TARBALL ${EC2_HOST}:${REMOTE_TMP}"
else
    scp -q "$TARBALL" "${EC2_HOST}:${REMOTE_TMP}"
fi

# ---- 2. unpack --------------------------------------------------------------

say "2. Unpack into ${APP_ROOT}/releases/${RELEASE}"
change "check the sha256, unpack, check the binary" '
tmp="$1" sha="$2" rel="$3" want="$4"
echo "$sha  $tmp" | sha256sum -c --quiet
dest="/opt/agora/releases/$rel"
[ ! -e "$dest" ] || { echo "$dest already exists; remove it or rebuild" >&2; exit 1; }
sudo -n install -d -o root -g root -m 0755 "$dest"
sudo -n tar -xzf "$tmp" -C "$dest" --no-same-owner
sudo -n chown -R root:root "$dest"
sudo -n chmod 0755 "$dest/agora"
sudo -n chmod 0644 "$dest/BUILDINFO"
# kolo builds for /downloads/ (DOWNLOADS_DIR=/opt/agora/current/kolo): readable
# by agora, never executed on the box.
if [ -d "$dest/kolo" ]; then
  sudo -n chmod 0755 "$dest/kolo"
  sudo -n find "$dest/kolo" -type f -exec chmod 0644 {} +
  echo "kolo downloads: $(ls "$dest/kolo" | tr "\n" " ")"
fi
rm -f "$tmp"
got=$("$dest/agora" version)
echo "$got"
[ "$got" = "agora $want" ] || { echo "unexpected version: $got" >&2; exit 1; }
' "$REMOTE_TMP" "$SHA" "$RELEASE" "$VERSION"

# ---- 3. back up -------------------------------------------------------------

if (( ! SKIP_BACKUP )); then
    say "3. Back up (host-backup@db)"
    change "run the daily database backup now" '
sudo -n systemctl start host-backup@db.service
ls -1d /var/backups/host/*-db 2>/dev/null | tail -1
'
fi

# ---- 4. migrate -------------------------------------------------------------

say "4. Migrate with the new release (the old one keeps serving)"
# Through systemd-run, so the migration sees exactly the environment and user
# the service does, and no secret is put on a command line.
change "agora migrate as user agora" '
rel="$1"
sudo -n systemd-run --quiet --unit="agora-migrate-$rel" \
  --description="agora migrate ($rel)" \
  --property=EnvironmentFile=/etc/agora/agora.env \
  --property=User=agora --property=Group=agora \
  --property=WorkingDirectory=/ \
  --wait --collect --pipe \
  "/opt/agora/releases/$rel/agora" migrate
echo "migrations applied"
' "$RELEASE"

# ---- 5 + 6. flip and restart ------------------------------------------------

say "5. Flip ${APP_ROOT}/current and 6. restart ${UNIT}"
change "flip current to ${RELEASE} and restart" "$FLIP_SCRIPT" "$RELEASE"

if (( DRY_RUN )); then
    say "Dry run: nothing was changed."
    exit 0
fi

# ---- 7. verify --------------------------------------------------------------

if ! health "$VERSION"; then
    printf '\n'
    note "The new release is not healthy. Logs: ssh ${EC2_HOST} sudo journalctl -u ${UNIT} -n 100"
    if [[ "$CURRENT" == none ]]; then
        die "first deploy, so there is nothing to roll back to; fix and redeploy"
    fi
    if confirm "Roll back to ${CURRENT#releases/} now?"; then
        remote "$FLIP_SCRIPT" "${CURRENT#releases/}"
        die "rolled back to ${CURRENT}; ${RELEASE} stays in releases/ for inspection"
    fi
    die "left ${RELEASE} in place, unhealthy"
fi

say "Done. ${SITE_URL} runs ${VERSION} (${RELEASE})."
note "Roll back with: deploy/deploy.sh --rollback"
note "Then: ./download.sh in the AWS repo if any host config changed, and commit remote/."
