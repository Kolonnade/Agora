#!/usr/bin/env bash
# One kolo runner for the five experiment agents, with the runner key setup.py
# saved in state.json. KOLO_BIN picks the kolo build for the round; KOLO_EXTRA
# adds flags, e.g. KOLO_EXTRA="--tool-profile full" for baseline and after 1,
# "--tool-profile auto" for after 2 (kolo builds older than #0117 have no flag).
. "$(dirname "$0")/env.sh"
cd "$EXP" || exit 1
export AGORA_URL=http://localhost:8117
AGORA_KEY=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["runner_key"])' "$EXP/state.json")
export AGORA_KEY
exec "${KOLO_BIN:-./kolo}" --profile exp0117 runner ${KOLO_EXTRA} --name exp-runner --concurrency 5 \
  --dir "$EXP/runner-data" --workspace "$EXP/ws" 2>&1 | tee -a "$EXP/runner.log"
