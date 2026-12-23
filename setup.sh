#!/usr/bin/env bash
#
# Set up your own Agora on this computer, or update it. The same command does
# both:
#
#   curl -fsSL https://raw.githubusercontent.com/Kolonnade/Agora/main/setup.sh | bash
#
# It gets the code, builds it, makes the database, the settings and a service
# that starts by itself, turns on HTTPS, and ends with the link that creates
# the first account. It works on Ubuntu, Debian, Raspberry Pi OS and macOS, and
# can be run again after a problem: it carries on where it stopped.
#
# Every step by hand, and what each one is for:
# https://kolonnade.sstools.co/agora/self-host/by-hand/
set -Eeuo pipefail

usage() {
    cat <<'USAGE'
usage: setup.sh [--address HOST] [--https tailscale|photon|none] [--yes]
                [--version VERSION]

  --address HOST   the name people open Agora at, such as agora.example.com
  --https HOW      tailscale: only your Tailscale network can reach it
                   photon:    on the internet; PhotonHTTP gets the certificate
                   none:      you run a web server with HTTPS yourself
  --yes            don't ask; needs --https, and --address unless it is tailscale
  --version V      this version, such as v1.0.0, or main for the newest code;
                   otherwise the latest release

Without options it asks. On a computer that has Agora it updates it, keeps a
copy of the database first, and goes back if the new version doesn't start.
USAGE
}

ADDRESS="" HTTPS="" YES=0 WANT=""
while (($#)); do
    case "$1" in
        --address) ADDRESS="${2:?--address needs a name}"; shift ;;
        --https) HTTPS="${2:?--https needs tailscale, photon or none}"; shift ;;
        --yes) YES=1 ;;
        --version) WANT="${2:?--version needs a version, such as v1.0.0}"; shift ;;
        -h | --help) usage; exit 0 ;;
        *) usage >&2; exit 2 ;;
    esac
    shift
done
case "$HTTPS" in "" | tailscale | photon | none) ;; *) usage >&2; exit 2 ;; esac

REPO=https://github.com/Kolonnade/Agora.git
GUIDE=https://kolonnade.sstools.co/agora/self-host/
UPGRADING=https://github.com/Kolonnade/Agora/blob/main/docs/upgrading.md
PHOTON_VERSION=0.1.0

if [ -t 1 ]; then B=$'\033[1m' N=$'\033[0m'; else B="" N=""; fi
step() { printf '\n%s==> %s%s\n' "$B" "$*" "$N"; }
say() { printf '%s\n' "$*"; }
die() { printf '\n%sSetup stopped:%s %s\n' "$B" "$N" "$*" >&2; exit 1; }
OLD=""
trap 'printf "\nSetup stopped at line %s. You can run it again: it carries on where it stopped.\n" "$LINENO" >&2' ERR

# Piped from curl, stdin is this script, so questions go to the terminal.
# Commands get no stdin, or they would swallow the rest of the script.
TTY=0
if (exec </dev/tty) 2>/dev/null; then TTY=1; fi
ask() { # ask "question" default: the answer in $REPLY
    REPLY=""
    if ((YES || !TTY)); then REPLY="$2"; return; fi
    printf '%s ' "$1" >/dev/tty
    IFS= read -r REPLY </dev/tty || true
    REPLY="${REPLY:-$2}"
}

# quietly keeps a command's output to itself unless it fails.
LOG=$(mktemp)
quietly() {
    "$@" >"$LOG" 2>&1 </dev/null && return 0
    tail -n 40 "$LOG" >&2
    die "this didn't work: $*"
}

# apt_get waits while the system's automatic updates use the package lists,
# as they do in a new computer's first minutes.
apt_get() {
    local n=0
    until as_root env DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 "$@" >"$LOG" 2>&1 </dev/null; do
        if ((n++ < 60)) && grep -q 'Could not get lock' "$LOG"; then
            ((n > 1)) || say "Waiting for the system's automatic updates to finish..."
            sleep 10
            continue
        fi
        tail -n 40 "$LOG" >&2
        die "this didn't work: apt-get $*"
    done
}

