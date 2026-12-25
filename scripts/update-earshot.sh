#!/bin/sh
# Copies Earshot's end-of-turn modules at a tag or commit into web/static/earshot (0271).
# Usage: scripts/update-earshot.sh <Earshot checkout> <tag or commit>
set -eu
[ $# = 2 ] || { sed -n 2,3p "$0" >&2; exit 2; }
to="$(cd "$(dirname "$0")/.." && pwd)/web/static/earshot"
commit=$(git -C "$1" rev-parse --verify "$2^{commit}")
for f in segmenter.mjs queue.mjs controller.mjs capture.mjs capture-worklet.js wav.mjs; do
    git -C "$1" show "$commit:internal/earshot/ui/$f" > "$to/$f"
done
git -C "$1" show "$commit:LICENSE" > "$to/LICENSE"
echo "Copied $commit. Put $2 and the commit in $to/README.md."
