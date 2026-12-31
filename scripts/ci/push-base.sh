#!/usr/bin/env bash
# Print the commit SHA a push should be compared against.
# Uses the event's before SHA when available locally or fetchable from origin;
# otherwise creates a local empty-tree commit so every tracked file counts as changed.
#
# Usage: push-base.sh <before-sha>
set -euo pipefail

if [[ "$#" -ne 1 ]]; then
	echo "usage: push-base.sh <before-sha>" >&2
	exit 2
fi

before="$1"

if [[ -n "$before" ]] && git cat-file -e "${before}^{commit}" 2>/dev/null; then
	printf '%s\n' "$before"
	exit 0
fi

# Skip fetch for an empty or all-zeros SHA (new branch or initial push).
if [[ -n "$before" ]] && [[ -n "${before//0/}" ]]; then
	git fetch --no-tags origin "$before" >/dev/null 2>&1 || true
	if git cat-file -e "${before}^{commit}" 2>/dev/null; then
		printf '%s\n' "$before"
		exit 0
	fi
fi

echo "push-base: commit '${before}' is unavailable; using an empty tree so every file counts as changed" >&2
empty_tree=$(git mktree </dev/null)
GIT_AUTHOR_NAME="DevEx CI" \
GIT_AUTHOR_EMAIL="ci@devex.sh" \
GIT_COMMITTER_NAME="DevEx CI" \
GIT_COMMITTER_EMAIL="ci@devex.sh" \
git commit-tree "$empty_tree" -m "empty comparison base"
