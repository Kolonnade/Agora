#!/usr/bin/env bash
#
# Set up your own Agora on this computer, or update it. The same command does
# both:
#
#   curl -fsSL https://raw.githubusercontent.com/Kolonnade/Agora/main/setup.sh | bash
#
# It downloads the latest release, makes the database, the settings and a service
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
                [--version VERSION] [--build] [--package FILE]

  --address HOST   the name people open Agora at, such as agora.example.com
  --https HOW      tailscale: only your Tailscale network can reach it
                   photon:    on the internet; PhotonHTTP gets the certificate
                   none:      you run a web server with HTTPS yourself
  --yes            don't ask; needs --https, and --address unless it is tailscale
  --version V      this version, such as v1.0.0, or main for the newest code;
                   otherwise the latest release
  --build          build it here from the code, instead of downloading it ready
                   made; takes minutes, and installs Go
  --package FILE   install this package, made with scripts/package.sh on
                   another computer

Without options it asks. On a computer that has Agora it updates it, keeps a
copy of the database first, and goes back if the new version doesn't start.
USAGE
}

ADDRESS="" HTTPS="" YES=0 WANT="" BUILD=0 PACKAGE=""
while (($#)); do
    case "$1" in
        --address) ADDRESS="${2:?--address needs a name}"; shift ;;
        --https) HTTPS="${2:?--https needs tailscale, photon or none}"; shift ;;
        --yes) YES=1 ;;
        --version) WANT="${2:?--version needs a version, such as v1.0.0}"; shift ;;
        --build) BUILD=1 ;;
        --package) PACKAGE="${2:?--package needs a file}"; shift ;;
        -h | --help) usage; exit 0 ;;
        *) usage >&2; exit 2 ;;
    esac
    shift
done
case "$HTTPS" in "" | tailscale | photon | none) ;; *) usage >&2; exit 2 ;; esac

[ -z "$PACKAGE" ] || [ -f "$PACKAGE" ] || { echo "there is no file $PACKAGE" >&2; exit 2; }
[ -z "$PACKAGE" ] || [ "$BUILD$WANT" = 0 ] || { echo "--package goes without --build and --version" >&2; exit 2; }

REPO=https://github.com/Kolonnade/Agora.git
RELEASES="${AGORA_RELEASES:-https://github.com/Kolonnade/Agora/releases}" # elsewhere for a test
GUIDE=https://kolonnade.sstools.co/agora/self-host/
UPGRADING=https://github.com/Kolonnade/Agora/blob/main/docs/upgrading.md
PHOTON_VERSION=0.1.0

if [ -t 1 ]; then B=$'\033[1m' N=$'\033[0m'; else B="" N=""; fi
step() { printf '\n%s==> %s%s\n' "$B" "$*" "$N"; }
say() { printf '%s\n' "$*"; }
die() { printf '\n%sSetup stopped:%s %s\n' "$B" "$N" "$*" >&2; exit 1; }
OLD="" V="" OUT="" WORK=""
cleanup() { rm -rf "${LOG:-}" ${WORK:+"$WORK"}; }
trap cleanup EXIT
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

# ---- the database on a Mac -----------------------------------------------------

# On a Mac, Agora has a PostgreSQL of its own in ~/agora-server/db, which only
# this user can reach, through a socket in a private folder. Homebrew's shared
# one lets in every program on the Mac, as its administrator and without a
# password, and so also the agents that kolo runner confines. The first
# setups used that one; an update moves their database.

if [ "$OS" = mac ]; then
    # The commands below name their server; none of these may change it.
    unset PGHOST PGHOSTADDR PGPORT PGUSER PGDATABASE PGPASSWORD PGSERVICE PGOPTIONS
    DB="$HOME/agora-server/db" DBRUN="$HOME/agora-server/db/run" DBLABEL="$LABEL.db"
    OWN_URL="postgres:///agora?host=$DBRUN&port=5432"
    SHARED_URL="postgres:///agora?host=/tmp"
fi
NOTE="" # what to repeat at the end

