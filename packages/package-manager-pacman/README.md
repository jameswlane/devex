# DevEx Pacman Package Manager Plugin

Native package management for Arch Linux and Pacman-based distributions. Run
the commands below through `devex plugin run package-manager-pacman <command>`
or protocol v2 `--request` / `--response` transport.

| Plugin command | Native argv | Privilege |
| --- | --- | --- |
| `install <pkgs...>` | `pacman -S --needed --noconfirm <pkgs...>` | System |
| `uninstall <pkgs...>` | `pacman -R --noconfirm <pkgs...>` | System |
| `update` | `pacman -Syu --noconfirm` (`pacman -Su --noconfirm` with `--offline`) | System |
| `search <term...>` | `pacman -Ss '<joined term>'` | Invoking user |
| `list` | `pacman -Q` | Invoking user |
| `is-installed <pkgs...>` | `pacman -Qq` | Invoking user |

Install, uninstall, and update always use noninteractive confirmation. `--needed`
avoids reinstalling an already current package. The SDK obtains scoped system
authorization for mutations; search, list, and installation queries run as the
invoking regular user, including when dispatched through sudo with `SUDO_USER`.
A root-only invocation without an invoking regular user cannot run user-scope
queries. Package arguments must be nonempty and cannot begin with `-`.

## Rolling-release updates

**`update` refreshes repository databases and upgrades the entire system.** With
`--offline`, `update` and `upgrade` run `pacman -Su --noconfirm` without
refreshing databases. It is
not a metadata-only refresh: Arch does not support partial upgrades. The plugin
never performs a standalone `pacman -Sy`, nor does install refresh databases.
Run `update` before installing packages when the local databases are stale. Review
Arch release announcements and required manual interventions before updating;
unattended confirmation does not handle every rolling-release migration.

## Removal and queries

`uninstall` removes only explicitly requested packages, retains their dependencies,
and lets Pacman refuse removal when other installed packages depend on them. It
does not implicitly enable recursive removal (`-Rs`) or cascade (`-Rc`). DevEx's
`uninstall --cascade` requires selecting dependents explicitly; `--remove-orphans`
requests a separate `autoremove` operation.

Search joins multiple CLI words with spaces into one Pacman search regex; e.g.
`search web server` runs `pacman -Ss 'web server'`. It does not run separate
searches. Search expressions cannot begin with `-`.

List forwards Pacman's stdout unchanged (`name version` lines for `-Q`); the
plugin adds no heading or JSON schema. `is-installed` lists the local package
names with `pacman -Qq` and returns per-item `installed` or `not_installed`
results with exit status 0. Any failure of the listing itself, such as an unreadable local database,
is a failed query that keeps Pacman's native status and stderr tail, so it is
never mistaken for absence. Listing names avoids `pacman -Q <name>`, which exits
1 both for a missing package and for some database errors and prints translated
messages. For a request such as `git>=2.40` or `extra/git`, `pacman -T` then
compares the version, ignoring the repository. `uninstall` checks the request
the same way and removes the package by name, because `pacman -R` takes neither.

Native errors remain wrapped errors with their original exit status, and include
the last 4 KiB of stderr. Output also streams to the terminal. `ExecuteRequest`
supports cancellation; a cancelled context prevents subsequent operations.

## Verification

```sh
cd packages/package-manager-pacman
mise exec -- go test ./...
mise exec -- golangci-lint run ./...
mise exec -- task --force lint test build
```

Ginkgo contracts use `sdktest.Recorder` with fake executables and an isolated HOME;
they never invoke system Pacman or sudo.

## Manual Arch sandbox round trip

The CLI e2e harness covers the full DevEx lifecycle on Arch
(`DEVEX_E2E_DESTRUCTIVE=1 task e2e:docker DISTRO=arch` in `apps/cli`; see
`apps/cli/TESTING.md`). To exercise only this plugin, use this manual procedure from the repository root on a Linux Docker host (the
container and its package database are disposable; no host HOME is mounted):

```sh
smoke_dir=$(mktemp -d)
# Match GOARCH to the Docker host if cross-compiling.
(cd packages/package-manager-pacman && \
  mise exec -- env CGO_ENABLED=0 GOOS=linux go build -o "$smoke_dir/pacman-plugin" .)
docker run --rm -i \
  -v "$smoke_dir/pacman-plugin:/usr/local/bin/pacman-plugin:ro" \
  archlinux:latest bash -se <<'ARCH'
# Bootstrap a regular caller and scoped sudo in the disposable container.
pacman -Syu --noconfirm --needed sudo
useradd -m smoke
printf 'smoke ALL=(ALL) NOPASSWD: ALL\n' > /etc/sudoers.d/smoke
chmod 440 /etc/sudoers.d/smoke
plugin() {
  local d
  d=$(runuser -u smoke -- mktemp -d)
  printf '%s' "$1" | runuser -u smoke -- tee "$d/request.json" >/dev/null
  runuser -u smoke -- touch "$d/events.ndjson"
  runuser -u smoke -- /usr/local/bin/pacman-plugin --request "$d/request.json" --response "$d/events.ndjson"
  local rc=$?
  cat "$d/events.ndjson"
  rm -rf "$d"
  return "$rc"
}
plugin '{"api_version":2,"command":"update"}'
plugin '{"api_version":2,"command":"search","items":[{"id":"^tree$","packages":["^tree$"]}]}'
plugin '{"api_version":2,"command":"install","items":[{"id":"tree","packages":["tree"]}]}'
plugin '{"api_version":2,"command":"install","items":[{"id":"tree","packages":["tree"]}]}'  # --needed makes a repeat install safe
plugin '{"api_version":2,"command":"is-installed","items":[{"id":"tree","packages":["tree"]},{"id":"bash","packages":["bash"]}]}'
plugin '{"api_version":2,"command":"list"}'
plugin '{"api_version":2,"command":"uninstall","items":[{"id":"tree","packages":["tree"]}]}'
plugin '{"api_version":2,"command":"is-installed","items":[{"id":"tree","packages":["tree"]}]}' | grep -q '"status":"not_installed"'
# Confirm native failures propagate (database is deliberately locked).
touch /var/lib/pacman/db.lck
status=0
plugin '{"api_version":2,"command":"update"}' || status=$?
rm /var/lib/pacman/db.lck
test "$status" -ne 0
ARCH
rm -rf "$smoke_dir"
```

This procedure needs network access and downloads/upgrades Arch packages. It is a
manual smoke check, separate from the isolated recorder suite; run it before an
Arch release. It has not been executed in environments without a Docker engine.

## DevEx package queries

Read-only package queries include `repository-status`, `security-updates`, `package-info`, `dependents`. `repository-status` resolves the installed package name with `pacman -Qi`, then checks every repository block returned by `pacman -Si <name>`. It accepts official Arch Linux repositories as well as an exact custom repository declared in a `<repo>/<package>` request, and reports packages that are in none of them (such as AUR packages or packages only in an undeclared repository). Because Pacman does not record which repository a package was originally installed from, this check reflects which repository carries the package in the current local sync databases. A query fails, with Pacman's own message, when one of its commands fails, for example because the package databases were never downloaded. No updates and no orphans are answers, not failures. The separate `autoremove` command runs system orphan cleanup only when requested.
