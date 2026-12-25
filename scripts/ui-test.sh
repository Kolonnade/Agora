#!/usr/bin/env bash
# Agora's UI tests (docs/ui-testing.md). Builds Agora from the working tree,
# runs it on a free port with a fresh database and mock accounts, and runs:
#
#   Chromium, desktop and phone        on this machine, headless
#   iOS Safari on an iPhone Simulator  in a disposable Tart VM
#
# Usage:
#   scripts/ui-test.sh              all suites
#   scripts/ui-test.sh --chromium   Chromium only (no VM; for iterating)
#
# Exit status is 0 only when every suite that ran passed. Screenshots and the
# Safari result bundle land in build/ui-tests/<run>/.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SAFARI=1
for a in "$@"; do
    case "$a" in
        --chromium) SAFARI=0 ;;
        -h|--help)  sed -n '2,14p' "$0"; exit 0 ;;
        *)          echo "unknown option: $a" >&2; exit 2 ;;
    esac
done

RUN="$(date +%Y%m%d-%H%M%S)-$$"
OUT="$ROOT/build/ui-tests/$RUN"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/agora-ui.XXXXXX")"
DB="agora_ui_${RUN//-/_}"
PREFIX="agora-uitest"
CLONE="$PREFIX-$RUN"
mkdir -p "$OUT"

say()  { printf '==> %s\n' "$*"; }
fail() { printf '!! %s\n' "$*" >&2; exit 1; }

FWD_PID="" TART_PID="" LEASE_ID="" VM_UP=0 DB_MADE=0 OR_PID="" ES_PID="" NM_PID="" NM_MADE=0 VM_LOCKED=0
# One Agora VM at a time on this host, deploys included (Homelab's request):
# runs queue on this lock before taking a tart-lease slot. shlock writes our
# pid and breaks a lock whose pid is dead, so a killed run can't wedge it.
VM_LOCK="${XDG_STATE_HOME:-$HOME/.local/state}/agora-uitest-vm.lock"
cleanup() {
    local rc=$?
    trap - EXIT INT TERM HUP
    [[ -n "$LEASE_ID" ]] && { tart-lease release --id "$LEASE_ID" >/dev/null 2>&1 || true; }
    if (( VM_UP )); then
        tart stop "$CLONE" >/dev/null 2>&1 || true
        tart delete "$CLONE" >/dev/null 2>&1 || true
    fi
    [[ -n "$TART_PID" ]] && { kill "$TART_PID" 2>/dev/null || true; }
    [[ -n "$FWD_PID" ]] && { kill "$FWD_PID" 2>/dev/null || true; wait "$FWD_PID" 2>/dev/null || true; }
    [[ -n "$OR_PID" ]] && { kill "$OR_PID" 2>/dev/null || true; wait "$OR_PID" 2>/dev/null || true; }
    [[ -n "$ES_PID" ]] && { kill "$ES_PID" 2>/dev/null || true; wait "$ES_PID" 2>/dev/null || true; }
    [[ -f "$WORK/agora.pid" ]] && { kill "$(cat "$WORK/agora.pid")" 2>/dev/null || true; sleep 0.3; }
    [[ -n "$NM_PID" ]] && { kill "$NM_PID" 2>/dev/null || true; wait "$NM_PID" 2>/dev/null || true; }
    (( NM_MADE )) && { dropdb --if-exists "${DB}_nm" >/dev/null 2>&1 || true; }
    (( DB_MADE )) && { dropdb --if-exists "$DB" >/dev/null 2>&1 || true; }
    (( VM_LOCKED )) && [[ "$(cat "$VM_LOCK" 2>/dev/null)" == "$$" ]] && rm -f "$VM_LOCK"
    cp "$WORK/agora.log" "$WORK/agora-nm.log" "$OUT/" 2>/dev/null || true
    rm -rf "$WORK"
    exit "$rc"
}
trap cleanup EXIT
# Ctrl-C, kill, and a closed Pane or terminal (HUP) all clean up.
trap 'exit 130' INT TERM HUP

# ---- preflight --------------------------------------------------------------

command -v node >/dev/null || fail "node not found (Node 22 or later)"
(( $(node -p 'process.versions.node.split(".")[0]') >= 22 )) || fail "Node 22 or later is needed"
command -v createdb >/dev/null || fail "createdb not found: Postgres client tools are needed"

