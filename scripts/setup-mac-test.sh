#!/usr/bin/env bash
#
# Tests what setup.sh does with the database on a Mac (0229): a new install,
# moving an older one's database out of Homebrew's PostgreSQL, and going back
# when a step of that fails.
#
#   scripts/setup-mac-test.sh [EMPTY_FOLDER]
#
# It runs the real setup.sh with a home folder of its own and PostgreSQL's real
# programs. brew, launchctl, git, go, curl and lsof are stand-ins, and so is
# Agora. The stand-ins for PostgreSQL's programs send what is meant for
# Homebrew's server, at /tmp, to a server the test makes, and refuse every
# other place outside the test's folder: this Mac's own PostgreSQL, services
# and Agora are never touched. The folder is left for you to look at and remove.
set -euo pipefail
export LC_ALL=en_US.UTF-8

HERE=$(cd "$(dirname "$0")/.." && pwd)
REAL=${PG_BIN:-/opt/homebrew/opt/postgresql@16/bin}
[ -x "$REAL/initdb" ] || { echo "SKIP: no PostgreSQL 16 in $REAL (set PG_BIN)"; exit 0; }
BASE=${1:-$(mktemp -d /tmp/agst.XXXX)}
mkdir -p "$BASE"
BASE=$(cd "$BASE" && pwd -P)
[ -z "$(ls -A "$BASE")" ] || { echo "$BASE isn't empty" >&2; exit 2; }
ME=$(id -un)
FAILED=0 T=""

ok() { echo "  ok    $*"; }
bad() { echo "  FAIL  $*"; FAILED=1; }
check() { # check "what" command...
    local what="$1"
    shift
    if "$@" >/dev/null 2>&1; then ok "$what"; else bad "$what"; fi
}
check_not() { local what="$1"; shift; if "$@" >/dev/null 2>&1; then bad "$what"; else ok "$what"; fi; }

# ---- the stand-ins -------------------------------------------------------------

program() { # program path: makes an executable of stdin
    cat >"$1"
    chmod 755 "$1"
}

