#!/usr/bin/env bash
# Runs the Go tests of every named plugin, and fails after the last one if any failed.
# Usage: scripts/ci/test-plugins-macos.sh '["package-manager-brew","package-manager-mas"]'
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
plugins=$(jq -er '.[]' <<<"${1:-}") || {
  echo "usage: test-plugins-macos.sh <JSON array of plugin directory names>" >&2
  exit 2
}

failed=()
for plugin in $plugins; do
  echo "::group::$plugin"
  # A hung spec, such as one waiting on a password prompt, must not use up the job.
  (cd "packages/$plugin" && go test -timeout 5m ./...) || failed+=("$plugin")
  echo "::endgroup::"
done

if [ "${#failed[@]}" -gt 0 ]; then
  echo "::error title=Plugin tests failed on macOS::${failed[*]}"
  exit 1
fi