find_chrome() {
    [[ -n "${CHROME:-}" ]] && { echo "$CHROME"; return; }
    local c best="" rev bestrev=0
    for c in "$HOME"/Library/Caches/ms-playwright/chromium_headless_shell-*/chrome-*/chrome-headless-shell \
             "$HOME"/.cache/ms-playwright/chromium_headless_shell-*/chrome-*/headless_shell \
             "$HOME"/Library/Caches/ms-playwright/chromium-*/chrome-mac*/Chromium.app/Contents/MacOS/Chromium \
             "$HOME"/.cache/ms-playwright/chromium-*/chrome-linux*/chrome; do
        [[ -x "$c" ]] || continue
        rev=$(printf '%s' "$c" | sed -E 's#.*/chromium(_headless_shell)?-([0-9]+)/.*#\2#')
        (( rev > bestrev )) && { best="$c"; bestrev=$rev; }
    done
    [[ -n "$best" ]] && { echo "$best"; return; }
    command -v chromium || command -v google-chrome || return 1
}
CHROME_BIN="$(find_chrome)" || fail "no Chromium: set CHROME, or run: npx playwright install chromium-headless-shell"

if (( SAFARI )); then
    command -v tart >/dev/null || fail "Tart is not installed (brew install cirruslabs/cli/tart); or run with --chromium"
    command -v xcodegen >/dev/null || fail "xcodegen is not installed (brew install xcodegen)"
    if command -v tart-golden >/dev/null; then
        # While another run clones the golden, tart-golden can briefly not
        # see it ("no golden image"): ask again for a minute before failing.
        GOLDEN=""
        for _ in 1 2 3 4 5 6; do
            GOLDEN="$(tart-golden require --xcode 27.0 2>/dev/null)" && break
            GOLDEN=""; sleep 10
        done
        [[ -n "$GOLDEN" ]] || GOLDEN="$(tart-golden require --xcode 27.0)" || fail "no usable Tart golden image (tart-golden require)"
    else
        GOLDEN="${TART_GOLDEN:-uitest-golden}"
    fi
    tart list | awk '{print $2}' | grep -qx "$GOLDEN" || fail "no Tart golden image '$GOLDEN' (see docs/ui-testing.md)"
fi

# ---- Agora ------------------------------------------------------------------

PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
BASE="http://localhost:$PORT"
# A stand-in for OpenRouter's public catalogue (0094, 0096), so the tests
# never reach openrouter.ai: GET /api/v1/models serves a fixture with image
# models for the agent form's Image model picker.
OR_PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
mkdir -p "$WORK/openrouter/api/v1"
cp "$ROOT/scripts/ui/openrouter-models.json" "$WORK/openrouter/api/v1/models"
python3 -m http.server --bind 127.0.0.1 --directory "$WORK/openrouter" "$OR_PORT" > "$WORK/openrouter.log" 2>&1 &
OR_PID=$!
for _ in $(seq 1 50); do curl -fs "http://127.0.0.1:$OR_PORT/api/v1/models" >/dev/null 2>&1 && break; sleep 0.1; done
# A stand-in for Earshot (0120): voice messages are transcribed to a fixed
# Korean sentence, so the tests never reach the minis.
ES_PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
python3 "$ROOT/scripts/ui/earshot.py" "$ES_PORT" uitest-key > "$WORK/earshot.log" 2>&1 &
ES_PID=$!
for _ in $(seq 1 50); do curl -fs "http://127.0.0.1:$ES_PORT/earshot/healthz" >/dev/null 2>&1 && break; sleep 0.1; done
say "Agora from the working tree on $BASE (database $DB)"
# Real versions (not "dev"), so the stale-tab check (0080) is on; the
# "-next" build is what scripts/ui/redeploy.sh switches to mid-test.
# The iPhone in the VM has no microphone: only this build gives it one (0271).
cat "$ROOT/scripts/ui/fake-mic.js" "$ROOT/web/static/js/listen.mjs" > "$WORK/listen.mjs"
printf '{"Replace":{"%s":"%s"}}' "$ROOT/web/static/js/listen.mjs" "$WORK/listen.mjs" > "$WORK/overlay.json"
( cd "$ROOT" && go build -overlay "$WORK/overlay.json" -ldflags "-X github.com/Kolonnade/Agora/internal/server.Version=ui-$RUN" -o "$WORK/agora" ./cmd/agora )
( cd "$ROOT" && go build -overlay "$WORK/overlay.json" -ldflags "-X github.com/Kolonnade/Agora/internal/server.Version=ui-$RUN-next" -o "$WORK/agora-next" ./cmd/agora )
createdb "$DB"; DB_MADE=1
mkdir -p "$WORK/storage"
cat > "$WORK/env" <<EOF
PORT=$PORT
BASE_URL=$BASE
INSECURE=1
DATABASE_URL=postgres://localhost:5432/$DB?sslmode=disable
COOKIE_KEY=$(openssl rand -hex 32)
SESSION_KEY=$(openssl rand -hex 32)
PORTIKO_EMBEDDED=1
PORTIKO_CRYPTO_KEY=$(openssl rand -hex 32)
PORTIKO_PASSWORDS=allow
PORTIKO_REGISTRATION=open
PORTIKO_TEST_MAIL_DOMAINS=example.test
STORAGE_DIR=$WORK/storage
SIGNUP=open
OPENROUTER_URL=http://127.0.0.1:$OR_PORT/api/v1
EARSHOT_URL=http://127.0.0.1:$ES_PORT/earshot
EARSHOT_KEY=uitest-key
MOUTHPIECE_URL=http://127.0.0.1:$ES_PORT/mouthpiece
MOUTHPIECE_KEY=uitest-key
EOF
# Web Push on, with a throwaway key pair (0119). The Chromium suite stands in
# for the push service and removes its device again: nothing is ever sent.
"$WORK/agora" vapid-keys >> "$WORK/env"
( set -a; . "$WORK/env"; set +a; exec "$WORK/agora" serve ) > "$WORK/agora.log" 2>&1 &
echo $! > "$WORK/agora.pid"
for _ in $(seq 1 600); do curl -fs "$BASE/healthz" >/dev/null 2>&1 && break; sleep 0.1; done
curl -fs "$BASE/healthz" >/dev/null || { tail -20 "$WORK/agora.log" >&2; fail "Agora did not start"; }

say "Seeding a mock account and rooms"
AGORA="$BASE" PORTIKO_LOG="$WORK/agora.log" python3 "$ROOT/scripts/ui/seed.py" > "$WORK/seed.json"
seedv() { python3 -c "import json,sys; d=json.load(open('$WORK/seed.json')); print(eval(sys.argv[1]))" "$1"; }

RESULTS=()
FAILED=0

# ---- Chromium ---------------------------------------------------------------

say "Chromium: desktop and phone ($CHROME_BIN)"
if AGORA_REDEPLOY="$ROOT/scripts/ui/redeploy.sh $WORK $BASE" EARSHOT_STANDIN="http://127.0.0.1:$ES_PORT/earshot" node "$ROOT/scripts/ui/chromium.mjs" "$CHROME_BIN" "$BASE" "$WORK/seed.json" "$OUT/chromium"; then
    RESULTS+=("chromium passed")
else
    RESULTS+=("chromium FAILED"); FAILED=1
fi

# ---- talking and listening (0271, 0272) -------------------------------------

say "Chromium: talking hands-free and reading aloud"
if node "$ROOT/scripts/ui/voice.mjs" "$CHROME_BIN" "$BASE" "$WORK/seed.json" "$OUT/voice" "http://127.0.0.1:$ES_PORT/earshot"; then
    RESULTS+=("voice passed")
else
    RESULTS+=("voice FAILED"); FAILED=1
fi

# ---- without email (0207) ---------------------------------------------------