# ---- this computer -----------------------------------------------------------

SUDO=""
case "$(uname -s)" in
    Linux)
        OS=linux
        command -v apt-get >/dev/null && command -v systemctl >/dev/null ||
            die "this script knows Ubuntu, Debian and Raspberry Pi OS. For other systems, follow the steps in ${GUIDE}by-hand/"
        if [ "$(id -u)" != 0 ]; then
            command -v sudo >/dev/null || die "sudo isn't installed; run this as root, or install it"
            SUDO=sudo
        fi
        ROOT=/opt/agora ENVFILE=/etc/agora/agora.env FILES=/var/lib/agora/files
        ;;
    Darwin)
        OS=mac
        [ "$(id -u)" != 0 ] || die "run this as yourself, without sudo"
        for d in /opt/homebrew/bin /usr/local/bin; do PATH="$PATH:$d"; done
        command -v brew >/dev/null || die "install Homebrew first, from https://brew.sh, then run this again"
        ROOT="$HOME/agora-server" ENVFILE="$HOME/agora-server/agora.env" FILES="$HOME/agora-server/files"
        AGENTS="$HOME/Library/LaunchAgents" LABEL=dev.kolonnade.agora
        ;;
    *) die "this script knows Linux and macOS" ;;
esac
as_root() { if [ -n "$SUDO" ]; then sudo "$@"; else "$@"; fi; }
as_postgres() { if [ -n "$SUDO" ]; then sudo -u postgres "$@"; else runuser -u postgres -- "$@"; fi; }
setting() { as_root sed -n "s/^$1=//p" "$ENVFILE" | tail -1 | sed "s/^'\(.*\)'\$/\1/"; }
installed() { as_root test -s "$ENVFILE"; }
port_used() { # is something listening on this port?
    if [ "$OS" = mac ]; then lsof -nP -iTCP:"$1" -sTCP:LISTEN >/dev/null 2>&1; else ss -Hltn "sport = :$1" | grep . >/dev/null; fi
}
healthy() { # healthy version seconds ("" for any version)
    local end=$((SECONDS + $2)) got
    while ((SECONDS < end)); do
        got=$(curl -fsS -m 3 "http://127.0.0.1:$PORT/healthz" 2>/dev/null || true)
        if [ "$got" = "ok $1" ] || { [ -z "$1" ] && [ -n "$got" ]; }; then return 0; fi
        sleep 1
    done
    return 1
}
ts() {
    if command -v tailscale >/dev/null; then tailscale "$@"
    elif [ -x /Applications/Tailscale.app/Contents/MacOS/Tailscale ]; then /Applications/Tailscale.app/Contents/MacOS/Tailscale "$@"
    else return 127; fi
}
# ts_name is this computer's Tailscale name, once it is signed in.
ts_name() {
    local j
    j=$(ts status --self --peers=false --json 2>/dev/null) || return 1
    grep -q '"BackendState": "Running"' <<<"$j" || return 1
    sed -n 's/^ *"DNSName": "\(.*\)\.",*$/\1/p' <<<"$j" | head -1 | grep .
}
ts_https() { ts status --self --peers=false --json 2>/dev/null | grep -A1 '"CertDomains"' | grep '\.ts\.net' >/dev/null; }

# ---- the question ------------------------------------------------------------

