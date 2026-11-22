#!/usr/bin/env bash
#
# Build an Agora release on the Mac, for photon.
#
# photon has no Go toolchain (AWS repo: ShortLinks.md, Migration.md), so every
# binary is cross-compiled here and copied over by deploy/deploy.sh. photon is
# a t4g.small (Graviton), so the server is linux/arm64.
#
# The module builds in workspace mode: ../go.work points Portiko and Poikile at
# the sibling checkouts (both on `main`, which now includes the former
# `password-credential` and `files-and-delete-bucket` branches), not at the
# versions pinned in go.mod. So a release is only reproducible if we record
# which commits those checkouts were at. BUILDINFO in the release does that,
# and this script prints it.
#
# Output, under build/ (git-ignored):
#
#   build/releases/<release>/
#     agora                              linux/<arch> server
#     agora-<release>-linux-<arch>.tar.gz   agora + BUILDINFO + kolo/, what deploy.sh uploads
#     portiko/portiko                    linux/<arch> standalone Portiko, only with --portiko
#     kolo/kolo-<os>-<arch>              CLI for darwin/{amd64,arm64}, linux/{amd64,arm64}
#     kolo/SHA256SUMS                    their sums
#
# The kolo builds ride in the tarball, so on photon they land in
# /opt/agora/releases/<release>/kolo/ and /opt/agora/current/kolo/ always
# matches the running server. DOWNLOADS_DIR=/opt/agora/current/kolo serves them
# at https://agora.sstools.co/downloads/kolo-<os>-<arch> for people setting up
# a runner ("Run your agents" in Agora, docs/remote-agents.md).
#     BUILDINFO                          version, commits, toolchain
#     SHA256SUMS
#   build/releases/latest -> <release>
#
# <release> is <UTC yyyymmdd-HHMM>-<agora short sha>, the same shape as the
# accounts releases on photon (/opt/accounts/releases/20260915-0118-...).
#
# Usage:
#   deploy/build-release.sh [--no-kolo] [--portiko] [--test]
#
# --test runs go test and the UI tests (scripts/ui-test.sh: Chromium desktop
# and phone, and iOS Safari in a Tart VM; docs/ui-testing.md) and records
# the result in BUILDINFO. deploy/deploy.sh refuses a release whose UI tests
# did not pass, so a deployable release needs --test.
#
# Agora runs its identity provider in-process (PORTIKO_EMBEDDED=1), so the
# standalone portiko binary is built only on request, for an external issuer.
#
# Environment:
#   GOARCH_HOST   architecture of photon. Default arm64.
#
# It only reads git (describe, rev-parse, status) and sets GIT_OPTIONAL_LOCKS=0
# so that `status` never rewrites .git/index under someone else's feet.

set -euo pipefail

die() { printf 'error: %s\n' "$*" >&2; exit 1; }
say() { printf '\n==> %s\n' "$*"; }

BUILD_KOLO=1
BUILD_PORTIKO=0
RUN_TESTS=0
for arg in "$@"; do
    case "$arg" in
        --no-kolo)    BUILD_KOLO=0 ;;
        --portiko)    BUILD_PORTIKO=1 ;;
        --no-portiko) BUILD_PORTIKO=0 ;;
        --test)       RUN_TESTS=1 ;;
        -h|--help)    sed -n '2,36p' "$0"; exit 0 ;;
        *)            die "unknown option: $arg" ;;
    esac
done

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
WORKSPACE="$(cd "$ROOT/.." && pwd)"
GOARCH_HOST="${GOARCH_HOST:-arm64}"
export GIT_OPTIONAL_LOCKS=0
export CGO_ENABLED=0

command -v go >/dev/null || die "go is not installed"
[[ -f "$ROOT/go.mod" ]] || die "run from the Agora checkout"

# Workspace mode is required: go.mod's pinned Portiko predates the password
# credential, and its pinned Poikile has no DeleteBucket.
GOWORK_FILE="$(go env GOWORK)"
[[ -n "$GOWORK_FILE" && "$GOWORK_FILE" != "off" ]] \
    || die "no go.work found (expected $WORKSPACE/go.work); Agora needs the workspace"
for m in Portiko Poikile; do
    [[ -d "$WORKSPACE/$m" ]] || die "workspace module missing: $WORKSPACE/$m"
done

# describe a checkout: "<short sha> <branch>[ dirty]"
gitinfo() {
    local dir="$1" sha branch dirty=""
    sha="$(git -C "$dir" rev-parse --short=12 HEAD 2>/dev/null || echo unknown)"
    branch="$(git -C "$dir" rev-parse --abbrev-ref HEAD 2>/dev/null || echo unknown)"
    if [[ -n "$(git -C "$dir" status --porcelain --untracked-files=no 2>/dev/null)" ]]; then
        dirty=" dirty"
    fi
    printf '%s %s%s' "$sha" "$branch" "$dirty"
}

VERSION="$(git describe --tags --always --dirty 2>/dev/null || echo dev)"
AGORA_SHA="$(git rev-parse --short=8 HEAD 2>/dev/null || echo nogit)"
RELEASE="$(date -u +%Y%m%d-%H%M)-${AGORA_SHA}"
OUT="$ROOT/build/releases/$RELEASE"
[[ -e "$OUT" ]] && die "$OUT already exists; wait a minute or remove it"
mkdir -p "$OUT"

