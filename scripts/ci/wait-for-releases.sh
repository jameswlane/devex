#!/usr/bin/env bash
# Wait until release workflows for GITHUB_SHA finish and stay idle for a quiet
# period so tag-triggered runs have time to appear before CLI E2E starts.
#
# Environment:
#   GITHUB_REPOSITORY     owner/repo
#   GITHUB_SHA            commit SHA to watch
#   WAIT_TIMEOUT_SECONDS  overall deadline in seconds (default: 3600)
#   WAIT_QUIET_SECONDS    idle period required before exiting 0 (default: 60)
#   WAIT_POLL_INTERVAL    seconds between polls (default: 15)
set -euo pipefail

: "${GITHUB_REPOSITORY:?GITHUB_REPOSITORY is required}"
: "${GITHUB_SHA:?GITHUB_SHA is required}"

timeout_seconds="${WAIT_TIMEOUT_SECONDS:-3600}"
quiet_seconds="${WAIT_QUIET_SECONDS:-60}"
poll_interval="${WAIT_POLL_INTERVAL:-15}"

deadline=$((SECONDS + timeout_seconds))
quiet_since=$SECONDS

parse_active() {
	node -e '
		const fs = require("node:fs");
		const watched = new Set(["goreleaser", "release components", "Sync Registry Database"]);
		const runs = JSON.parse(fs.readFileSync(0, "utf8"));
		if (!Array.isArray(runs)) {
			console.error("expected a JSON array of runs");
			process.exit(1);
		}
		for (const run of runs) {
			if (!run || typeof run !== "object") {
				console.error("expected run object");
				process.exit(1);
			}
			if (watched.has(run.name) && run.status !== "completed") {
				console.log(run.name + ": " + run.status);
			}
		}
	'
}

while (( SECONDS < deadline )); do
	if ! runs=$(gh run list --repo "$GITHUB_REPOSITORY" --commit "$GITHUB_SHA" \
		--limit 1000 --json status,name 2>&1); then
		echo "gh run list failed for $GITHUB_SHA: $runs" >&2
		quiet_since=$SECONDS
	elif ! active=$(parse_active <<< "$runs" 2>&1); then
		echo "Could not parse gh run list output for $GITHUB_SHA: $active" >&2
		quiet_since=$SECONDS
	elif [[ -n "$active" ]]; then
		echo "Waiting for releases of $GITHUB_SHA:"
		echo "$active"
		quiet_since=$SECONDS
	elif (( SECONDS - quiet_since >= quiet_seconds )); then
		# Allow tag-triggered workflows time to appear after the tagging run.
		echo "Release workflows for $GITHUB_SHA have been idle for ${quiet_seconds} seconds."
		exit 0
	fi
	sleep "$poll_interval"
done

echo "::error::Timed out waiting for release workflows for $GITHUB_SHA"
exit 1