own_sql() { "$PGBIN/psql" -X -h "$DBRUN" -p 5432 -d "$1" -v ON_ERROR_STOP=1 -Atc "$2" </dev/null; }
shared_sql() { "$PGBIN/psql" -X -h /tmp -p 5432 -d "$1" -v ON_ERROR_STOP=1 -Atc "$2" </dev/null; }
uses_own() { [ "$(setting DATABASE_URL)" = "$OWN_URL" ]; }
uses_shared() { [ "$(setting DATABASE_URL)" = "$SHARED_URL" ]; }
own_ready() { "$PGBIN/pg_isready" -q -h "$DBRUN" -p 5432 -d postgres; }

# try is quietly for a step whose failure isn't the end.
try() {
    "$@" >"$LOG" 2>&1 </dev/null && return 0
    tail -n 20 "$LOG" >&2
    return 1
}

mac_stop() { launchctl bootout "gui/$(id -u)/$1" 2>/dev/null || true; }

# own_server makes Agora's own PostgreSQL if there is none yet, and starts it.
own_server() {
    local new
    case "$DBRUN" in *[!A-Za-z0-9/._-]*) say "PostgreSQL can't have its socket in $DBRUN, because of the characters in that name."; return 1 ;; esac
    # macOS allows a socket's path 103 characters.
    ((${#DBRUN} + 14 <= 103)) || { say "PostgreSQL can't have its socket in $DBRUN: that name is too long."; return 1; }
    mkdir -p "$DBRUN" || return 1
    chmod 700 "$DB" "$DBRUN" || return 1
    if [ ! -d "$DB/data" ]; then
        # Made beside its place, then moved there whole: its presence means it
        # is ready to use.
        new=$(mktemp -d "$DB/new.XXXXXX") || return 1
        try "$PGBIN/initdb" -D "$new" -U "$(id -un)" -A peer -E UTF8 --locale=en_US.UTF-8 || return 1
        cat >"$new/pg_hba.conf" <<'HBA' || return 1
# Only through the socket, and only as the Mac user who asks.
local all all peer
HBA
        cat >>"$new/postgresql.conf" <<CONF || return 1

# Agora's setup: no network, and a socket in a private folder.
listen_addresses = ''
port = 5432
unix_socket_directories = '$DBRUN'
unix_socket_permissions = 0700
CONF
        mv "$new" "$DB/data" || return 1
    fi
    cat >"$DB/run.sh" <<RUN || return 1
#!/bin/sh
# Agora's own PostgreSQL. launchd runs this.
export LC_ALL=en_US.UTF-8
data="\$HOME/agora-server/db/data"
# After a power cut, another program can have the number PostgreSQL had, and
# PostgreSQL would think it still runs.
pid=\$(head -n 1 "\$data/postmaster.pid" 2>/dev/null)
if [ -n "\$pid" ]; then
    case "\$(ps -o comm= -p "\$pid")" in
        *postgres*) ;;
        *) mv -f "\$data/postmaster.pid" "\$data/postmaster.pid.old" ;;
    esac
fi
"$PGBIN/postgres" -D "\$data" &
pid=\$!
# launchd stops it with TERM, on which PostgreSQL waits for everyone to hang
# up. On INT it doesn't.
trap 'kill -INT "\$pid"' TERM INT
wait "\$pid"
code=\$?
while kill -0 "\$pid" 2>/dev/null; do
    wait "\$pid"
    code=\$?
done
exit "\$code"
RUN
    chmod 700 "$DB/run.sh" || return 1
    mac_service "$DBLABEL" "$DB/postgres.log" "$DB/run.sh" || return 1
    for _ in $(seq 60); do own_ready && return 0; sleep 1; done
    tail -n 20 "$DB/postgres.log" >&2
    return 1
}

own_database() { # makes Agora's own PostgreSQL and the empty database in it
    local got
    own_ready || own_server || return 1
    got=$(own_sql postgres "SELECT 1 FROM pg_database WHERE datname='agora'") || return 1
    [ -n "$got" ] || try "$PGBIN/createdb" -h "$DBRUN" -p 5432 agora
}

set_database() { # set_database url: changes that one line of the settings
    (
        umask 077
        DB_LINE="DATABASE_URL='$1'" awk '/^DATABASE_URL=/ { if (!n++) print ENVIRON["DB_LINE"]; next } { print }' "$ENVFILE" >"$ENVFILE.new"
    ) || return 1
    grep -q '^DATABASE_URL=' "$ENVFILE.new" || return 1
    mv "$ENVFILE.new" "$ENVFILE"
}