new_case() { # new_case folder "name": a short folder, for the sockets in it
    stop_case
    T="$BASE/$1"
    echo "$2"
    mkdir -p "$T/h" "$T/bin" "$T/brew/opt/postgresql@16/bin" "$T/jobs" "$T/shared"
    chmod 700 "$T/shared"
    cp "$HERE/setup.sh" "$T/setup.sh"
    echo v2.0.0 >"$T/version"

    program "$T/bin/uname" <<<$'#!/bin/sh\necho Darwin'
    program "$T/bin/tailscale" <<<$'#!/bin/sh\nexit 1'
    program "$T/bin/git" <<'X'
#!/bin/bash
[ "$1" != -C ] || shift 2
case "$1" in
    clone) mkdir -p "$4/.git" ;;
    tag) cat "$T/version" ;;
    describe) cat "$T/version" ;;
    rev-parse) case "$*" in *origin/*) exit 1 ;; *) echo "${@: -1}" ;; esac ;;
    merge-base) exit 1 ;;
esac
X
    program "$T/bin/go" <<'X'
#!/bin/bash
while (($#)); do [ "$1" = -o ] && out="$2"; shift; done
mkdir -p "$(dirname "$out")"
cp "$T/agora" "$out"
X
    # Agora: reads its database like the real one, and keeps a connection.
    program "$T/agora" <<'X'
#!/bin/bash
psql() { "$T/brew/opt/postgresql@16/bin/psql" -X "$@"; }
case "$1" in
    version) echo "agora $(cat "$T/version")" ;;
    setup-link)
        set -a; . "$HOME/agora-server/agora.env"; set +a
        psql -d "$DATABASE_URL" -Atc 'SELECT 1' >/dev/null && echo "  https://agora.example.com/setup/x"
        ;;
    serve)
        rm -f "$T/healthy"
        case "$DATABASE_URL$(cat "$T/fail" 2>/dev/null)" in *agora-server*agora) echo "agora: broken on purpose" >&2; exit 1 ;; esac
        psql -d "$DATABASE_URL" -Atqc 'CREATE TABLE IF NOT EXISTS starts (at timestamptz DEFAULT now()); INSERT INTO starts DEFAULT VALUES' || exit 1
        basename "$(readlink "$HOME/agora-server/current")" >"$T/healthy"
        exec 3> >(psql -d "$DATABASE_URL" -Atq >/dev/null 2>&1)
        echo 'SELECT 1;' >&3
        trap 'rm -f "$T/healthy"; exit 0' TERM
        while :; do sleep 0.2; done
        ;;
esac
X
    program "$T/bin/curl" <<'X'
#!/bin/bash
[ -s "$T/healthy" ] && echo "ok $(cat "$T/healthy")"
X
    program "$T/bin/lsof" <<<$'#!/bin/bash\n[ -s "$T/healthy" ] && [[ "$*" == *:8090\ * ]]'
    program "$T/bin/launchctl" <<'X'
#!/bin/bash
case "$1" in
    bootstrap)
        label=$(basename "$3" .plist)
        prog=$(sed -n 's/^<string>\(.*\)<\/string>$/\1/p' "$3" | head -1)
        [ -f "$T/jobs/$label" ] && kill -0 "$(cat "$T/jobs/$label")" 2>/dev/null && exit 5
        env -i T="$T" HOME="$HOME" USER="$USER" PATH=/usr/bin:/bin "$prog" >/dev/null 2>>"$T/$label.log" </dev/null &
        echo $! >"$T/jobs/$label"
        ;;
    bootout)
        label=${2##*/}
        [ -f "$T/jobs/$label" ] || exit 3
        pid=$(cat "$T/jobs/$label")
        mv "$T/jobs/$label" "$T/jobs-ended"
        kill -TERM "$pid" 2>/dev/null || exit 0
        for _ in $(seq 100); do kill -0 "$pid" 2>/dev/null || exit 0; sleep 0.1; done
        echo "$label didn't stop on TERM" >>"$T/stuck"
        ;;
esac
X
    program "$T/bin/brew" <<'X'
#!/bin/bash
echo "$*" >>"$T/brew.log"
export LC_ALL=en_US.UTF-8 # as in the service brew makes
case "$*" in
    --prefix) echo "$T/brew" ;;
    "services start postgresql@16") "$REAL/pg_ctl" -D "$T/shared-data" -l "$T/shared.log" -w start ;;
    "services stop postgresql@16") "$REAL/pg_ctl" -D "$T/shared-data" -m fast -w stop ;;
esac
X
    local p
    for p in psql pg_dump pg_restore createdb pg_isready initdb postgres; do
        program "$T/brew/opt/postgresql@16/bin/$p" <<X
#!/bin/bash
REAL="$REAL" me=$p
X
        cat >>"$T/brew/opt/postgresql@16/bin/$p" <<'X'
args=() host=""
while (($#)); do
    case "$1" in
        -h) host="$2"; [ "$2" != /tmp ] || host="$T/shared"; args+=(-h "$host"); shift ;;
        postgres:///agora\?host=/tmp) host="$T/shared"; args+=("postgres:///agora?host=$host") ;;
        postgres:///agora\?host=*) host="${1#*host=}"; host="${host%%&*}"; args+=("$1") ;;
        *) args+=("$1") ;;
    esac
    shift
