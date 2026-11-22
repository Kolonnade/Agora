#!/bin/sh
# The pipeline's build check (0018): vet and the full test suite.
#
# kolo runs this from an approved copy, inside the outer sandbox, with the
# repository at $AGORA_REPO. The sandbox allows network only to localhost,
# so the tests reach Postgres over TCP, not the /tmp socket, and Go modules
# come from the local module cache (GOPROXY=off): a change that needs a new
# module fails here until the owner downloads it.
set -eu
cd "${AGORA_REPO:-$(dirname "$0")/..}"
export GOWORK=off GOPROXY=off GOFLAGS=-mod=readonly
export AGORA_TEST_DATABASE_URL="${AGORA_TEST_DATABASE_URL:-postgres://localhost:5432/agora_test?sslmode=disable}"
export GOFLAGS="$GOFLAGS -buildvcs=false"
go vet ./...
if [ "${AGORA_PIPELINE:-}" = 1 ]; then
	# Inside kolo's sandbox, the kolo client, channel and runner tests can't
	# run: macOS's sandbox refuses sendfile on loopback sockets and nested
	# sandbox-exec, which those tests use. Everything else runs; run the
	# kolo packages outside the sandbox (go test ./cmd/kolo ./internal/kolo/...)
	# before approving a change to them.
	pkgs=$(go list ./... | grep -v -e '/cmd/kolo$' -e '/internal/kolo/channel$' -e '/internal/kolo/client$' -e '/internal/kolo/runner$')
	echo "verify: skipping cmd/kolo, internal/kolo/{channel,client,runner} inside the sandbox"
	go test -count=1 $pkgs
else
	go test -count=1 ./...
fi