# contents describes a database: every table with its number of rows and a sum
# over what is in them, the sequences, and how many indexes, constraints,
# triggers and functions there are.
contents() { # contents folder-of-the-socket
    PGOPTIONS="-c timezone=UTC -c datestyle=ISO -c intervalstyle=postgres -c extra_float_digits=1 -c bytea_output=hex" \
        "$PGBIN/psql" -X -q -h "$1" -p 5432 -d agora -v ON_ERROR_STOP=1 -At <<'SQL'
SELECT format('SELECT %L, count(*), sum(hashtextextended(t::text, 0)::numeric) FROM %I.%I t', schemaname || '.' || tablename, schemaname, tablename)
  FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema') ORDER BY (schemaname || '.' || tablename) COLLATE "C" \gexec
SELECT 'sequence', schemaname, sequencename, last_value FROM pg_sequences ORDER BY schemaname COLLATE "C", sequencename COLLATE "C";
SELECT 'indexes', count(*) FROM pg_indexes WHERE schemaname NOT IN ('pg_catalog', 'information_schema');
SELECT 'constraints', count(*) FROM pg_constraint c JOIN pg_namespace n ON n.oid = c.connamespace WHERE n.nspname NOT IN ('pg_catalog', 'information_schema');
SELECT 'triggers', count(*) FROM pg_trigger WHERE NOT tgisinternal;
SELECT 'functions', count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname NOT IN ('pg_catalog', 'information_schema');
SQL
}

# stop_agora stops the service and waits until nothing uses the shared
# database any more, so that the copy misses nothing.
stop_agora() {
    local n
    mac_stop "$LABEL"
    for _ in $(seq 30); do
        n=$(shared_sql postgres "SELECT count(*) FROM pg_stat_activity WHERE datname='agora'") || return 1
        if [ "$n" = 0 ] && ! port_used "$PORT"; then return 0; fi
        sleep 1
    done
    say "Something still uses Agora's database, or its port $PORT, after its service stopped."
    return 1
}

# move_database moves Agora's database from Homebrew's PostgreSQL to its own.
# Until the copy is checked and Agora runs on it, it changes nothing that
# move_back doesn't undo. MOVING says how far it is.
MOVING=""
move_database() {
    local tables size free before after dir dump
    [ -z "$(setting PORTIKO_DATABASE_URL)" ] || { say "PORTIKO_DATABASE_URL is set, so the databases here are your own arrangement."; return 1; }
    tables=$(shared_sql postgres "SELECT 1 FROM pg_database WHERE datname='agora'") || return 1
    if [ -n "$tables" ]; then
        tables=$(shared_sql agora "SELECT count(*) FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema')") || return 1
    fi
    if [ "${tables:-0}" = 0 ]; then
        # Nothing to move, as after a setup that didn't finish.
        own_database || return 1
        set_database "$OWN_URL" || return 1
        [ -z "$OLD" ] || start
        return 0
    fi

    size=$(shared_sql agora "SELECT pg_database_size('agora') / 1024") || return 1
    free=$(df -Pk "$HOME" | awk 'NR==2 {print $4}')
    ((free > size * 3)) || { say "It needs $((size * 3 / 1024)) MB free, for the copies."; return 1; }
    if [ -e "$DB" ]; then
        # From an earlier try, or older than what Agora uses now. Kept.
        mac_stop "$DBLABEL"
        for _ in $(seq 30); do own_ready || break; sleep 1; done
        mv "$DB" "$DB.before-$(date +%Y%m%d-%H%M%S)" || return 1
    fi
    MOVING=server
    own_server || return 1

    MOVING=stopped
    stop_agora || return 1
    dir="$HOME/agora-backups"
    mkdir -p "$dir" || return 1
    chmod 700 "$dir" || return 1
    dump="$dir/before-own-database-$(date +%Y%m%d-%H%M%S).dump"
    (umask 077 && "$PGBIN/pg_dump" -h /tmp -p 5432 -Fc agora </dev/null >"$dump") || return 1
    try "$PGBIN/pg_restore" -h "$DBRUN" -p 5432 -d postgres --create --exit-on-error --no-owner --no-acl "$dump" || return 1
    before=$(contents /tmp) || return 1
    after=$(contents "$DBRUN") || return 1
    if [ -z "$before" ] || [ "$before" != "$after" ]; then say "The copy isn't the same as the original."; return 1; fi
    own_sql agora "ANALYZE" >/dev/null || return 1

    MOVING=switched
    set_database "$OWN_URL" || return 1
    if [ -n "$OLD" ]; then
        start || return 1
        healthy "" 60 || { show_log >&2; return 1; }
    fi
    MOVING=""
    retire_shared "$dump"
}