choose_address() {
    if ((!TTY || YES)) && [ -z "$HTTPS" ]; then
        die "say how people will reach Agora, for example:
  setup.sh --https tailscale
  setup.sh --https photon --address agora.example.com
  setup.sh --https none --address agora.example.com"
    fi
    if [ -z "$HTTPS" ]; then
        say "How will people reach your Agora?"
        say ""
        say "  1  Through Tailscale: only people and devices you let into your"
        say "     network. The simplest at home: nothing is open to the internet."
        say "  2  On the internet, at a domain name you own. Its DNS must already"
        say "     point here, with ports 80 and 443 open."
        say "  3  I already run a web server here and will set up HTTPS in it."
        say ""
        while [ -z "$HTTPS" ]; do
            ask "1, 2 or 3? [1]" 1
            case "$REPLY" in 1) HTTPS=tailscale ;; 2) HTTPS=photon ;; 3) HTTPS=none ;; esac
        done
    fi
    if [ "$HTTPS" = tailscale ]; then
        prepare_tailscale
        return
    fi
    while [ -z "$ADDRESS" ]; do
        ((TTY && !YES)) || die "--https $HTTPS needs --address"
        say ""
        say "Passkeys belong to the name they were made on, so choose one you'll keep."
        ask "Agora's name, such as agora.example.com:" ""
        ADDRESS="$REPLY"
    done
    ADDRESS="${ADDRESS#https://}" ADDRESS="${ADDRESS%/}"
    [[ "$ADDRESS" =~ ^[A-Za-z0-9.-]+\.[A-Za-z]+(:[0-9]+)?$ ]] || die "$ADDRESS isn't a name like agora.example.com"
    if [ "$HTTPS" = photon ]; then
        [[ "$ADDRESS" != *:* ]] || die "with PhotonHTTP the name has no port"
        for p in 80 443; do
            if port_used $p && ! photon_ours; then
                die "another program already uses port $p, so PhotonHTTP can't. Let that web server pass Agora on, and run this again with: --https none --address $ADDRESS"
            fi
        done
    fi
}

prepare_tailscale() {
    if ! ts version >/dev/null 2>&1; then
        [ "$OS" = linux ] || die "install Tailscale from https://tailscale.com/download, sign in, then run this again"
        step "Installing Tailscale"
        curl -fsSL https://tailscale.com/install.sh | sh
    fi
    if ! ts_name >/dev/null; then
        ((TTY)) || die "sign this computer in to Tailscale first (sudo tailscale up), then run this again"
        step "Signing this computer in to Tailscale"
        say "Open the link it shows, on any device."
        if [ "$OS" = linux ]; then as_root tailscale up </dev/tty; else ts up </dev/tty; fi
    fi
    until ts_https; do
        say ""
        say "Turn on HTTPS for your Tailscale network, once: open"
        say "  https://login.tailscale.com/admin/dns"
        say "and press Enable HTTPS, near the bottom."
        ((TTY && !YES)) || die "then run this again"
        ask "Then press Return here." ""
        sleep 2
    done
    ADDRESS=$(ts_name)
    # Another program, or something else Tailscale serves, may have 443.
    TS_PORT=443
    while port_used $TS_PORT || ts serve status 2>/dev/null | grep -E "^https://$ADDRESS$([ $TS_PORT = 443 ] || echo ":$TS_PORT")( |\$)" >/dev/null; do
        case $TS_PORT in 443) TS_PORT=8443 ;; *) TS_PORT=$((TS_PORT + 1)) ;; esac
    done
    [ $TS_PORT = 443 ] || ADDRESS="$ADDRESS:$TS_PORT"
}
photon_ours() {
    if [ "$OS" = mac ]; then grep -qs "127.0.0.1:" "$HOME/photon/http-config.json"; else as_root grep -qs '"upstream": "http://127.0.0.1:' /etc/photon/http-config.json; fi
}

# ---- the steps ---------------------------------------------------------------