done
case "$me$host" in initdb | postgres | *"$T"/*) ;; *) echo "$me: $host is outside the test" >&2; exit 99 ;; esac
fail=$(cat "$T/fail" 2>/dev/null)
# Once: the update's own dump, later, is to work.
case "$fail" in "$me") mv "$T/fail" "$T/failed"; echo "$me: broken on purpose" >&2; exit 1 ;; esac
[ "$me" != pg_dump ] || case "$fail" in TERM | INT | HUP) kill -"$fail" "$(cat "$T/setup.pid")"; sleep 1; exit 1 ;; esac
[ "$me$fail" = pg_restorecopy ] || exec "$REAL/$me" "${args[@]}"
if "$REAL/$me" "${args[@]}"; then
    "$REAL/psql" -X -q -h "$T/h/agora-server/db/run" -d agora -c "UPDATE rooms SET name = name || '!' WHERE id = 7"
fi
X
    done
}

stop_case() {
    [ -n "$T" ] || return 0
    local j
    for j in "$T"/jobs/*; do
        [ -f "$j" ] && kill -TERM "$(cat "$j")" 2>/dev/null
    done
    [ -f "$T/shared-data/postmaster.pid" ] && "$REAL/pg_ctl" -D "$T/shared-data" -m fast -w stop >/dev/null
    T=""
    sleep 1
}
trap stop_case EXIT

setup() { # setup args...: runs setup.sh as piped from curl, with no terminal
    env -i T="$T" REAL="$REAL" HOME="$T/h" USER="$ME" PATH="$T/bin:/usr/bin:/bin:/usr/sbin:/sbin" TMPDIR="${TMPDIR:-/tmp}" PGPORT=1 PGHOST=/nonexistent \
        /usr/bin/python3 -I -c 'import os,sys; os.setsid(); open(sys.argv[1],"w").write(str(os.getpid())); os.execv("/bin/bash", ["/bin/bash", "-c", "exec /bin/bash \"$0\" \"$@\""] + sys.argv[2:])' \
        "$T/setup.pid" "$T/setup.sh" "$@" >"$T/out.txt" 2>&1 </dev/null
}
service() { env T="$T" HOME="$T/h" USER="$ME" "$T/bin/launchctl" "$@"; }
own() { "$REAL/psql" -X -h "$T/h/agora-server/db/run" -p 5432 -d "${2:-agora}" -Atc "$1"; }
shared() { "$REAL/psql" -X -h "$T/shared" -p 5432 -d "${2:-agora}" -Atc "$1"; }
url() { sed -n "s/^DATABASE_URL='\(.*\)'$/\1/p" "$T/h/agora-server/agora.env"; }
is() { [ "$1" = "$2" ]; }
said() { grep -qF -- "$1" "$T/out.txt"; }
OWN='postgres:///agora?host=HOME/agora-server/db/run&port=5432'

# An Agora set up before 0229: Homebrew's PostgreSQL as brew makes it.
older_agora() {
    "$REAL/initdb" -D "$T/shared-data" -E UTF8 --locale=en_US.UTF-8 >/dev/null 2>&1
    printf "listen_addresses = ''\nunix_socket_directories = '%s'\n" "$T/shared" >>"$T/shared-data/postgresql.conf"
    "$REAL/pg_ctl" -D "$T/shared-data" -l "$T/shared.log" -w start >/dev/null
    "$REAL/createdb" -h "$T/shared" -p 5432 agora
    "$REAL/psql" -X -q -h "$T/shared" -p 5432 -d agora <<'SQL'
CREATE TABLE rooms (id bigserial PRIMARY KEY, name text NOT NULL, icon bytea, at timestamptz DEFAULT now(), x double precision DEFAULT random());
INSERT INTO rooms (name, icon) SELECT 'Raum ' || g || ' ä 👋', decode(md5(g::text), 'hex') FROM generate_series(1, 5000) g;
CREATE INDEX ON rooms (name);
CREATE SCHEMA portiko;
CREATE TABLE portiko."Odd Name" (k text PRIMARY KEY, v jsonb, r bigint REFERENCES public.rooms);
INSERT INTO portiko."Odd Name" VALUES ('a', '{"b": [1, 2]}', 7);
CREATE TABLE portiko.empty (k text);
CREATE FUNCTION touch() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN NEW.at = now(); RETURN NEW; END';
CREATE TRIGGER t BEFORE UPDATE ON rooms FOR EACH ROW EXECUTE FUNCTION touch();
SQL
    local a="$T/h/agora-server"
    mkdir -p "$a/releases/v1.0.0" "$a/files"
    cp "$T/agora" "$a/releases/v1.0.0/agora"
    ln -sfn releases/v1.0.0 "$a/current"
    printf "BASE_URL=https://agora.example.com\nPORT=8090\nDATABASE_URL='postgres:///agora?host=/tmp'\nCOOKIE_KEY=abc\n# mine\nX='a b'\n" >"$a/agora.env"
    chmod 600 "$a/agora.env"
    printf '#!/bin/sh\nset -a\n. "$HOME/agora-server/agora.env"\nset +a\nexec "$HOME/agora-server/current/agora" serve\n' >"$a/run.sh"
    chmod 700 "$a/run.sh"
    mkdir -p "$T/h/Library/LaunchAgents"
    printf '<string>%s</string>\n' "$a/run.sh" >"$T/h/Library/LaunchAgents/dev.kolonnade.agora.plist"
    service bootstrap gui/1 "$T/h/Library/LaunchAgents/dev.kolonnade.agora.plist"
    for _ in $(seq 50); do [ -s "$T/healthy" ] && break; sleep 0.1; done
    BEFORE=$(shared "$SUM")
}
SUM="SELECT count(*), sum(hashtext(name || icon::text || at::text || x::text)), (SELECT last_value FROM rooms_id_seq), (SELECT v FROM portiko.\"Odd Name\") FROM rooms"

moved() { # the state after a move that worked
    check "setup succeeded" is "$RC" 0
    check "the setting names Agora's own PostgreSQL" is "$(url)" "${OWN/HOME/$T/h}"
    check "every row is there" is "$(own "$SUM")" "$BEFORE"
    check "the other settings are as they were" is "$(grep -v '^DATABASE_URL=' "$T/h/agora-server/agora.env" | tr '\n' ,)" "BASE_URL=https://agora.example.com,PORT=8090,COOKIE_KEY=abc,# mine,X='a b',"
    check "the settings are private" is "$(stat -f %Lp "$T/h/agora-server/agora.env")" 600
    check "Agora runs, version $1" is "$(cat "$T/healthy")" "$1"
    check "Agora started on the copy" test "$(own 'SELECT count(*) FROM starts')" -ge 2
    check "the dump is private" is "$(stat -f %Lp "$T"/h/agora-backups/before-own-database-*.dump | sort -u)" 600
}
private_server() {
    check "no network" is "$(own 'SHOW listen_addresses')" ""
    check "only the socket's peer rule" is "$(own 'SELECT type, auth_method FROM pg_hba_file_rules')" "local|peer"
    check "private folders" is "$(stat -f %Lp "$T/h/agora-server/db" "$T/h/agora-server/db/run" "$T/h/agora-server/db/data" | sort -u)" 700
    check "UTF-8" is "$(own 'SHOW server_encoding')" UTF8
}
stayed() { # the state after a move that failed
    check "the setting is as it was" is "$(url)" 'postgres:///agora?host=/tmp'
    check "the old database is untouched" is "$(shared "$SUM")" "$BEFORE"
    check "Agora runs, version $1" is "$(cat "$T/healthy" 2>/dev/null)" "$1"
    check_not "the new server is stopped" own 'SELECT 1' postgres
    check_not "and doesn't start at login" test -e "$T/h/Library/LaunchAgents/dev.kolonnade.agora.db.plist"
}
run() { RC=0; { setup "$@" || RC=$?; } 2>/dev/null; }

# ---- the cases -----------------------------------------------------------------

new_case p "a new install from a package"
mkdir -p "$T/pack/kolo"
cp "$T/agora" "$T/pack/agora"
echo unit >"$T/pack/agora.service"
echo v2.0.0 >"$T/pack/VERSION"
tar -czf "$T/agora.tar.gz" -C "$T/pack" .
rm "$T/bin/go" "$T/bin/git"
RC=0; setup --yes --https none --address agora.example.com --package "$T/agora.tar.gz" || RC=$?
check "setup succeeded, without Go and git" is "$RC" 0
check "Agora runs, version v2.0.0" is "$(cat "$T/healthy")" v2.0.0
check_not "neither was installed" grep -E 'install.*(go|git)' "$T/brew.log"

new_case a "A new install"
run --yes --https none --address agora.example.com
check "setup succeeded" is "$RC" 0
check "the setting names Agora's own PostgreSQL" is "$(url)" "${OWN/HOME/$T/h}"
private_server
check_not "Homebrew's PostgreSQL isn't started" grep -q 'services start' "$T/brew.log"
check "it ends with the first account's link" said 'https://agora.example.com/setup/x'
run
check "again: nothing to do" said 'is the newest version, and it is running'
own 'CREATE TABLE keep (x int); INSERT INTO keep VALUES (42)' >/dev/null
start=$SECONDS
service bootout gui/1/dev.kolonnade.agora.db
check "the server stops at once, with Agora connected" test $((SECONDS - start)) -lt 5
check "and cleanly" is "$("$REAL/pg_controldata" "$T/h/agora-server/db/data" | sed -n 's/^Database cluster state: *//p')" "shut down"
# As after a power cut: the number is another program's now.
printf '%s\n%s\n1\n5432\n\n\n' $$ "$T/h/agora-server/db/data" >"$T/h/agora-server/db/data/postmaster.pid"
echo v3.0.0 >"$T/version"
run
check "an update starts it, past a leftover lock file" is "$RC" 0
check "Agora runs, version v3.0.0" is "$(cat "$T/healthy")" v3.0.0
check "the data is still there" is "$(own 'SELECT x FROM keep')" 42
check "a dump before the update" "$REAL/pg_restore" -l "$T"/h/agora-backups/before-v3.0.0-*.dump
printf '#\n' >"$T/fail"
# A settings file from an older backup, put back on this Mac.
"$REAL/initdb" -D "$T/shared-data" >/dev/null 2>&1
printf "listen_addresses = ''\nunix_socket_directories = '%s'\n" "$T/shared" >>"$T/shared-data/postgresql.conf"
sed -i '' "s|^DATABASE_URL=.*|DATABASE_URL='postgres:///agora?host=/tmp'|" "$T/h/agora-server/agora.env"
run
check "older settings, no old database: it uses the one it has" is "$(url)" "${OWN/HOME/$T/h}"
check "with its data" is "$(own 'SELECT x FROM keep')" 42