# move_back undoes an unfinished move: Agora runs on the shared database again.
move_back() {
    local was="$MOVING"
    [ -n "$was" ] || return 0
    MOVING=""
    if [ "$was" = switched ]; then
        mac_stop "$LABEL"
        set_database "$SHARED_URL" || say "Put this line back in $ENVFILE: DATABASE_URL='$SHARED_URL'"
    fi
    mac_stop "$DBLABEL"
    # Out of launchd's sight, so it doesn't start at the next login.
    mv "$AGENTS/$DBLABEL.plist" "$DB/" 2>/dev/null || true
    if [ "$was" != server ] && [ -n "$OLD" ]; then
        start || true
        healthy "" 60 || say "Agora doesn't answer. Its log is $ROOT/agora.log"
    fi
}

# retire_shared keeps the old database under another name, so that nothing
# uses it by mistake, and stops Homebrew's PostgreSQL if it was only there for
# Agora.
retire_shared() {
    local name others
    name="agora_moved_$(date +%Y%m%d_%H%M%S)"
    shared_sql postgres "ALTER DATABASE agora RENAME TO $name" >/dev/null 2>&1 || name=agora
    others=$(shared_sql postgres "SELECT (SELECT count(*) FROM pg_database WHERE NOT datistemplate AND datname NOT IN ('postgres', '$name')) + (SELECT count(*) FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema'))") || others=1
    NOTE="Agora's database is now in $DB,
in a PostgreSQL of its own that only you can reach. The old one is kept in
Homebrew's PostgreSQL, named $name, and a copy of it is
$1."
    if [ "$others" = 0 ] && try brew services stop postgresql@16 && ! "$PGBIN/pg_isready" -q -h /tmp -p 5432; then
        NOTE="$NOTE
Homebrew's PostgreSQL held nothing else, so it is stopped now. To start it:
  brew services start postgresql@16"
    else
        NOTE="$NOTE
Homebrew's PostgreSQL still runs, for the other databases in it. It may let in
every program on this Mac, agents too, as its administrator and without a
password. If you don't need it:
  brew services stop postgresql@16"
    fi
    NOTE="$NOTE
If you back up the database with a command of your own, change it to:
  $PGBIN/pg_dump -h $DBRUN -Fc agora"
}

# mac_database gets the database of an installed Agora ready, wherever it is.
mac_database() {
    if uses_own; then
        own_ready || own_server || die "Agora's PostgreSQL doesn't start. Its log is $DB/postgres.log"
    elif uses_shared; then
        step "Giving Agora a PostgreSQL of its own (Agora stops for a moment)"
        trap move_back EXIT
        if move_database; then
            say "${NOTE:-Agora uses it now.}"
        else
            move_back
            NOTE="Agora still uses Homebrew's PostgreSQL, because moving its database didn't
work; the reason is above. That PostgreSQL may let in every program on this
Mac, agents too, without a password. Run this setup again to try again."
            say "$NOTE"
        fi
        trap cleanup EXIT
    fi
}
note() { [ -z "$NOTE" ] || printf '\n%s\n' "$NOTE"; }

# ---- the steps ---------------------------------------------------------------

# tools_of adds what building needs to these packages, when Agora is built here.
tools_of() {
    echo "$@"
    ((BUILD)) || return 0
    if [ "$OS" = linux ]; then echo git golang-go; else echo git go; fi
}