LDFLAGS="-X github.com/Kolonnade/Agora/internal/server.Version=${VERSION}"

say "Agora ${VERSION} -> build/releases/${RELEASE}"
printf '    go         %s\n' "$(go version)"
printf '    go.work    %s\n' "$GOWORK_FILE"
printf '    Agora      %s\n' "$(gitinfo "$ROOT")"
printf '    Portiko    %s\n' "$(gitinfo "$WORKSPACE/Portiko")"
printf '    Poikile    %s\n' "$(gitinfo "$WORKSPACE/Poikile")"

for d in "$ROOT" "$WORKSPACE/Portiko" "$WORKSPACE/Poikile"; do
    if [[ "$(gitinfo "$d")" == *dirty ]]; then
        printf '    WARNING: %s has uncommitted changes; this build cannot be reproduced from git\n' "$d"
    fi
done

UI_TESTS="not run (build without --test)"
if (( RUN_TESTS )); then
    say "go test ./..."
    CGO_ENABLED=1 go test ./...
    say "UI tests (scripts/ui-test.sh)"
    if "$ROOT/scripts/ui-test.sh"; then
        UI_TESTS="passed chromium-desktop chromium-phone ios-safari"
    else
        rm -rf "$OUT"
        die "UI tests failed; nothing was built (screenshots in build/ui-tests/)"
    fi
fi

say "agora linux/${GOARCH_HOST}"
GOOS=linux GOARCH="$GOARCH_HOST" go build -trimpath -ldflags "$LDFLAGS" -o "$OUT/agora" ./cmd/agora

if (( BUILD_PORTIKO )); then
    # Built from the workspace's Portiko checkout, so it is the same Portiko
    # Agora's rp library was compiled against.
    say "portiko linux/${GOARCH_HOST} (from $(gitinfo "$WORKSPACE/Portiko"))"
    mkdir -p "$OUT/portiko"
    GOOS=linux GOARCH="$GOARCH_HOST" go build -trimpath -o "$OUT/portiko/portiko" \
        github.com/Kolonnade/Portiko/cmd/portiko
fi

if (( BUILD_KOLO )); then
    mkdir -p "$OUT/kolo"
    for target in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64; do
        os="${target%/*}" arch="${target#*/}"
        say "kolo ${os}/${arch}"
        GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "$LDFLAGS" \
            -o "$OUT/kolo/kolo-${os}-${arch}" ./cmd/kolo
    done
    (cd "$OUT/kolo" && shasum -a 256 kolo-* > SHA256SUMS)
fi

# What went into this build. deploy.sh copies it next to the binary on photon.
{
    printf 'release   %s\n' "$RELEASE"
    printf 'version   %s\n' "$VERSION"
    printf 'built     %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    printf 'target    linux/%s CGO_ENABLED=0 -trimpath\n' "$GOARCH_HOST"
    printf 'go        %s\n' "$(go version | awk '{print $3}')"
    printf 'go.work   %s\n' "$GOWORK_FILE"
    printf 'agora     %s\n' "$(gitinfo "$ROOT")"
    printf 'portiko   %s\n' "$(gitinfo "$WORKSPACE/Portiko")"
    printf 'poikile   %s\n' "$(gitinfo "$WORKSPACE/Poikile")"
    printf 'ui-tests  %s\n' "$UI_TESTS"
    printf 'go.mod pins (unused in workspace mode):\n'
    awk '/github.com\/Kolonnade\/(Portiko|Poikile) /{print "  " $1 " " $2}' go.mod
} > "$OUT/BUILDINFO"

TAR_FILES=(agora BUILDINFO)
(( BUILD_KOLO )) && TAR_FILES+=(kolo)
tar -C "$OUT" -czf "$OUT/agora-${RELEASE}-linux-${GOARCH_HOST}.tar.gz" "${TAR_FILES[@]}"

(
    cd "$OUT"
    find . -type f | sed 's|^\./||' | sort | xargs shasum -a 256 > ../.SHA256SUMS.tmp
    mv ../.SHA256SUMS.tmp SHA256SUMS
)
ln -sfn "$RELEASE" "$ROOT/build/releases/latest"

say "Checks"
file "$OUT/agora" | sed "s|$OUT/||"
grep -aq "$VERSION" "$OUT/agora" || die "version string ${VERSION} not found in the binary"
printf '    version string present: %s\n' "$VERSION"
if [[ "$(uname -s)" == Darwin && -x "$OUT/kolo/kolo-darwin-$(uname -m | sed 's/x86_64/amd64/')" ]]; then
    printf '    kolo runs: '
    "$OUT/kolo/kolo-darwin-$(uname -m | sed 's/x86_64/amd64/')" 2>&1 | head -1 || true
fi

say "Done"
cat "$OUT/BUILDINFO"
printf '\nRelease:  %s\n' "$OUT"
printf 'Deploy:   deploy/deploy.sh %s     (add --dry-run first)\n' "$RELEASE"
