#!/usr/bin/env bash
# Runs every named plugin and its Go tests, and fails after the last one if any failed.
# macOS and Windows use it; Linux runs test-plugin.sh in one job per plugin.
# Usage: scripts/ci/test-plugins.sh '["package-manager-brew","package-manager-mas"]'
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
# jq ends lines with CRLF on Windows.
plugins=$(jq -er '.[]' <<<"${1:-}" | tr -d '\r') || {
  echo "usage: test-plugins.sh <JSON array of plugin directory names>" >&2
  exit 2
}

failed=()
for plugin in $plugins; do
  echo "::group::$plugin"
  # A hung spec, such as one waiting on a password prompt, must not use up the job.
  (cd "packages/$plugin" && go run . --plugin-info >/dev/null && go test -timeout 5m ./...) || failed+=("$plugin")
  echo "::endgroup::"
done

if [ "${#failed[@]}" -gt 0 ]; then
  echo "::error title=Plugin tests failed on ${RUNNER_OS:-this host}::${failed[*]}"
  exit 1
fi