packages() {
    if [ "$OS" = linux ]; then
        local need=()
        for p in git golang-go postgresql curl openssl; do
            dpkg-query -W -f '${Status}' $p 2>/dev/null | grep 'ok installed' >/dev/null || need+=("$p")
        done
        ((${#need[@]})) || return 0
        step "Installing ${need[*]}"
        apt_get update -q
        apt_get install -y -q "${need[@]}"
    else
        local need=()
        for p in git go postgresql@16; do brew list --versions $p >/dev/null 2>&1 || need+=("$p"); done
        if ((${#need[@]})); then
            step "Installing ${need[*]}"
            quietly brew install "${need[@]}"
        fi
        PGBIN="$(brew --prefix)/opt/postgresql@16/bin"
        if ! "$PGBIN/pg_isready" -q -h /tmp; then
            quietly brew services start postgresql@16
            for _ in $(seq 30); do "$PGBIN/pg_isready" -q -h /tmp && break; sleep 1; done
        fi
    fi
}

# get_code finds the checkout this script is in, or keeps one in ~/Agora, at
# the latest release or the version that was asked for.
get_code() {
    local here
    here=$(cd "$(dirname "${BASH_SOURCE[0]:-.}")" 2>/dev/null && pwd || true)
    if [ -f "${BASH_SOURCE[0]:-}" ] && [ -f "$here/cmd/agora/main.go" ]; then
        SRC="$here"
    else
        SRC="$HOME/Agora"
        step "Getting Agora's code, in ~/Agora"
        if [ -d "$SRC/.git" ]; then
            git -C "$SRC" fetch -q --tags origin </dev/null
        else
            git clone -q "$REPO" "$SRC" </dev/null
        fi
        local ref="$WANT"
        [ -n "$ref" ] || ref=$(git -C "$SRC" tag -l 'v*' --sort=-v:refname | sed '/-/d' | sed -n 1p)
        [ -n "$ref" ] || ref=main
        if [ -z "$WANT" ] && newer_than "$ref"; then
            step "This Agora, $OLD, is newer than the latest release, $ref: nothing to do"
            exit 0
        fi
        # A branch is what the server has, not an older copy here.
        ! git -C "$SRC" rev-parse -q --verify "origin/$ref" >/dev/null || ref="origin/$ref"
        git -C "$SRC" rev-parse -q --verify "$ref^{commit}" >/dev/null || die "there is no version $ref"
        git -C "$SRC" -c advice.detachedHead=false checkout -q --detach "$ref" </dev/null ||
            die "$SRC has changes of its own; move that folder away and run this again"
    fi
    V=$(git -C "$SRC" describe --tags --always --dirty)
}

# newer_than says whether the installed version was built from code after this
# release, so that an update never goes back by itself.
newer_than() {
    local have="${OLD##*-g}"
    [ -n "$have" ] && git -C "$SRC" rev-parse -q --verify "$have^{commit}" >/dev/null &&
        [ "$(git -C "$SRC" rev-parse "$have^{commit}")" != "$(git -C "$SRC" rev-parse "$1^{commit}")" ] &&
        git -C "$SRC" merge-base --is-ancestor "$1" "$have"
}

build() {
    step "Building Agora $V (a few minutes the first time)"
    local flags="-X github.com/Kolonnade/Agora/internal/server.Version=$V" out="$SRC/build/out" t
    rm -rf "$out"
    cd "$SRC"
    export CGO_ENABLED=0 GOWORK=off
    say "  the server"
    quietly go build -trimpath -ldflags "$flags" -o "$out/agora" ./cmd/agora
    # kolo, which the people here download to run their agents.
    for t in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64; do
        say "  kolo for $t"
        quietly env GOOS=${t%/*} GOARCH=${t#*/} go build -trimpath -ldflags "$flags" -o "$out/kolo/kolo-${t%/*}-${t#*/}" ./cmd/kolo
    done
    cd /
}

# put_release copies the build to its own folder, without switching to it.
put_release() {
    # Never over a program that is running: into a new folder, then in place.
    local dir="$ROOT/releases/$V"
    as_root rm -rf "$dir.new"
    if [ "$OS" = linux ]; then
        as_root install -d -m 0755 "$ROOT" "$ROOT/releases" "$dir.new"
        as_root cp -r "$SRC/build/out/." "$dir.new/"
        as_root chown -R root:root "$dir.new"
        as_root chmod -R a+rX "$dir.new"
    else
        mkdir -p "$dir.new" "$FILES"
        cp -R "$SRC/build/out/." "$dir.new/"
    fi
    as_root rm -rf "$dir"
    as_root mv "$dir.new" "$dir"
}
switch_to() { as_root ln -sfn "releases/$1" "$ROOT/current"; }
if [ "$OS" = mac ]; then as_root() { "$@"; }; fi

database() {
    if [ "$OS" = linux ]; then
        id agora >/dev/null 2>&1 || as_root useradd --system --no-create-home --shell /usr/sbin/nologin agora
        as_root install -d -m 0755 /etc/agora
        as_root install -d -m 0700 -o agora -g agora /var/lib/agora "$FILES"
        as_root systemctl enable --now postgresql </dev/null >/dev/null 2>&1
        (
            cd /
            as_postgres psql -Atc "SELECT 1 FROM pg_roles WHERE rolname='agora'" </dev/null | grep 1 >/dev/null || as_postgres createuser agora </dev/null
            as_postgres psql -Atc "SELECT 1 FROM pg_database WHERE datname='agora'" </dev/null | grep 1 >/dev/null || as_postgres createdb --owner agora agora </dev/null
        )
    else
        "$PGBIN/psql" -h /tmp -d postgres -Atc "SELECT 1 FROM pg_database WHERE datname='agora'" </dev/null | grep 1 >/dev/null || "$PGBIN/createdb" -h /tmp agora </dev/null
    fi
}

settings() {
    PORT=8090
    while port_used "$PORT"; do PORT=$((PORT + 1)); done
    local db="postgres://agora@/agora?host=/var/run/postgresql&sslmode=disable" tmp
    [ "$OS" = linux ] || db="postgres:///agora?host=/tmp"
    tmp=$(mktemp)
    cat >"$tmp" <<ENV
BASE_URL=https://$ADDRESS
PORT=$PORT
DATABASE_URL='$db'

# Made for you here. Keep a copy with your backups.
COOKIE_KEY=$(openssl rand -hex 32)
SESSION_KEY=$(openssl rand -hex 32)
PORTIKO_CRYPTO_KEY=$(openssl rand -hex 32)

# Sign-in is built in, and people join by invite link.
PORTIKO_EMBEDDED=1

# Files people share. Back this folder up too.
STORAGE_DIR=$FILES

DOWNLOADS_DIR=$ROOT/current/kolo

# Once a day Agora asks kolonnade.sstools.co for a newer version, and says
# only which one it runs. To turn that off: UPDATE_CHECK=off
ENV
    # Whole or not at all: its presence means the settings are done.
    as_root install -m 0600 "$tmp" "$ENVFILE.new"
    as_root mv "$ENVFILE.new" "$ENVFILE"
    rm -f "$tmp"
}

mac_service() { # mac_service label log program args...
    local label="$1" log="$2" plist="$AGENTS/$1.plist" a
    shift 2
    mkdir -p "$AGENTS" "$(dirname "$log")"
    {
        printf '%s\n' '<?xml version="1.0" encoding="UTF-8"?>' \
            '<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">' \
            '<plist version="1.0"><dict>' "<key>Label</key><string>$label</string>" '<key>ProgramArguments</key><array>'
        for a in "$@"; do printf '<string>%s</string>\n' "$a"; done
        printf '%s\n' '</array>' "<key>StandardErrorPath</key><string>$log</string>" \
            '<key>RunAtLoad</key><true/><key>KeepAlive</key><true/>' '</dict></plist>'
    } >"$plist"
    launchctl bootout "gui/$(id -u)/$label" 2>/dev/null || true
    for _ in 1 2 3 4 5; do launchctl bootstrap "gui/$(id -u)" "$plist" 2>/dev/null && return 0; sleep 2; done
    launchctl bootstrap "gui/$(id -u)" "$plist"
}

start() {
    if [ "$OS" = linux ]; then
        as_root cp "$SRC/deploy/agora.service" /etc/systemd/system/agora.service
        as_root systemctl daemon-reload
        as_root systemctl enable -q agora
        as_root systemctl restart agora
    else
        cat >"$ROOT/run.sh" <<'RUN'
#!/bin/sh
set -a
. "$HOME/agora-server/agora.env"
set +a
exec "$HOME/agora-server/current/agora" serve
RUN
        chmod 700 "$ROOT/run.sh"
        mac_service "$LABEL" "$ROOT/agora.log" "$ROOT/run.sh"
    fi
}
show_log() { if [ "$OS" = linux ]; then as_root journalctl -u agora -n 15 --no-pager -o cat; else tail -n 15 "$ROOT/agora.log"; fi; }

dump_database() {
    local dir="$HOME/agora-backups"
    mkdir -p "$dir"
    chmod 700 "$dir"
    DUMP="$dir/before-$V-$(date +%Y%m%d-%H%M%S).dump"
    (
        umask 077
        if [ "$OS" = linux ]; then cd / && as_postgres pg_dump -Fc agora </dev/null >"$DUMP"; else "$PGBIN/pg_dump" -h /tmp -Fc agora </dev/null >"$DUMP"; fi
    )
}

https() {
    local host="${ADDRESS%%:*}" port=443 conf tmp
    [[ "$ADDRESS" != *:* ]] || port="${ADDRESS##*:}"
    case "$HTTPS" in
        tailscale)
            step "Turning on HTTPS, with Tailscale"
            as_root_ts serve --bg --https="$port" "$PORT" </dev/null
            ;;
        photon)
            step "Turning on HTTPS, with PhotonHTTP"
            if [ "$OS" = linux ]; then
                if ! command -v photon >/dev/null; then
                    local arch deb
                    arch=$(dpkg --print-architecture) deb=$(mktemp -d)/photon.deb
                    curl -fsSL -o "$deb" "https://github.com/brennanMKE/PhotonHTTP/releases/download/$PHOTON_VERSION/photon_${PHOTON_VERSION}_$arch.deb"
                    chmod a+rx "$(dirname "$deb")"
                    apt_get install -y -q "$deb"
                fi
                conf=/etc/photon/http-config.json
            else
                brew list --versions photon >/dev/null 2>&1 || quietly brew install brennanMKE/tap/photon
                mkdir -p "$HOME/photon/site"
                conf="$HOME/photon/http-config.json"
            fi
            tmp=$(mktemp)
            photon_config "$host" >"$tmp"
            photon check --config "$tmp" >/dev/null || die "PhotonHTTP doesn't accept the settings this script made; please report it"
            if as_root test -f "$conf" && ! photon_ours; then as_root cp "$conf" "$conf.before-agora"; fi
            as_root install -m 0644 "$tmp" "$conf"
            if [ "$OS" = linux ]; then
                as_root systemctl enable -q photon
                as_root systemctl restart photon
            else
                mac_service dev.kolonnade.photon "$HOME/Library/Logs/photon/photon.log" "$(brew --prefix)/bin/photon" --config "$conf"
            fi
            ;;
        none)
            say ""
            say "In your web server, pass https://$ADDRESS on to http://127.0.0.1:$PORT, with WebSockets."
            say "What else it needs: ${GUIDE}by-hand/#proxy"
            return
            ;;
    esac
    say "Waiting for the certificate..."
    for _ in $(seq 1 45); do
        if [ "$(curl -fsS -m 5 "https://$ADDRESS/healthz" 2>/dev/null)" = "ok $V" ]; then
            say "https://$ADDRESS works."
            return
        fi
        sleep 2
    done
    say ""
    say "https://$ADDRESS doesn't answer yet. Agora itself runs."
    if [ "$HTTPS" = photon ]; then
        say "Usually the name doesn't point to this computer yet, or port 80 or 443 isn't"
        say "open to the internet. Once that's right it works by itself."
    else
        say "The first certificate can take a few minutes. Check it with:  tailscale serve status"
    fi
    say "Help: ${GUIDE}#trouble"
}
as_root_ts() { if [ "$OS" = linux ]; then as_root tailscale "$@"; else ts "$@"; fi; }
photon_config() {
    local root=/srv/photon state=/var/lib/photon/acme status='
  "statusFile": "/run/photon/status.json",'
    [ "$OS" = linux ] || root="$HOME/photon/site" state="$HOME/photon/acme" status=""
    cat <<JSON
{
  "host": "::",
  "port": 80,
  "root": "$root",$status
  "maxBodySize": 104857600,
  "tls": {
    "port": 443,
    "acme": {
      "domains": ["$1"],
      "agreeToTerms": true,
      "stateDirectory": "$state",
      "redirectHTTP": true
    }
  },
  "proxy": [
    {
      "path": "/",
      "upstream": "http://127.0.0.1:$PORT",
      "preserveHost": true,
      "websocket": true,
      "timeouts": { "response": 0, "idle": 0 }
    }
  ]
}
JSON
}

finish() {
    step "Agora $V is running"
    local cmd="$ROOT/current/agora setup-link" link
    [ "$OS" = mac ] || cmd="sudo $cmd"
    if link=$(as_root "$ROOT/current/agora" setup-link </dev/null 2>/dev/null); then
        say "Create your account, the admin. Open this link on the phone or computer"
        say "you'll use. It works once, within an hour:"
        say ""
        say "$link" | grep -oE 'https?://[^ ]+/setup/[^ ]+' | sed 's/^/  /'
        say ""
        say "For another link, run:  $cmd"
        say "Agora then shows how to connect a computer for your agents."
    else
        say "https://$ADDRESS"
    fi
    say ""
    say "To update Agora later, run this setup again. Set up backups too: ${GUIDE}#backups"
}

# ---- install, or update --------------------------------------------------------

if installed; then
    ADDRESS=$(setting BASE_URL) ADDRESS="${ADDRESS#https://}"
    PORT=$(setting PORT) PORT="${PORT:-8090}"
    say "${B}Updating Agora at https://$ADDRESS${N}"
    OLD=$(basename "$(readlink "$ROOT/current" 2>/dev/null || true)")
    packages
    get_code
    if [ "$OLD" = "$V" ] && healthy "$V" 2; then
        step "Agora $V is the newest version, and it is running"
        exit 0
    fi
    build
    put_release
    if [ -n "$OLD" ]; then
        step "Saving a copy of the database"
        dump_database
        say "$DUMP"
    else
        database
    fi
    step "Starting Agora $V"
    switch_to "$V"
    start
    if ! healthy "$V" 60; then
        show_log >&2
        if [ -n "$OLD" ] && [ "$OLD" != "$V" ]; then
            switch_to "$OLD"
            start
            healthy "" 60 && die "version $V doesn't start here, so $OLD runs again. The log is above."
        fi
        die "Agora doesn't start. The log is above; its settings are in $ENVFILE"
    fi
    if [ -n "$OLD" ]; then
        step "Agora $V is running (before: $OLD)"
        say "Everyone who runs agents then updates their computer with:  kolo update"
        say "What changed, and how to go back: $UPGRADING"
        exit 0
    fi
    [ -n "$HTTPS" ] || case "$ADDRESS" in *.ts.net | *.ts.net:*) HTTPS=tailscale ;; *) HTTPS=photon; port_used 443 && ! photon_ours && HTTPS=none ;; esac
    https
    finish
    exit 0
fi

say "${B}Setting up Agora on this computer${N}"
say "It installs PostgreSQL and Go, builds Agora, and runs it as a service. It takes"
say "about 5 minutes on a Raspberry Pi 5, and about 2 GB of disk."
say ""
[ "$(df -Pk "$HOME" | awk 'NR==2 {print $4}')" -gt 3000000 ] || die "there is less than 3 GB free here"
choose_address
say ""
say "Agora's address will be ${B}https://$ADDRESS${N}"
ask "Set it up now? [Y/n]" y
case "$REPLY" in [Nn]*) exit 0 ;; esac
if [ -n "$SUDO" ]; then
    if ((TTY)); then sudo true </dev/tty; else sudo -n true 2>/dev/null; fi || die "this needs sudo, and it asks for a password; run it in a terminal"
fi
packages
get_code
build
put_release
step "Making the database and settings"
database
settings
switch_to "$V"
step "Starting Agora $V"
start
healthy "$V" 60 || { show_log >&2; die "Agora doesn't start. The log is above; its settings are in $ENVFILE"; }
https
finish
