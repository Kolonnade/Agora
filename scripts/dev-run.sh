#!/usr/bin/env bash
# Builds and runs Agora with .env.dev.
set -euo pipefail
cd "$(dirname "$0")/.."
[ -f .env.dev ] || scripts/dev-env.sh
set -a; . ./.env.dev; set +a
go build -o build/agora ./cmd/agora
exec build/agora serve
