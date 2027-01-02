# DevEx Zypper Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![openSUSE](https://img.shields.io/badge/openSUSE-Package%20Manager-73BA25?logo=opensuse)](https://en.opensuse.org/Portal:Zypper)

openSUSE Zypper package management plugin for DevEx. Provides comprehensive package management for openSUSE distributions with advanced dependency resolution, repository management, and system maintenance capabilities.

## 🚀 Features

- **📦 Advanced Package Management**: Install, remove, update with smart resolution
- **🔄 Repository Management**: Add OBS repositories and community packages  
- **🛡️ System Rollback**: Btrfs snapshot integration for safe updates
- **🚀 Delta RPM**: Efficient updates with binary delta downloads
- **📊 Dependency Solver**: Sophisticated conflict resolution and suggestions
- **🔧 Pattern Installation**: Install complete software patterns and groups

## 🚀 Quick Start

Run plugin operations through `devex plugin run`; the [Operations](#operations) table lists the native command behind each one. Native manager flags are not passed through.

```bash
# Install and uninstall packages
devex plugin run package-manager-zypper install git neovim
devex plugin run package-manager-zypper uninstall neovim

# Install, check and uninstall a software pattern
devex plugin run package-manager-zypper install --type=pattern devel_basis
devex plugin run package-manager-zypper is-installed --type=pattern devel_basis
devex plugin run package-manager-zypper uninstall --type=pattern devel_basis

# Refresh repositories, then upgrade installed packages
devex plugin run package-manager-zypper update
devex plugin run package-manager-zypper upgrade

# Search names and descriptions, and list installed packages
devex plugin run package-manager-zypper search "web server"
devex plugin run package-manager-zypper list
```

## Operations

openSUSE commands. Mutating operations pass the global `--non-interactive` option and run with system privileges; queries run as the invoking user.

| Command | Native command | Privilege |
| --- | --- | --- |
| `install` | `zypper --non-interactive install --type <type> <names>` | system |
| `uninstall` | `zypper --non-interactive remove --type <type> <names>` | system |
| `is-installed` | `zypper --non-interactive --quiet --no-refresh --disable-repositories search --installed-only --match-exact --type <type> -- <name>`, once per name | user |
| `update` | `zypper --non-interactive refresh` (refreshes repositories without upgrading; fails with `--offline`, dry runs still plan) | system |
| `upgrade` | `zypper --non-interactive update [packages]` | system |
| `search` | `zypper search --search-descriptions <phrase>` | user |
| `list` | `zypper search --installed-only` | user |

`install`, `uninstall`, `is-installed` and `repository-status` take `--type=package` (the default) or `--type=pattern`; flag values must be inline. One type applies to every name in a request. Removing a pattern removes only the pattern, not the packages it installed.

Names are checked before any native command runs. Package names may carry a version relation such as `git>=2.40` for `install`, `uninstall` and `is-installed`, and zypper compares the versions; pattern names must be exact. Direct `.rpm` files and URLs are refused on `install`, `ensure-installed`, `upgrade`, and `describe`; use `package-manager-rpm` to verify and install direct RPMs on openSUSE.

`is-installed` reads only the local system, with no repository metadata or network. It reports per-item `installed` or `not_installed` results (when zypper finds no match with exit status 104); `devex plugin run` exits nonzero when any item is absent. Any other zypper failure is reported as a failed query with zypper's message and exit status.

`update` refreshes repository metadata and never upgrades packages; `upgrade` upgrades every installed package, or only the named ones. When install, uninstall or upgrade finish with zypper's reboot-needed status (102), the plugin prints a notice and succeeds. Every other zypper status, such as 104 for a name with no provider, is returned unchanged.

## 🚀 Platform Support

- **openSUSE Leap**: 15.3+, 15.4+, 15.5+, 15.6+
- **openSUSE Tumbleweed**: Rolling release
- **SUSE Linux Enterprise**: 12+, 15+
- **GeckoLinux**: Static and Rolling editions
- **Regata OS**: openSUSE-based distribution

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

---

<div align="center">

**[DevEx CLI](../../apps/cli)** • **[Plugin Registry](https://registry.devex.sh)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>

## DevEx package queries

Read-only package queries include `repository-status`, `security-updates` (which compares the needed patches from `zypper list-patches --category security` with the patches `zypper --no-refresh search --type patch --conflicts <name>` finds for the package), `package-info`, `dependents`. For packages, `repository-status` reads the installed RPM's vendor with `rpm -q --qf '%{VENDOR}\n'` so an upgrade candidate in `zypper info` cannot mask the installed package; for `--type=pattern`, it reads `Vendor` from `zypper --non-interactive --no-refresh info --type pattern <name>`. It accepts openSUSE and SUSE vendors. For any other vendor, if the catalog item declares a repository alias in `repo_id` (not a repository number), `repository-status` checks `zypper --non-interactive --no-refresh --xmlout repos` to confirm that exact alias is enabled and runs `zypper --non-interactive --no-refresh search --installed-only --details --match-exact --type <kind> --repo <alias> -- <name>` to verify that the installed version comes from that repository; otherwise it reports that the package may be from a non-official repository. A query fails, with the tool's own message, when one of its commands fails (for `repository-status`, exit status 3 or 104 from the repository search means the declared repository does not hold the installed version and produces the non-official warning rather than a failure). The separate `autoremove` command runs only when requested. It removes the packages that `zypper packages --unneeded` lists.
