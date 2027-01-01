# DevEx Windows Package Manager (winget) Plugin

[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)

Installs, checks, upgrades, and removes Windows packages for DevEx through
[winget](https://learn.microsoft.com/windows/package-manager/winget/), the
Windows Package Manager. Packages are selected by their exact winget package
identifier. This plugin is experimental and runs only on Windows.

## Prerequisites

- **Windows 10 1809 (build 17763) or later, or Windows 11.**
- **winget on `PATH`.** It ships with **App Installer**. Install or update App
  Installer from the Microsoft Store (<https://aka.ms/getwinget>), then open a
  new terminal. The plugin was tested with winget v1.29.380. It needs a winget
  release whose help lists `--disable-interactivity` and `install --no-upgrade`.
- **A terminal that matches the scope.** DevEx does not elevate or de-elevate
  on Windows:
  - Without `--scope`, or with `--scope=user`, run DevEx from a **regular**
    (non-elevated) terminal. In interactive sessions, winget asks Windows to
    elevate any installer that needs it, which shows a UAC prompt.
  - With `--scope=machine` or `--scope=system` (treated as `machine`), run
    `install`, `uninstall`, and `upgrade` from a terminal opened with **Run as
    administrator**. No UAC prompt appears. `is-installed` works from a regular
    or elevated terminal for both scopes.
  - In unattended mode (`DEVEX_UNATTENDED=1` or `CI=true`), `install`, `uninstall`,
    and `upgrade` require an explicit `--scope=user` (regular terminal) or
    `--scope=machine` / `--scope=system` (Administrator terminal) so winget
    never blocks on a UAC prompt.

When a command needs winget and cannot find it, it fails with
`winget is not installed or not on PATH; install or update App Installer from the Microsoft Store (https://aka.ms/getwinget), then open a new terminal and retry`.

## Quick start

Run plugin operations through `devex plugin run`. The [Operations](#operations)
table lists the native command behind each one. Native winget flags are not
passed through; only `--scope` is accepted.

```powershell
# Find a package identifier (the Id column)
devex plugin run package-manager-winget search ripgrep

# Install, check, upgrade, and uninstall by identifier
devex plugin run package-manager-winget install BurntSushi.ripgrep.MSVC
devex plugin run package-manager-winget is-installed BurntSushi.ripgrep.MSVC
devex plugin run package-manager-winget upgrade BurntSushi.ripgrep.MSVC
devex plugin run package-manager-winget uninstall BurntSushi.ripgrep.MSVC

# Refresh source metadata only, and list installed packages
devex plugin run package-manager-winget update
devex plugin run package-manager-winget list

# Machine-wide install, from a terminal opened with Run as administrator
devex plugin run package-manager-winget install --scope=machine Docker.DockerDesktop
```

## Operations

Every change runs once per identifier and stops at the first failure, which
names the package and keeps winget's exit status.

| Command | Native command | Privilege |
| --- | --- | --- |
| `install` | `winget install --id <id> --exact --silent --accept-package-agreements --accept-source-agreements --disable-interactivity --no-upgrade [--scope <scope>]` | user; system with `--scope=machine` or `--scope=system` |
| `is-installed` | `winget list --id <id> --exact [--scope <scope>] --accept-source-agreements --disable-interactivity`, once for each identifier; reports missing packages with `not_installed` result status | current terminal (regular or elevated) |
| `uninstall` | `winget uninstall --id <id> --exact --silent --accept-source-agreements --disable-interactivity [--scope <scope>]` | user; system with `--scope=machine` or `--scope=system` |
| `update` | `winget source update --disable-interactivity`: refreshes source metadata, changes no packages; fails with `--offline` (dry runs still plan) | user |
| `upgrade` | `winget upgrade --id <id> --exact --silent --accept-package-agreements --accept-source-agreements --disable-interactivity [--scope <scope>]`; only the given packages, never every outdated package | user; system with `--scope=machine` or `--scope=system` |
| `search` | `winget search --query "<term>..." --accept-source-agreements --disable-interactivity` | user |
| `list` | `winget list --accept-source-agreements --disable-interactivity` | user |

`install` passes `--no-upgrade`, so it leaves an installed package alone. Use
`upgrade` to update it. `update` only refreshes metadata.

For `Docker.DockerDesktop`, `install` and `upgrade` always omit
`--accept-package-agreements` and pass
`--override "install --quiet --backend=wsl-2 --no-windows-containers"` (leaving
out `--accept-license`), so Docker Desktop asks the user to accept its terms.

### Package identifiers

Use the exact `Id` column from `winget search`:

- Community repository identifiers: 2 to 8 dot-separated segments of up to 32
  characters each, such as `Git.Git` or `Microsoft.VisualStudioCode`.
- Microsoft Store identifiers, such as `9NBLGGH4NNS1` or `XP89DCGQ3K6VLD`.

Display names (`git`), paths, blank values, empty segments, and anything that
starts with `-` are rejected before winget runs.

### Scope

`--scope=user`, `--scope=machine`, or `--scope=system` (treated as `machine`)
may appear once, anywhere in the arguments, and applies to every identifier in
the call. For `install`, `uninstall`, and `upgrade`, `--scope=machine` and
`--scope=system` run at system scope and need an elevated terminal.
`is-installed` runs from either a regular or elevated terminal for both scopes.

### Results and exit codes

winget exits with an HRESULT. The plugin keeps that status and adds guidance
for these results (values from winget's `AppInstallerErrors.h`):

| HRESULT | Meaning | Plugin result |
| --- | --- | --- |
| `0x8A150109`, `0x8A15010B` | Restart required or started | Install, upgrade and uninstall succeed with a restart notice |
| `0x8A15010A` | Restart required before installation | Nothing was installed. Restart Windows and retry. |
| `0x8A150101`, `0x8A150103` | Package or file in use | Close the application and retry. |
| `0x8A150102`, `0x8A15010F` | Another installation is running or policy blocks the install | Error that identifies the cause |
| `0x8A150061` `PACKAGE_ALREADY_INSTALLED`, `0x8A15010D` `INSTALL_ALREADY_INSTALLED` | Already installed | `install` succeeds and says to use `upgrade` |
| `0x8A15002B` `UPDATE_NOT_APPLICABLE` | No newer version | `upgrade` succeeds as already up to date |
| `0x8A150014` `NO_APPLICATIONS_FOUND` | No such package | `is-installed` reports `not_installed` (nonzero via `devex plugin run`); other commands name the unknown or absent identifier |
| `0x800704C7` (`ERROR_CANCELLED`) | The UAC prompt for an installer was declined | Authorization-denied error with winget's status |
| `0x8A15010C` `INSTALL_CANCELLED_BY_USER` | The installer was cancelled, often by a declined UAC prompt | Error that suggests approving the prompt or using `--scope=machine` |
| `0x8A150019` `COMMAND_REQUIRES_ADMIN` | Needs an elevated terminal | Error that suggests Run as administrator with `--scope=machine` |
| `0x8A150056` `INSTALLER_PROHIBITS_ELEVATION`, `0x8A15007D` `ADMIN_CONTEXT_ACTION_PROHIBITED` | Must not run elevated | Error that suggests a regular terminal without `--scope=machine` |
| `0x8A150010` `NO_APPLICABLE_INSTALLER` | No installer for this scope, architecture, or Windows version | Error that names the requested scope |

Any other failure is reported with its HRESULT in hex. The DevEx SDK reports
running a user-scope operation from an elevated terminal, or a machine-scope
operation from a regular one, as an authorization-required error before
winget starts.

When the CLI runs installed checks (`devex install`, `devex install --dry-run`,
and `devex setup`), it makes up to three attempts for `0x8A150001`
(with 150 ms and 300 ms pauses) within the check's deadline. A missing plugin
produces one warning for all winget applications. If an individual check
still fails, the CLI prints
`Warning: DevEx couldn't check <app> with winget: <err>. It may already be installed.`
once per application and keeps the application in the plan.

## Application configuration

Use `provider: winget` with the package identifier under `winget.packages`.
The CLI uses that identifier to install, check (`winget list --id`), upgrade
(`devex upgrade`), and remove the package. `devex update` runs
`winget source update`.

```yaml
# applications/development/ripgrep.yaml
name: ripgrep
description: Fast recursive search
category: Development Tools
default: true
install:
  - provider: winget
    platforms: [windows]
    official: true
    winget:
      packages: [BurntSushi.ripgrep.MSVC]
```

To install machine-wide, set `scope: system` on the install option (or
`flags: [--scope=machine]` under `winget.options`) and run DevEx elevated:

```yaml
install:
  - provider: winget
    platforms: [windows]
    scope: system
    winget:
      packages: [Docker.DockerDesktop]
```

The plugin treats `system` as another name for `machine`. An explicit `--scope`
in `winget.options.flags` takes precedence over the option's `scope`. The CLI
uses the resolved scope for installation, installed-state checks, upgrades, and
removal (installed-state checks also work from a regular terminal).

When another installer registers an app in winget under a different identifier,
list those identifiers in `installed_ids` beside `packages` (not under
`options`). This field requires exactly one entry in `packages`:

```yaml
install:
  - provider: winget
    platforms: [windows]
    official: true
    winget:
      packages: [Google.Chrome]
      installed_ids: [Google.Chrome.EXE]
      options:
        flags: [--scope=machine]
```

The CLI reads `installed_ids` itself and never sends it to the plugin. For
installed checks (`devex install`, `devex install --dry-run`, `devex setup`,
and `devex status`), the CLI checks the `packages` ID at the resolved scope
first; only if that is not listed does it ask the plugin for each
`installed_ids` entry without a scope, so a copy at any scope counts. Install,
upgrade, and uninstall always use the ID in `packages`, so DevEx never
installs, upgrades, or removes a copy under another ID.

A `winget` section can also set `leave_terms: true` beside `packages` (used by
the shipped Docker entry):

```yaml
install:
  - provider: winget
    platforms: [windows]
    official: true
    winget:
      packages: [Docker.DockerDesktop]
      leave_terms: true
```

`leave_terms: true` is valid only for `Docker.DockerDesktop`; any other package
ID fails with `leave_terms: no installer override for <id>`. An older winget
plugin that does not know `leave_terms` rejects the unknown field instead of
accepting Docker's terms.

## Visual Studio workloads and components

Build Essential uses Visual Studio 2022 Build Tools for compatibility with
versions of node-gyp that cannot detect Visual Studio 2026.

```yaml
install:
  - provider: winget
    platforms: [windows]
    official: true
    scope: system
    system_requirements:
      min_disk_space_mb: 10240
    winget:
      packages: [Microsoft.VisualStudio.2022.BuildTools]
      visual_studio:
        workloads: [Microsoft.VisualStudio.Workload.VCTools]
        components:
          - Microsoft.VisualStudio.Component.VC.Tools.x86.x64
          - Microsoft.VisualStudio.Component.Windows11SDK.26100
          - Microsoft.VisualStudio.Component.VC.CMake.Project
```

Choose one package. Use `Microsoft.VisualStudio.2022.<Edition>` for version
17 or `Microsoft.VisualStudio.<Edition>` for version 18 or later. The editions
are `BuildTools`, `Community`, `Professional` and `Enterprise`.

Set `scope: system` on the install option. With `visual_studio`, omit
`winget.options.flags` and `winget.options.uninstall_command`. DevEx chooses
the installer switches and removes the product through Visual Studio Installer.

Supply at least one ID and omit unused lists. Workload IDs start with
`Microsoft.VisualStudio.Workload.`. Component IDs can be a single word, such
as `android`. Use up to 128 ASCII letters, digits and dots per ID, with no
empty segments or duplicates. Case does not affect comparisons. List each
recommended component you need so DevEx can check it after installation.
The plugin accepts neither `include_recommended` nor raw installer switches.

Run `devex install "Build Essential" --dry-run` from any terminal to
see the command and required IDs. For changes, open the terminal with
**Run as administrator**. DevEx checks the selected product with `vswhere.exe`.
One complete instance must contain every ID. An instance waiting for a
restart also counts when every ID is present.

For a new installation, the plugin builds winget's `--override` argument
from the checked list. For an existing installation it runs
`setup.exe modify` on the newest matching instance and adds only missing
IDs. `setup.exe` writes its log to `%TEMP%\dd_*.log`, not to the terminal.
DevEx checks again after either command and reports anything still
missing. Upgrade uses winget. Uninstall uses the Visual Studio Installer
in quiet mode and removes the **whole product**, including workloads and
components outside this list. DevEx verifies that removal finished. If
several installations match, it lists their paths and leaves them alone.

When `setup.exe` is there but `vswhere.exe` is missing, DevEx cannot tell what
is installed. It then stops instead of installing or uninstalling.

## Tests

The command contracts run on Linux and macOS (using SDK recorder fakes) and
natively on Windows (using a compiled fake `winget.exe` and the Windows
privilege adapter, without `/bin/sh`). They pin each operation's exact argv,
privilege scope, input validation, cancellation, unattended guard, and
result-code handling.

## Windows smoke test

`smoke_windows_test.go` installs and removes a real package with the real
winget. It changes the system, so it runs only when asked. From a regular
(non-elevated) PowerShell:

```powershell
cd packages\package-manager-winget
$env:DEVEX_WINGET_SMOKE = "1"
go test -count=1 -v ./...
```

It uses `jqlang.jq` (a small portable tool) unless `DEVEX_WINGET_SMOKE_ID`
names another package, and skips when that package is already installed, so it
never removes software it did not install. It refreshes sources, searches,
rejects a native flag, installs at user scope, checks the second install and a
no-op upgrade succeed, lists packages, removes the package, and confirms that
removing it again keeps winget's `0x8A150014` status. A cleanup step removes the
package if a step fails.

To check the declined-elevation message by hand, run
`devex plugin run package-manager-winget install Docker.DockerDesktop` from a
regular terminal and choose **No** at the UAC prompt.

## License

Licensed under the [Apache-2.0 License](../../LICENSE).
