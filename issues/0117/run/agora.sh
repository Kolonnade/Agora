#!/usr/bin/env bash
# Agora on :8117 against the scratch database agora_0117.
. "$(dirname "$0")/env.sh"
cd "$EXP" || exit 1
set -a; . ./agora.env; set +a
./agora migrate && exec ./agora serve 2>&1 | tee "$EXP/agora.log"
