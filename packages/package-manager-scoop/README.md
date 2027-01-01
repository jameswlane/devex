# DevEx Scoop Package Manager Plugin

[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)

Installs, checks, upgrades, and removes Windows command-line packages for DevEx
through [Scoop](https://scoop.sh/). This plugin is experimental and runs only
on Windows (`amd64` and `arm64`).

## Prerequisites

- **Windows 10 or Windows 11.**
- **Scoop on `PATH`.** DevEx never installs Scoop itself.
- **Git on `PATH`** for adding buckets and running `update`.
- **A normal (non-administrator) terminal.** Scoop installs into the current
  user's profile. Running from an elevated terminal creates files that the
  regular user cannot later update or remove.

To install Scoop, open a normal, non-administrator PowerShell, run:

```powershell
Set-ExecutionPolicy -ExecutionPolicy RemoteSigned -Scope CurrentUser
Invoke-RestMethod -Uri https://get.scoop.sh | Invoke-Expression
```

Then open a new terminal.

If Scoop is missing, every command that needs it fails with those installation
steps. `--dry-run` and `describe` still work without Scoop.

## Commands

Each mutating command runs one package at a time and stops on the first failure.
Native Scoop flags are never passed through. DevEx sets `GIT_TERMINAL_PROMPT=0`
and `GCM_INTERACTIVE=never` for every Scoop call, and gives Scoop no input. With
Scoop's `show_manifest` setting on, its "Continue installation?" question is
therefore answered with its default, yes.

| Command | Native command | Notes |
| --- | --- | --- |
| `install` | `scoop install --no-update-scoop <bucket>/<app>` | Ensures declared buckets first; bare names default to `main/<app>`; verifies the result in `scoop export` |
| `ensure-installed` | `scoop install --no-update-scoop <bucket>/<app>` | Skips packages already installed for the current user |
| `uninstall` | `scoop uninstall <app>` | Never passes `--purge`; verifies removal in `scoop export` |
| `is-installed` | `scoop export` | Checks each package from export without changing state or using the network |
| `update` | `scoop update` | Takes no packages; refreshes Scoop and buckets only |
| `upgrade` | `scoop update <app>` | Requires package names; never runs `*` |
| `search` | `scoop search <query>` | One call; allows letters, digits, spaces, `-`, `_`, and `.` |
| `list` | `scoop list` | Takes no arguments (Scoop exits 1 when no apps are installed) |
| `describe` | `scoop export` (optional) | Lists buckets to add, packages, and source URLs without making changes |

### Package identifiers

Pass `<app>` or `<bucket>/<app>` using letters, digits, `-`, `_`, and `.`
(no leading `-` or `.`, no `..`, max 64 characters per segment). Version pins
(`@version`), URLs, file paths, `.json` manifests, flags, `*`, and `scoop`
itself are refused before Scoop runs.

On `install` and `ensure-installed`, a bare name such as `jq` installs as
`main/jq` and must come from the `main` bucket, so Scoop never picks another
bucket or a local file with the same name. A bare name that is already
installed from any bucket still counts as already installed. `is-installed`,
`uninstall`, and `upgrade` accept bare names from any bucket.

### Search queries

`search` escapes `.` as `\.` so dots match literally in Scoop's default regex
search. If you enable Scoop's `use_sqlite_cache` setting, Scoop searches with
SQL `LIKE` instead of regex, so queries containing `.` will look for a literal
backslash and dot.

## Buckets

Declare required buckets under `plugins.package-manager-scoop.buckets`. Each
entry has a `name` and an HTTPS Git `url`. `url` is optional only for Scoop's
ten built-in buckets (`main`, `extras`, `versions`, `nirsoft`, `sysinternals`,
`php`, `nerd-fonts`, `nonportable`, `java`, `games`). Custom buckets must set
an `https://` URL with no user info, query string, or fragment.

Buckets are added only during `install` and `ensure-installed`, only when at
least one package must be installed, and only when the bucket is not already
present. DevEx always passes the resolved URL to `scoop bucket add <name> <url>`
and re-reads `scoop export` to confirm the bucket is present.

- If an existing bucket points to a different Git remote, DevEx fails and names
  both URLs instead of silently using it.
- If `scoop export` reports a local directory path (no Git remote), DevEx
  accepts it only for a known bucket declared without a custom URL.
- If a package needs a bucket (including `main` for a bare name) that is
  neither declared nor already present, DevEx fails and tells you to declare it.

## Scope

Only `user` scope is supported. Any `system`, `machine`, or `global` scope
(from `--scope`, settings, or item options) is refused because global Scoop
installs require an administrator terminal and modify every user's apps.
Running from an elevated terminal fails with an authorization-required error
asking for a normal terminal.

## Exit-code checking

Scoop's `shims\scoop.cmd` invokes `bin\scoop.ps1` without forwarding
`$LASTEXITCODE`, which hides subcommand failures behind exit code `0`. When
`scoop` on `PATH` resolves to a `.cmd` file with a sibling `scoop.ps1` shim,
DevEx runs that `scoop.ps1` shim directly with `pwsh` (falling back to
`powershell`) using `-NoProfile -ExecutionPolicy Unrestricted -File`, which
forwards `$LASTEXITCODE` and avoids `cmd.exe` quoting.

Scoop itself also exits `0` on several failure paths (such as unsupported
architecture, running processes, held packages, or missing manifests). DevEx
never trusts exit `0` alone:

- **`install` / `ensure-installed`:** re-reads `scoop export` and requires the
  app to be listed for the current user (ignoring `Global install` entries),
  without `Install failed`, and from the requested bucket (`main` for bare
  names).
- **`uninstall`:** re-reads `scoop export` and fails if the user-scoped app is
  still listed. Absent packages return `not_installed`. Packages installed only
  globally or from another bucket are refused.
- **`update`:** streams Scoop's output and fails on exit-0 messages that leave
  lists stale (such as `Update aborted`, missing or failed `main` conversion,
  PowerShell version errors, or Git `fatal:`/`error:` lines). Local non-Git
  bucket folders that Scoop skips are not treated as failures.
- **`upgrade`:** compares the version in `scoop export` before and after. If
  the version changed, the upgrade succeeded. If the version did not change,
  DevEx checks that no refresh failure occurred and requires Scoop's own
  affirmative up-to-date line for that app (`<app>: <version> (latest version)`
  or `The latest version of '<app>' (<version>) is already installed.`).
  Anything else with an unchanged version fails and quotes the relevant output
  line. Scoop prints that line even when the bucket no longer has the app, so
  DevEx also reads the manifest with `scoop cat` and fails if it is gone.
  Packages installed by hand from a URL or a local manifest are refused. Held packages fail and name `scoop unhold <app>`.

Any nonzero exit from Scoop is always a failure and keeps Scoop's exit code.

## Update vs upgrade

- `update` refreshes Scoop and its buckets (`scoop update`). Pass no package
  names; passing packages fails and points to `upgrade`. Fails with `--offline`
  (dry runs still plan).
- `install` and `upgrade` also fail with `--offline` when there is something to
  do: Scoop has no offline mode.
- `upgrade` upgrades named packages (`scoop update <app>`). Scoop itself may
  refresh its bucket lists during an app upgrade when they are more than 3 hours
  old; Scoop has no flag to disable this check during `scoop update <app>`.

## Source policy

`plugins.package-manager-scoop.buckets[].url` is marked `x-devex-source: url`.
`install`, `ensure-installed`, `update`, and `upgrade` are marked as described
sources:

- For `install` and `ensure-installed`, `describe` reports in `downloads` every
  bucket that would be added (including built-in buckets) plus the remote URL
  of any already-present bucket a package to be installed comes from (using the
  built-in URL for a known bucket without a readable remote).
- For `update` and `upgrade`, `describe` reports every present `http(s)` bucket
  remote, plus `main`'s built-in URL when `main` is not a Git clone or Scoop
  state cannot be read.
- Non-`http(s)` Git remotes (such as SSH URLs) on existing buckets are skipped
  in `downloads` because DevEx download descriptions accept only `http://` and
  `https://` URLs.
- Dependencies named inside a Scoop manifest, the download addresses inside
  manifests, and Scoop's own repository that `scoop update` refreshes are
  Scoop's own and are not checked by DevEx's source policy.

Organization source allow and deny rules check both explicit and built-in
bucket URLs before Scoop runs.

## Configuration example

Declare buckets in `%APPDATA%\DevEx\config\plugins.yaml`:

```yaml
# %APPDATA%\DevEx\config\plugins.yaml
plugins:
  package-manager-scoop:
    buckets:
      - name: extras
```

Reference Scoop in an application YAML file under
`%APPDATA%\DevEx\config\applications\<category>\<app>.yaml`:

```yaml
# %APPDATA%\DevEx\config\applications\development\lazygit.yaml
name: lazygit
description: Simple terminal UI for git commands
category: Development Tools
role: system-packages
default: false
verify:
  binary: lazygit
install:
  - provider: scoop
    platforms: [windows]
    scope: user
    scoop:
      packages: [extras/lazygit]
```

To add a third-party bucket, include its explicit `https://` Git repository
`url` under `plugins.package-manager-scoop.buckets`:

```yaml
# %APPDATA%\DevEx\config\plugins.yaml
plugins:
  package-manager-scoop:
    buckets:
      - name: team-tools
        url: https://github.com/example/scoop-team-tools
```

Scoop has lower priority (`20`) than winget (`10`), so winget remains the
default Windows package manager when both options are present.

## Windows smoke test

`smoke_windows_test.go` installs and removes a real package with the real Scoop.
From a normal, non-administrator PowerShell:

```powershell
cd packages\package-manager-scoop
$env:DEVEX_SCOOP_SMOKE = "1"
go test -count=1 -v ./...
```

Set `DEVEX_SCOOP_SMOKE_APP` to pick another package (default: `jq`). The test
skips if the package is already installed.

## License

Licensed under the [Apache-2.0 License](../../LICENSE).