packages() {
    if [ "$OS" = linux ]; then
        local need=()
        for p in $(tools_of postgresql curl openssl); do
            dpkg-query -W -f '${Status}' $p 2>/dev/null | grep 'ok installed' >/dev/null || need+=("$p")
        done
        ((${#need[@]})) || return 0
        step "Installing ${need[*]}"
        apt_get update -q
        apt_get install -y -q "${need[@]}"
    else
        local need=()
        for p in $(tools_of postgresql@16); do brew list --versions $p >/dev/null 2>&1 || need+=("$p"); done
        if ((${#need[@]})); then
            step "Installing ${need[*]}"
            quietly brew install "${need[@]}"
        fi
        PGBIN="$(brew --prefix)/opt/postgresql@16/bin"
        # Homebrew's own PostgreSQL is needed only where Agora still uses it.
        if installed && ! uses_own && ! "$PGBIN/pg_isready" -q -h /tmp; then
            quietly brew services start postgresql@16
            for _ in $(seq 30); do "$PGBIN/pg_isready" -q -h /tmp && break; sleep 1; done
        fi
    fi
}

# own_checkout says whether this script runs from a checkout, and sets SRC.
own_checkout() {
    local here
    here=$(cd "$(dirname "${BASH_SOURCE[0]:-.}")" 2>/dev/null && pwd || true)
    [ -f "${BASH_SOURCE[0]:-}" ] && [ -f "$here/cmd/agora/main.go" ] && SRC="$here"
}

# find_release decides what to install, before anything is installed: a
# package that was given, a release's ready-made one, or else code to build.
find_release() {
    if [ -n "$PACKAGE" ]; then
        unpack "$PACKAGE"
        return
    fi
    ! own_checkout || BUILD=1
    case "$WANT" in "" | v[0-9]*) ;; *) BUILD=1 ;; esac
    ((!BUILD)) || return 0
    local arch file sums sum
    case "$(uname -m)" in aarch64 | arm64) arch=arm64 ;; x86_64 | amd64) arch=amd64 ;; *) BUILD=1; return 0 ;; esac
    # A 32-bit system can run on a 64-bit processor.
    [ "$(getconf LONG_BIT)" = 64 ] || { BUILD=1; return 0; }
    V="$WANT"
    if [ -z "$V" ]; then
        V=$(curl -fsSL -o /dev/null -w '%{url_effective}' "$RELEASES/latest" || true)
        V="${V##*/}"
    fi
    case "$V" in v[0-9]*) ;; *) BUILD=1; return 0 ;; esac
    if [ -z "$WANT" ] && [ "$OLD" != "$V" ] && later "$OLD" "$V"; then
        say "This Agora, $OLD, is newer than the latest release, $V: nothing to update"
        V="$OLD"
        return 0
    fi
    if [ "$OLD" = "$V" ] && healthy "$V" 2; then return 0; fi
    file="agora-$(uname -s | tr A-Z a-z)-$arch.tar.gz"
    WORK=$(mktemp -d)
    if ! sums=$(curl -fsSL "$RELEASES/download/$V/SHA256SUMS" 2>/dev/null) || ! sum=$(printf '%s\n' "$sums" | awk -v f="$file" '$2 == f {print $1}') || [ -z "$sum" ]; then
        say "There is no ready-made package of Agora $V for this computer, so it is built here."
        BUILD=1
        return 0
    fi
    step "Downloading Agora $V"
    curl -fL --retry 3 --progress-bar -o "$WORK/$file" "$RELEASES/download/$V/$file" || die "the download failed; run this again"
    [ "$(sha256 "$WORK/$file")" = "$sum" ] || die "the download doesn't match its checksum, so it isn't installed. Run this again"
    unpack "$WORK/$file"
}
sha256() { if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | awk '{print $1}'; }

# unpack puts a package in a folder of its own and reads its version.
unpack() {
    [ -n "$WORK" ] || WORK=$(mktemp -d)
    OUT="$WORK/out"
    mkdir "$OUT"
    tar -xzf "$1" -C "$OUT" || die "$1 isn't a package of Agora"
    V=$(cat "$OUT/VERSION" 2>/dev/null || true)
    # It becomes the name of a folder.
    case "$V" in "" | .* | *[!A-Za-z0-9.+_-]*) die "$1 isn't a package of Agora" ;; esac
    [ -f "$OUT/agora" ] && [ -f "$OUT/agora.service" ] && [ -d "$OUT/kolo" ] || die "$1 isn't a package of Agora"
    [ "$("$OUT/agora" version 2>/dev/null)" = "agora $V" ] || die "this package isn't for this computer ($(uname -sm))"
    rm "$OUT/VERSION"
}

