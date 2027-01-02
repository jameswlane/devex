# DevEx DNF Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![DNF](https://img.shields.io/badge/DNF-Package%20Manager-294172?logo=fedora)](https://github.com/rpm-software-management/dnf)

DNF package manager plugin for DevEx. Provides comprehensive package management for Fedora, RHEL, CentOS, and derivative distributions using the DNF package management system.

## 🚀 Features

- **📦 RPM Package Management**: Install, remove, update, and search RPM packages
- **🔄 Repository Management**: Manage DNF repositories and GPG keys
- **🚀 Performance**: Fast parallel downloads and metadata caching
- **🔧 Dependency Resolution**: Advanced dependency handling and conflict resolution
- **🛡️ Security**: Package signature verification and repository validation
- **📊 Group Management**: Install and manage package groups

## 📦 Supported Operations

### Package Operations
- **Install**: Single and multi-package installation with dependency resolution
- **Uninstall (`uninstall`)**: Safe package removal with reverse dependency checking. Each package
  specification is checked with unelevated
  `dnf repoquery --installed --quiet --cacheonly <spec>`, falling back to
  `--whatprovides <spec>`, before the elevated
  `dnf remove --assumeyes <packages>` transaction, so names, globs (for example
  `kernel*`), NEVRAs and provides resolve the same way DNF removal resolves them.
  A specification that matches no installed package, or a failed query
  (reported with DNF's stderr), returns an error before any removal starts;
  native DNF failures are returned unchanged. Specifications starting with `-`
  are rejected.
- **Update**: Refresh repository metadata with `dnf makecache --assumeyes` (fails with `--offline`; dry runs still plan)
- **Upgrade**: Upgrade installed packages with `dnf upgrade --assumeyes`
- **Search**: Advanced package search with filters
- **List**: Show installed packages without elevation
- **Info**: Detailed package information and metadata
- **History**: Package transaction history and rollback

### Repository Management
- **COPR Support**: Fedora Community Projects integration
- **Third-party Repos**: External repository management
- **GPG Key Management**: Automatic key handling and verification
- **Module Streams**: DNF module and stream management

### Installed Package Listing

The plugin's `list` command runs `dnf list --installed` without elevation.
The `--installed` option is supported by both
[DNF4](https://dnf.readthedocs.io/en/latest/command_ref.html#list-command) and
[DNF5](https://dnf5.readthedocs.io/en/latest/commands/list.8.html).

Output is passed through from DNF and is **human-readable only**, not a stable
machine-readable interface. Headers, columns, localization, and formatting can
vary with the DNF version and environment; callers must not rely on a fixed
format for parsing.

## 🚀 Quick Start

```bash
# Install packages via DevEx
devex install git curl

# Refresh repository metadata
devex plugin run package-manager-dnf update

# Upgrade installed packages
devex plugin run package-manager-dnf upgrade

# Search packages
devex plugin run package-manager-dnf search --query="web server"
```

## 🚀 Platform Support

- **Fedora**: 35+, 36+, 37+, 38+, 39+, 40+
- **RHEL**: 8+, 9+
- **CentOS Stream**: 8+, 9+
- **AlmaLinux**: 8+, 9+
- **Rocky Linux**: 8+, 9+

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

## Installed queries and repository commands

The `is-installed <pkg...>` command queries each RPM package name with
unelevated `rpm -q -- <pkg>`. Absent packages are reported with per-item
`not_installed` results (which `devex plugin run` exits nonzero on). Query
failures remain errors; the CLI uses this command for DNF installation status.

A package can carry a version relation, such as `git>=2.40`. `install` passes it
to DNF as `git >= 2.40`, the only form DNF reads, and `is-installed` compares the
installed version by DNF's rules: a missing epoch is 0 and a missing release
matches any. `uninstall` removes the package by name when the installed version
matches, and fails otherwise. The read-only queries below use the bare name.

A package can also be a local `.rpm` path or an HTTPS URL (in `packages` or in the item's `url` field, up to 4 GiB). An item with `url` accepts at most one package name in `packages`; listing more than one fails validation. For `install`, `ensure-installed`, and `upgrade`, DevEx copies local files or downloads HTTPS URLs into a private temporary directory before elevating. Non-HTTPS URLs are refused. DevEx checks the RPM header, runs any configured `verification` checks (one file or URL per item), and runs `rpmkeys --checksig -v` against the system RPM keyring only (ignoring user `~/.rpmmacros`, XDG RPM settings, and `RPM_*` variables). Digests alone do not pass, and DevEx never imports signing keys automatically: a missing key (`NOKEY`) names the key and tells you to check the vendor key's fingerprint before importing it with `sudo rpmkeys --import <file>` (or `dnf import-key`), a bad or untrusted signature warns not to install the file, and an unsigned file asks for a signed copy from the vendor. Verified HTTPS downloads with a `sha256` pin or SHA-256 `checksum_url` are cached only after all checks pass, and cache hits are re-checked with `rpmkeys --checksig -v` before use. Repository packages installed by name keep DNF's repository signature policy. See [DOWNLOAD_VERIFICATION.md](../plugin-sdk/DOWNLOAD_VERIFICATION.md) for the full contract.

When an item sets both a package name in `packages` and a `url`, `ensure-installed` checks that package name in the RPM database first without downloading `url`. Otherwise, for `is-installed`, `ensure-installed`, and `uninstall`, a direct RPM path or URL looks for the package in the file name, such as `git-2.47.3-1.el9.x86_64` for `git-2.47.3-1.el9.x86_64.rpm`. When a URL has another name, `is-installed` answers `not_installed` rather than download the file, so DevEx installs it again. Use the package's name to uninstall such a file.

Repository commands accept exactly one argument:

| Command | Argument |
| --- | --- |
| `add-repository` | HTTPS URL of a `.repo` file |
| `enable-repository` | Configured repository ID (no wildcards) |
| `enable-copr` | `owner/project` or `@group/project` |
| `import-key` | HTTPS key URL or absolute local key path |

Repository changes and key imports request elevation. The plugin probes
`dnf --version` without elevation before invoking config-manager: DNF4 uses
`--add-repo` / `--set-enabled`; DNF5 uses `addrepo --from-repofile=...` /
`setopt <id>.enabled=1`. Unknown versions and failed probes stop the operation.
The corresponding config-manager/COPR plugins must already be installed;
missing plugins and native failures are returned without retrying mutations.

See the [DNF4 config-manager reference](https://dnf-plugins-core.readthedocs.io/en/latest/config_manager.html)
and [DNF5 config-manager reference](https://dnf5.readthedocs.io/en/stable/dnf5_plugins/config-manager.8.html).

COPR enable uses `dnf copr enable -y <owner/project>`; key import uses
`rpm --import <source>`. The caller selects a trusted repository or key;
the plugin does not disable signature checks.

The item and settings schemas annotate `url` (`url`), `project` (`repository`),
and `key` (`key`) with `x-devex-source`. The item schema also declares
`x-devex-operand-sources` for `install`, `ensure-installed`, `upgrade`, and
`add-repository` (`url`), `enable-copr` (`repository`), and `import-key`
(`key`). Organization `sources` policy checks those fields and operands;
`url` and `key` values without `://` (package names and local paths) are
skipped.

Direct command arguments support `--non-interactive`. The CLI also forwards
unattended mode through `DEVEX_UNATTENDED`, and `CI=true` is supported by the
SDK. Install, uninstall, update, and upgrade always use `--assumeyes`, and COPR enable
always uses `-y`.

Fedora container end-to-end install/remove coverage is deferred to #121.

## DevEx package queries

Read-only package queries include `repository-status`, `security-updates`, `package-info`, `dependents`. `repository-status` and `security-updates` run DNF with `--cacheonly`, so `devex status` reads the system metadata cache and never downloads repository metadata. `repository-status` reads the repository each installed package came from (`From repo`, or `From repository` on DNF 5) and accepts official repositories for Fedora, CentOS, RHEL and its rebuilds, Oracle Linux and Amazon Linux, as well as an exact `repo_id` declared on the catalog item or in `plugins.package-manager-dnf.repo_id` (the item value takes precedence). It reports any other repository, such as an undeclared EPEL, COPR or vendor repository. On DNF 5, `security-updates` runs `dnf --cacheonly advisory list --security --contains-pkgs=<pkg>` (DNF 4 uses `updateinfo list security <pkg>`) and counts only advisories for that package name; a query fails, with the tool's own message, when one of its commands fails. A package that is in no enabled repository is an answer, not a failure. `devex update` (or `sudo dnf makecache`) refreshes what they read. The separate `autoremove` command runs system orphan cleanup only when requested.
