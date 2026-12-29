#!/bin/sh
# Refreshes the repositories and installs the given packages in an openSUSE image.
# cdn.opensuse.org caches its redirect to a mirror for hours, so retrying the same
# URL returns to the same bad mirror. After a failure, use the content server,
# which serves the files itself. ZYPPER_ROOT is a path prefix for the tests.
set -eu

root=${ZYPPER_ROOT:-}
attempt=1
while :; do
	if zypper --non-interactive refresh &&
		zypper --non-interactive install --no-recommends "$@"; then
		exit 0
	fi
	if [ "$attempt" -ge 4 ]; then
		exit 1
	fi

	# Leap regenerates its repos on service refresh. Edit the source index,
	# leaving its repoindex.xml symlink intact. Tumbleweed has no service.
	for file in "$root"/etc/zypp/repos.d/*.repo \
		"$root/usr/share/zypp/local/service/openSUSE/repo/opensuse-leap-repoindex.xml"; do
		[ -f "$file" ] || continue
		# An attached suffix is the only -i form that GNU and BSD sed share.
		sed -i.bak -E 's#://(download|cdn)\.opensuse\.org([/"])#://downloadcontent.opensuse.org\2#g' "$file"
		rm "$file.bak"
	done
	echo "Zypper attempt $attempt failed, retrying with downloadcontent.opensuse.org" >&2
	sleep "$((attempt * 15))"
	attempt=$((attempt + 1))
done