# later says whether version $1, such as v1.0.1-3-gabc1234, comes after $2.
later() {
    case "$1" in v[0-9]*) ;; *) return 1 ;; esac
    [ "$1" != "$2" ] && [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | tail -1)" = "$1" ]
}

# get_code finds the checkout this script is in, or keeps one in ~/Agora, at
# the latest release or the version that was asked for.
get_code() {
    if ! own_checkout; then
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
            step "This Agora, $OLD, is newer than the latest release, $ref: nothing to update"
            note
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
    OUT="$out"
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
    [ "$OS" != linux ] || cp deploy/agora.service "$out/"
    cd /
}

# put_release copies the build to its own folder, without switching to it.
put_release() {
    # Never over a program that is running: into a new folder, then in place.
    local dir="$ROOT/releases/$V"
    as_root rm -rf "$dir.new"
    if [ "$OS" = linux ]; then
        as_root install -d -m 0755 "$ROOT" "$ROOT/releases" "$dir.new"
        as_root cp -r "$OUT/." "$dir.new/"
        as_root chown -R root:root "$dir.new"
        as_root chmod -R a+rX "$dir.new"
    else
        mkdir -p "$dir.new" "$FILES"
        cp -R "$OUT/." "$dir.new/"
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
    elif ! installed || uses_own; then
        own_database || die "Agora's PostgreSQL doesn't work. Its log is $DB/postgres.log"
    fi
}

settings() {
    PORT=8090
    while port_used "$PORT"; do PORT=$((PORT + 1)); done
    local db="postgres://agora@/agora?host=/var/run/postgresql&sslmode=disable" tmp
    [ "$OS" = linux ] || db="$OWN_URL"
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
        # A release from before 0265 has no service file; it runs with the one here.
        [ ! -f "$ROOT/current/agora.service" ] || as_root cp "$ROOT/current/agora.service" /etc/systemd/system/agora.service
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
        if [ "$OS" = linux ]; then cd / && as_postgres pg_dump -Fc agora </dev/null >"$DUMP"
        elif uses_own; then "$PGBIN/pg_dump" -h "$DBRUN" -p 5432 -Fc agora </dev/null >"$DUMP"
        else "$PGBIN/pg_dump" -Fc -d "$(setting DATABASE_URL)" </dev/null >"$DUMP"; fi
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
    find_release
    packages
    [ "$OS" = linux ] || mac_database
    ((!BUILD)) || get_code
    if [ "$OLD" = "$V" ] && healthy "$V" 2; then
        step "Agora $V is the newest version, and it is running"
        note
        exit 0
    fi
    ((!BUILD)) || build
    [ -n "$OUT" ] || {
        show_log >&2
        die "Agora $V is installed but isn't running; its log is above. To put a release in its place, run this with --version and that release"
    }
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
        note
        exit 0
    fi
    [ -n "$HTTPS" ] || case "$ADDRESS" in *.ts.net | *.ts.net:*) HTTPS=tailscale ;; *) HTTPS=photon; port_used 443 && ! photon_ours && HTTPS=none ;; esac
    https
    finish
    exit 0
fi

say "${B}Setting up Agora on this computer${N}"
say "It installs PostgreSQL, downloads Agora, and runs it as a service. It takes a"
say "minute or two, and about 1 GB of disk."
say ""
[ "$(df -Pk "$HOME" | awk 'NR==2 {print $4}')" -gt 1500000 ] || die "there is less than 1.5 GB free here"
choose_address
say ""
say "Agora's address will be ${B}https://$ADDRESS${N}"
ask "Set it up now? [Y/n]" y
case "$REPLY" in [Nn]*) exit 0 ;; esac
if [ -n "$SUDO" ]; then
    if ((TTY)); then sudo true </dev/tty; else sudo -n true 2>/dev/null; fi || die "this needs sudo, and it asks for a password; run it in a terminal"
fi
find_release
packages
if ((BUILD)); then
    get_code
    build
fi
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
