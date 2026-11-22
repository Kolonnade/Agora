#!/usr/bin/env bash
# A deploy in miniature, for the UI tests (0080): stop the running test
# Agora and start the next build on the same port, database and settings,
# as deploy.sh's restart does. scripts/ui-test.sh builds both binaries and
# hands this to the Chromium suite as AGORA_REDEPLOY.
#
#   scripts/ui/redeploy.sh <work dir> <base URL>
set -euo pipefail
W="$1" BASE="$2"
kill "$(cat "$W/agora.pid")" 2>/dev/null || true
for _ in $(seq 1 100); do curl -fs "$BASE/healthz" >/dev/null 2>&1 || break; sleep 0.1; done
( set -a; . "$W/env"; set +a; exec "$W/agora-next" serve ) >> "$W/agora.log" 2>&1 &
echo $! > "$W/agora.pid"
for _ in $(seq 1 100); do
    curl -fs "$BASE/healthz" 2>/dev/null | grep -q -- '-next$' && exit 0
    sleep 0.1
done
echo "redeploy: the next build did not come up" >&2
exit 1
