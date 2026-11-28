#!/usr/bin/env bash
# mlx-lm's OpenAI-compatible server on :8181 for the Ornith models. It loads the
# model each request names (mlx/ornith-1.5-9b or mlx/ornith-1.5-35b-a3b in
# OpenCode), so one server serves both; --model is only the one loaded first.
. "$(dirname "$0")/env.sh"
cd "$MLX_MODELS" || exit 1
exec mlx_lm.server --host 127.0.0.1 --port 8181 --model "${MLX_MODEL:-ornith-1.5-9b}" 2>&1 | tee "$EXP/mlx.log"
