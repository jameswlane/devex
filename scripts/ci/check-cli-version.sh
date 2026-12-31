#!/usr/bin/env bash
# Check the version printed by `devex --version` against an expected release tag.
#
# Usage: check-cli-version.sh <exact|at-least> <expected-tag> <version-output>
set -euo pipefail

if [[ "$#" -ne 3 ]]; then
	echo "usage: check-cli-version.sh <exact|at-least> <expected-tag> <version-output>" >&2
	exit 2
fi

mode="$1"
expected_tag="$2"
output="$3"

case "$mode" in
	exact) label="$expected_tag" ;;
	at-least) label="at least $expected_tag" ;;
	*)
		echo "usage: check-cli-version.sh <exact|at-least> <expected-tag> <version-output>" >&2
		exit 2
		;;
esac

expected="${expected_tag#v}"
expected_re='^([0-9]+)\.([0-9]+)\.([0-9]+)$'
if [[ ! "$expected" =~ $expected_re ]]; then
	echo "invalid expected version: $expected_tag" >&2
	exit 2
fi
exp_major="${BASH_REMATCH[1]}"
exp_minor="${BASH_REMATCH[2]}"
exp_patch="${BASH_REMATCH[3]}"

# A suffix such as -rc.1 is not the release, so nothing may follow the number.
version_re='(^|[[:space:]])v?([0-9]+)\.([0-9]+)\.([0-9]+)([[:space:]]|$)'
if [[ ! "$output" =~ $version_re ]]; then
	echo "::error::Expected ${label}, got: ${output}"
	exit 1
fi
act_major="${BASH_REMATCH[2]}"
act_minor="${BASH_REMATCH[3]}"
act_patch="${BASH_REMATCH[4]}"

if [[ "$mode" = "exact" ]]; then
	if (( 10#$act_major == 10#$exp_major && 10#$act_minor == 10#$exp_minor && 10#$act_patch == 10#$exp_patch )); then
		exit 0
	fi
else
	if (( 10#$act_major > 10#$exp_major )) \
		|| (( 10#$act_major == 10#$exp_major && 10#$act_minor > 10#$exp_minor )) \
		|| (( 10#$act_major == 10#$exp_major && 10#$act_minor == 10#$exp_minor && 10#$act_patch >= 10#$exp_patch )); then
		exit 0
	fi
fi

echo "::error::Expected ${label}, got: ${output}"
exit 1