# A second, empty Agora: no mail server, so people join by link.
NM_PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
say "Chromium: an Agora without email on http://localhost:$NM_PORT"
createdb "${DB}_nm"; NM_MADE=1
mkdir -p "$WORK/storage-nm"
cat > "$WORK/env-nm" <<EOF
PORT=$NM_PORT
BASE_URL=http://localhost:$NM_PORT
INSECURE=1
DATABASE_URL=postgres://localhost:5432/${DB}_nm?sslmode=disable
COOKIE_KEY=$(openssl rand -hex 32)
SESSION_KEY=$(openssl rand -hex 32)
PORTIKO_EMBEDDED=1
PORTIKO_NO_MAIL=1
PORTIKO_CRYPTO_KEY=$(openssl rand -hex 32)
STORAGE_DIR=$WORK/storage-nm
EOF
( set -a; . "$WORK/env-nm"; set +a; exec "$WORK/agora" serve ) > "$WORK/agora-nm.log" 2>&1 &
NM_PID=$!
for _ in $(seq 1 600); do curl -fs "http://localhost:$NM_PORT/healthz" >/dev/null 2>&1 && break; sleep 0.1; done
curl -fs "http://localhost:$NM_PORT/healthz" >/dev/null || { tail -20 "$WORK/agora-nm.log" >&2; fail "Agora without email did not start"; }
if env -u DATABASE_URL node "$ROOT/scripts/ui/nomail.mjs" "$CHROME_BIN" "http://localhost:$NM_PORT" "$WORK/agora" "$WORK/env-nm" "$OUT/nomail"; then
    RESULTS+=("without email passed")
else
    tail -20 "$WORK/agora-nm.log" >&2
    RESULTS+=("without email FAILED"); FAILED=1
fi

# ---- iOS Safari in a Tart VM -------------------------------------------------

