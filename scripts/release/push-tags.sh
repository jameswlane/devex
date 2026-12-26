#!/usr/bin/env bash
# Push release tags one at a time, retrying failed pushes in rounds so a
# transient GitHub rejection does not block later tags.
#
# One push per tag: GitHub creates no push events (so goreleaser.yml
# never starts) for tags pushed more than three at a time.
#
# Usage: push-tags.sh <tag>...
set -euo pipefail

# Seconds to wait before each retry round; tests set it to zeros.
read -ra delays <<< "${PUSH_TAGS_RETRY_DELAYS:-10 30 60}"
max_attempts=$((${#delays[@]} + 1))

pending=("$@")

for ((attempt = 1; attempt <= max_attempts; attempt++)); do
	failed=()
	for tag in "${pending[@]}"; do
		if ! git push origin "refs/tags/$tag"; then
			failed+=("$tag")
		fi
	done

	if [ "${#failed[@]}" -eq 0 ]; then
		exit 0
	fi

	pending=("${failed[@]}")
	if [ "$attempt" -lt "$max_attempts" ]; then
		delay="${delays[$((attempt - 1))]}"
		echo "Retrying ${#pending[@]} tag(s) in ${delay}s (attempt $((attempt + 1))/$max_attempts): ${pending[*]}" >&2
		sleep "$delay"
	fi
done

echo "::error::Could not push ${#pending[@]} tag(s) after ${max_attempts} attempts: ${pending[*]}. Re-run this workflow to push them."
exit 1
