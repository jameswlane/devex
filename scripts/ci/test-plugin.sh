#!/usr/bin/env bash
# Runs CI checks for one plugin module: dependency sync, lint, build, an info
# probe, and every Go test package (nested packages included).
# Usage: scripts/ci/test-plugin.sh <plugin-directory-name>
# DEVEX_CI_ROOT overrides the repository root; the tests use it for fixtures.
set -euo pipefail

plugin=${1:-}
case "$plugin" in
  "" | . | .. | */*)
    echo "usage: test-plugin.sh <plugin-directory-name>" >&2
    exit 2
    ;;
esac
root=${DEVEX_CI_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}
cd "$root/packages/$plugin"

fail() {
  echo "::endgroup::"
  echo "::error title=$1::packages/$plugin: $2"
  exit 1
}

# Module downloads can fail on a dropped proxy connection, so try three times.
retry() {
  local attempt
  for attempt in 1 2 3; do
    "$@" && return 0
    if [ "$attempt" -lt 3 ]; then
      echo "'$*' failed (attempt $attempt of 3); retrying in $((attempt * 5))s"
      sleep "$((attempt * 5))"
    fi
  done
  return 1
}

echo "::group::Updating dependencies for $plugin"
if [ -f go.mod ]; then
  retry go mod tidy
  retry go mod download
fi
echo "::endgroup::"

echo "::group::Linting $plugin"
if [ -f go.mod ]; then
  golangci-lint run || fail "golangci-lint failed" "run 'golangci-lint run' in that directory"
fi
echo "::endgroup::"

echo "::group::Building $plugin"
if [ -f main.go ]; then
  go build -v -o "devex-plugin-$plugin" . || fail "go build failed" "run 'go build .' in that directory"
  echo "::endgroup::"

  echo "::group::Testing plugin functionality"
  "./devex-plugin-$plugin" --plugin-info || fail "plugin info failed" "run 'go run . --plugin-info' in that directory"
  echo "::endgroup::"
elif [ -f package.json ]; then
  echo "Node.js plugin detected"
  if command -v npm >/dev/null 2>&1; then
    npm install || fail "npm install failed" "run 'npm install' in that directory"
    npm test || fail "npm test failed" "run 'npm test' in that directory"
  fi
  echo "::endgroup::"
else
  echo "::endgroup::"
fi

# Run every package's tests; a module whose tests live only in nested packages
# must not be skipped.
echo "::group::Running tests"
if [ -f go.mod ]; then
  go test -v ./... || fail "go test failed" "run 'go test -v ./...' in that directory; failing specs are listed under [FAIL] above"
else
  echo "No Go module for $plugin"
fi
echo "::endgroup::"

# Specs behind the integration build tag: compile them for every plugin, so
# they can't rot unnoticed (#783), and run the suites that have an image below.
# They install packages, so they run as root in a throwaway container.
if [ -f go.mod ] && grep -rlq --include='*_test.go' '^//go:build integration' .; then
  echo "::group::Building integration-tagged specs"
  out=$(mktemp -d)
  trap 'rm -rf "$out"' EXIT
  # Without cgo the binaries don't depend on the image's C library.
  CGO_ENABLED=0 go test -c -tags integration -o "$out/" ./... \
    || fail "integration specs do not compile" "run 'go test -c -tags integration -o /tmp/ ./...' in that directory"
  echo "::endgroup::"

  case "$plugin" in
    # The Docker suite checks validation with Docker missing.
    package-manager-apt | package-manager-docker | package-manager-flatpak) image=debian:13 ;;
    package-manager-pip) image=python:3.15-slim ;;
    *) image="" ;;
  esac
  if [ -n "$image" ]; then
    echo "::group::Running integration specs in $image"
    # The unit specs in the same binary already ran above.
    docker run --rm --init -e DEVEX_E2E_SANDBOX=1 \
      -v "$out:/suite:ro" -v "$PWD:/plugin:ro" -w /plugin "$image" \
      "/suite/$plugin.test" -ginkgo.v -ginkgo.label-filter=integration -ginkgo.fail-on-empty \
      || fail "integration specs failed" "failing specs are listed under [FAIL] above"
    echo "::endgroup::"
  fi
fi
