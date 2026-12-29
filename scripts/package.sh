#!/usr/bin/env bash
#
# Build Agora's packages on this computer for the ones that will run it: a
# Mac builds for a Raspberry Pi in seconds, where the Pi takes minutes.
#
#   scripts/package.sh [os/arch ...]
#
# Without arguments: linux/arm64, linux/amd64, darwin/arm64 and darwin/amd64.
# Each package, build/packages/<version>/agora-<os>-<arch>.tar.gz, holds the
# server and its Linux service, kolo for every computer that runs agents with
# their SHA256SUMS, VERSION, and BUILDINFO, which says what it was built from
# and which deploy/deploy.sh reads to go back to it. SHA256SUMS is beside them.
#
# For a release, attach all of these files to the GitHub release: setup.sh
# downloads them. To put unreleased code on another computer, copy the package
# and setup.sh there and run:  bash setup.sh --package agora-linux-arm64.tar.gz
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."
targets=("$@")
((${#targets[@]})) || targets=(linux/arm64 linux/amd64 darwin/arm64 darwin/amd64)
for t in "${targets[@]}"; do
    case "$t" in linux/arm64 | linux/amd64 | darwin/arm64 | darwin/amd64) ;; *) echo "unknown target: $t" >&2; exit 2 ;; esac
done

V=$(git describe --tags --always --dirty)
case "$V" in *-dirty) echo "warning: uncommitted changes; $V can't be built again from git" >&2 ;; esac
out="$PWD/build/packages/$V"
rm -rf "$out"
mkdir -p "$out"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The versions pinned in go.mod, not the checkouts beside this one.
export CGO_ENABLED=0 GOWORK=off
flags="-s -w -X github.com/Kolonnade/Agora/internal/server.Version=$V"
echo "Building Agora $V"
for t in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64; do
    GOOS=${t%/*} GOARCH=${t#*/} go build -trimpath -ldflags "$flags" -o "$work/kolo/kolo-${t%/*}-${t#*/}" ./cmd/kolo
done
sums() { if command -v sha256sum >/dev/null; then sha256sum -- "$@"; else shasum -a 256 -- "$@"; fi; }
(cd "$work/kolo" && sums kolo-* > "$work/sums" && mv "$work/sums" SHA256SUMS)
for t in "${targets[@]}"; do
    name="agora-${t%/*}-${t#*/}" dir="$work/${t%/*}-${t#*/}"
    mkdir "$dir"
    GOOS=${t%/*} GOARCH=${t#*/} go build -trimpath -ldflags "$flags" -o "$dir/agora" ./cmd/agora
    cp -R "$work/kolo" "$dir/kolo"
    cp deploy/agora.service "$dir/"
    printf '%s\n' "$V" > "$dir/VERSION"
    {
        printf 'release   %s\n' "$V"
        printf 'version   %s\n' "$V"
        printf 'built     %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
        printf 'target    %s CGO_ENABLED=0 -trimpath\n' "$t"
        printf 'go        %s\n' "$(go env GOVERSION)"
        printf 'go.work   off\n'
        printf 'agora     %s\n' "$(git rev-parse HEAD)$([ -z "$(git status --porcelain)" ] || echo ' dirty')"
        printf 'go.mod pins:\n'
        awk '$1 ~ /^github.com\/Kolonnade\// {print "  " $1 " " $2}' go.mod
    } > "$dir/BUILDINFO"
    # No macOS metadata, which Linux's tar complains about.
    extra=()
    ! tar --version | grep bsdtar >/dev/null || extra=(--no-xattrs --no-mac-metadata)
    COPYFILE_DISABLE=1 tar ${extra[@]+"${extra[@]}"} -czf "$out/$name.tar.gz" -C "$dir" VERSION BUILDINFO agora agora.service kolo
done
cd "$out"
sums *.tar.gz > SHA256SUMS
ls -lh "$out" | awk 'NR > 1 {print "  " $5 "  " $9}'
echo "$out"
