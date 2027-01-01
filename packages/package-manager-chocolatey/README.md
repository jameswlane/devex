# Chocolatey for DevEx

Use Chocolatey CLI 2 or later on Windows (amd64 or arm64). DevEx never installs
Chocolatey. Follow the [installation instructions](https://chocolatey.org/install)
in an administrator terminal. Open a new terminal and run `choco --version`.
Version 1 can return remote matches for a local package check.

## Operations

| Command | What it does |
| --- | --- |
| `install <id>`, `ensure-installed <id>` | Install missing packages. Leave installed versions alone. |
| `is-installed <id>` | Check each ID against local inventory. |
| `list [id]` | List local packages. |
| `search <id>` | Search one feed. |
| `upgrade <id>` | Upgrade only named, installed packages. A pinned package can stay at its current version. A feed that is unreachable or lacks the package is an error. |
| `uninstall <id>` | Remove a named installed package. When none of the packages is installed, that is an error. Dependencies stay installed. When Chocolatey can't run the application's own uninstaller silently, DevEx reports an error and asks you to remove the application by hand. |
| `update` | Return an error. Chocolatey has no local index to refresh. Use `upgrade <id>`. |

For changes, open a terminal with **Run as administrator**. Use `scope: system`
or its alias `machine`. DevEx refuses user scope because an installer can
request elevation. It never opens a UAC prompt. Queries use the current
terminal. Previews work without administrator rights or Chocolatey.

Use NuGet package IDs up to 100 characters. DevEx rejects `all`, file names
ending in `.config` or `.nupkg`, paths, URLs and command options.

## Application example

```yaml
applications:
  - name: native-which
    description: Find programs on PATH
    category: Utilities
    install:
      - provider: chocolatey
        platforms: [windows]
        scope: system
        chocolatey:
          packages: [which]
          source: https://community.chocolatey.org/api/v2/
```

## Sources and policy

Install, ensure-installed, upgrade and search use one feed. The default is
`https://community.chocolatey.org/api/v2/`. An application's `chocolatey.source`
overrides `plugins.package-manager-chocolatey.source`. For a direct request use
`devex plugin run package-manager-chocolatey install --source=https://packages.example.org/api/v2/ which`.

Use one absolute HTTPS URL without credentials, a query or a fragment. Source
names, local folders, commas and semicolons are invalid. Chocolatey can reuse
credentials saved for a matching URL.

DevEx checks declared sources against `sources.deny` and `sources.allow`.
It also checks the feed the plugin will contact. To use the community feed
with an allow list, include `https://community.chocolatey.org/api/v2/` even
when the application omits `source`. Inventory and removal need no feed.
A policy that rejects a configured plugin setting can block the request
before it reaches the plugin.

## Native exit codes

| Code | Result |
| --- | --- |
| 0 | Success. An unchanged upgrade is already up to date. |
| 2 | No list or search results. For upgrade, DevEx checks for Chocolatey's no-op summary and an unchanged version. |
| 1605, 1614 | Removal succeeded. Other operations fail. |
| 1641, 3010 | Restart initiated or required. DevEx checks that the package itself changed, because a dependency can set this code. The result includes `restart_required` and `exit_code`. |
| 350, 1604 | Pending restart or incomplete operation. Restart Windows before retrying. |
| Other nonzero codes | Failure. DevEx preserves the native status. |

## Smoke test

On a disposable Windows machine, open an administrator terminal and set
`DEVEX_CHOCOLATEY_SMOKE=1`. Run `mise exec -- go test -count=1 ./...` here.
The smoke test installs and removes `which`. It skips an existing installation.
