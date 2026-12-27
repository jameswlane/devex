# DevEx Emerge Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![Gentoo](https://img.shields.io/badge/Gentoo-Portage-54487A?logo=gentoo)](https://wiki.gentoo.org/wiki/Portage)

Gentoo Portage emerge package manager plugin for DevEx. Provides source-based package management with extensive customization, USE flags, and optimization for maximum performance and flexibility.

## 🚀 Features

- **🔧 Source-Based Building**: Compile packages optimized for your hardware
- **🎯 USE Flag Management**: Fine-tune package features and dependencies
- **🚀 Optimization Control**: Custom CFLAGS, CPU targeting, and build options
- **📦 Overlay Support**: Third-party repositories and custom ebuilds
- **🛡️ Dependency Resolution**: Advanced slot-based dependency management
- **⚡ Parallel Building**: Multi-core compilation with distcc support

## 🚀 Quick Start

Run plugin operations through `devex plugin run`; the [Operations](#operations) table lists the native command behind each one. Native manager flags are not passed through.

```bash
# Install and uninstall packages
devex plugin run package-manager-emerge install app-editors/neovim dev-vcs/git
devex plugin run package-manager-emerge uninstall app-editors/neovim

# Synchronize Portage repositories
devex plugin run package-manager-emerge update

# Search names and descriptions
devex plugin run package-manager-emerge search "web server"
```

## Operations

Portage commands. Mutating operations run with system privileges; search runs as the invoking user.

| Command | Native command | Privilege |
| --- | --- | --- |
| `install` | `emerge --ask=n <atoms>` | system |
| `uninstall` | `emerge --ask=n --depclean <atoms>` (removes only packages nothing depends on) | system |
| `update` | `emerge --ask=n --sync` (fails with `--offline`; dry runs still plan) | system |
| `upgrade` | `emerge --ask=n --update --deep --newuse @world` | system |
| `search` | `emerge --searchdesc <phrase>` (name and description) | user |
| `is-installed` | `portageq match / <atom>` per atom | user |
| `list` | `portageq match / ''` | user |

Package arguments that are empty or start with `-` are rejected before any native command runs.

## 🚀 Platform Support

- **Gentoo Linux**: Rolling release (all profiles)
- **Funtoo Linux**: All releases and flavors
- **Calculate Linux**: Rolling and stable releases
- **Sabayon/Equo**: Gentoo-based binary distribution
- **Redcore Linux**: Gentoo-based gaming distribution

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

---

<div align="center">

**[DevEx CLI](../../apps/cli)** • **[Plugin Registry](https://registry.devex.sh)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>

## Native queries and upgrades

`upgrade` runs `emerge --ask=n --update --deep --newuse @world`.
`is-installed` queries each atom with `portageq match / <atom>` without sudo;
empty successful output means absence. `list` runs `portageq match / ''`,
which lists all installed CPVs using Portage's bundled query tool.
These queries use the standard system root `/`.

## DevEx package queries

Read-only package queries include `dependents`.
