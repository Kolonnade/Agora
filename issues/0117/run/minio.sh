#!/usr/bin/env bash
# MinIO for Agora's file storage, the same instance scripts/dev-env.sh uses.
. "$(dirname "$0")/env.sh"
set -a; . ~/.local/share/agora-dev/minio.env; set +a
exec minio server ~/.local/share/agora-dev/minio --address 127.0.0.1:9000 --console-address 127.0.0.1:9001 2>&1 | tee "$EXP/minio.log"