if (( SAFARI )); then
    say "iOS Safari: Tart VM from $GOLDEN"
    # A SIGKILLed run skips its trap: sweep clones of this script's own
    # run-id shape. Never anything else, and never the golden.
    for old in $(tart list | awk -v p="^$PREFIX-[0-9]{8}-[0-9]{6}-[0-9]+\$" '$2 ~ p {print $2}'); do
        [[ "$old" == "$GOLDEN" ]] && continue
        # The name ends with the pid of the run that made it: a run still
        # alive owns its clone (two runs can overlap), so leave it alone.
        kill -0 "${old##*-}" 2>/dev/null && continue
        say "sweeping stale clone $old"
        tart stop "$old" >/dev/null 2>&1 || true
        tart delete "$old" >/dev/null 2>&1 || true
    done
    mkdir -p "$(dirname "$VM_LOCK")"
    waited=0
    until shlock -p $$ -f "$VM_LOCK" 2>/dev/null; do
        (( waited % 60 == 0 )) && say "waiting for the other Agora UI-test VM (pid $(cat "$VM_LOCK" 2>/dev/null)) to finish"
        sleep 5; waited=$(( waited + 5 ))
    done
    VM_LOCKED=1
    if command -v tart-lease >/dev/null; then
        LEASE_ID=$(tart-lease acquire --label agora --pid $$)
    else
        running=$(tart list | awk '$NF == "running" {print $2}')
        [[ -z "$running" ]] || fail "another VM is running ($running); wait for it"
    fi

    # The export: the test project and the relay, nothing else.
    mkdir -p "$WORK/export"
    cp -R "$ROOT/tests/ios-safari" "$WORK/export/ios-safari"
    rm -rf "$WORK/export/ios-safari/AgoraSafari.xcodeproj"
    ( cd "$WORK/export/ios-safari" && xcodegen generate --quiet )
    cp "$ROOT/scripts/ui/forward.py" "$WORK/export/forward.py"

    tart clone "$GOLDEN" "$CLONE"; VM_UP=1
    tart run "$CLONE" --no-graphics --no-audio --dir=run:"$WORK/export":ro > "$WORK/tart.log" 2>&1 &
    TART_PID=$!
    for _ in $(seq 1 40); do tart exec "$CLONE" true >/dev/null 2>&1 && break; sleep 3; done
    tart exec "$CLONE" true >/dev/null 2>&1 || fail "the VM did not come up"

    # The guest reaches this machine at its default gateway (the bridge).
    BRIDGE=$(tart exec "$CLONE" /sbin/route -n get default | awk '/gateway:/ {print $2}')
    [[ -n "$BRIDGE" ]] || fail "could not find the VM bridge address"
    python3 "$ROOT/scripts/ui/forward.py" "$BRIDGE" "$PORT" 127.0.0.1 > "$WORK/forward.log" 2>&1 &
    FWD_PID=$!
    sleep 0.5

    G=/Users/admin/ui
    tart exec "$CLONE" /bin/zsh -lc "rm -rf $G && mkdir -p $G/shots $G/results && cp -R '/Volumes/My Shared Files/run/.' $G/"
    tart exec "$CLONE" /bin/zsh -lc "nohup python3 $G/forward.py 127.0.0.1 $PORT $BRIDGE > /tmp/forward.log 2>&1 &"
    reached=0
    for _ in $(seq 1 15); do
        if tart exec "$CLONE" curl -fs -m 3 "http://localhost:$PORT/healthz" >/dev/null 2>&1; then reached=1; break; fi
        sleep 1
    done
    if (( ! reached )); then
        echo "host relay ($BRIDGE:$PORT):" >&2; cat "$WORK/forward.log" >&2 || true
        echo "guest relay:" >&2; tart exec "$CLONE" cat /tmp/forward.log >&2 || true
        tart exec "$CLONE" curl -sv -m 3 "http://$BRIDGE:$PORT/healthz" >&2 || true
        fail "the VM cannot reach Agora at http://localhost:$PORT"
    fi

    # An available iPhone of the newest iOS runtime.
    DEV=$(tart exec "$CLONE" /bin/zsh -lc "xcrun simctl list devices available -j" | python3 -c '
import json, sys
d = json.load(sys.stdin)["devices"]
ios = sorted((k for k in d if ".iOS-" in k), key=lambda k: [int(x) for x in k.rsplit(".iOS-", 1)[1].split("-")])
for k in reversed(ios):
    for dev in d[k]:
        if dev["name"].startswith("iPhone") and "Pro Max" not in dev["name"] and "Plus" not in dev["name"]:
            print(dev["udid"], dev["name"], sep="\t"); sys.exit()
')
    [[ -n "$DEV" ]] || fail "no iPhone Simulator in the VM"
    UDID="${DEV%%$'\t'*}"
    say "iPhone Simulator: ${DEV#*$'\t'}"
    tart exec "$CLONE" /bin/zsh -lc "xcrun simctl boot $UDID; xcrun simctl bootstatus $UDID -b" >/dev/null

    said() { curl -fs "http://127.0.0.1:$ES_PORT/earshot/_said" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)))'; }
    SAID=$(said)
    set +e
    tart exec "$CLONE" /bin/zsh -lc "cd $G/ios-safari && \
        TEST_RUNNER_AGORA_URL='$BASE' \
        TEST_RUNNER_AGORA_EMAIL='$(seedv 'd["email"]')' \
        TEST_RUNNER_AGORA_PASSWORD='$(seedv 'd["password"]')' \
        TEST_RUNNER_AGORA_ROOM='$(seedv 'd["rooms"][0]["name"]')' \
        TEST_RUNNER_AGORA_VOICE_ROOM='$(seedv 'd["rooms"][1]["name"]')' \
        TEST_RUNNER_AGORA_SHOTS=$G/shots \
        xcodebuild -project AgoraSafari.xcodeproj -scheme AgoraSafariUITests \
            -retry-tests-on-failure -test-iterations 2 -collect-test-diagnostics never \
            -destination 'platform=iOS Simulator,id=$UDID' \
            -resultBundlePath $G/results/AgoraSafari.xcresult test > $G/results/xcodebuild.log 2>&1"
    safari_rc=$?
    # The message heard in Safari was read by the server's voice (0272).
    if (( safari_rc == 0 && $(said) <= SAID )); then echo "  FAIL Listen in Safari asked for no speech" >&2; safari_rc=1; fi
    set -e
    mkdir -p "$OUT/ios-safari"
    tart exec "$CLONE" /bin/zsh -lc "tar -C $G -cf - shots results" | tar -x -C "$OUT/ios-safari" || true
    grep -E "error:|Test Case .*(passed|failed)|TEST (SUCCEEDED|FAILED)" "$OUT/ios-safari/results/xcodebuild.log" 2>/dev/null | cut -c1-600 || true
    if (( safari_rc == 0 )); then
        RESULTS+=("ios-safari passed")
    else
        RESULTS+=("ios-safari FAILED"); FAILED=1
    fi
fi

# ---- summary ----------------------------------------------------------------

say "UI tests: ${RESULTS[*]}"
say "Screenshots and logs: $OUT"
printf '%s\n' "${RESULTS[@]}" > "$OUT/RESULT"
exit "$FAILED"