new_case b "An update moves the database"
older_agora
run
moved v2.0.0
private_server
check_not "Homebrew's PostgreSQL, now of no use, is stopped" shared 'SELECT 1' postgres
"$REAL/pg_ctl" -D "$T/shared-data" -l "$T/shared.log" -w start >/dev/null
old=$(shared "SELECT datname FROM pg_database WHERE datname LIKE 'agora%'" postgres)
check "the old database is kept, as $old" is "$(shared "$SUM" "$old")" "$BEFORE"
check "and setup says where" said "$old"
check_not "nothing was stuck" test -e "$T/stuck"

new_case c "Already the newest version, with other databases in Homebrew's PostgreSQL"
older_agora
"$REAL/createdb" -h "$T/shared" -p 5432 other
echo v1.0.0 >"$T/version"
run
moved v1.0.0
check "Homebrew's PostgreSQL still runs, for the other one" shared 'SELECT 1' other
check "and setup says what that means" said 'It may let in'

n=0
for f in pg_dump pg_restore copy agora TERM INT HUP; do
    new_case "d$((n++))" "The move fails: $f"
    older_agora
    echo "$f" >"$T/fail"
    run
    case "$f" in
        TERM | INT | HUP) check_not "setup stopped" is "$RC" 0; stayed v1.0.0 ;;
        *) check "the update itself still worked" is "$RC" 0; stayed v2.0.0; check "setup says so" said "Agora still uses Homebrew's PostgreSQL" ;;
    esac
    [ "$f" != copy ] || check "because the copy differs" said "The copy isn't the same"
    BEFORE=$(shared "$SUM")
    echo >"$T/fail"
    run
    echo "  then again, without the failure"
    moved v2.0.0
done

stop_case
if ((FAILED)); then echo "FAILED; look in $BASE"; exit 1; fi
echo "all passed; the test's files are in $BASE"
