# DevEx Snap Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![Snap](https://img.shields.io/badge/Snap-Package%20Manager-82BEA0?logo=snapcraft)](https://snapcraft.io/)

Universal snap package management plugin for DevEx. Provides cross-distribution application delivery with automatic updates, security confinement, and dependency management for snap packages across Linux distributions.

## 🚀 Features

- **📦 Universal Packages**: Cross-distribution application deployment
- **🔒 Security Confinement**: Sandboxed applications with controlled permissions  
- **🔄 Automatic Updates**: Background updates with rollback capabilities
- **📱 Store Integration**: Access to Snap Store with thousands of applications
- **🚀 Fast Installation**: Pre-compiled packages with instant deployment
- **🛡️ Digital Signatures**: Cryptographically signed packages for security

## 🚀 Quick Start

```bash
# Install applications via DevEx
devex install discord code slack

# List installed snaps
devex plugin run package-manager-snap list

# Find packages in the Snap Store
devex plugin run package-manager-snap search "media player"

# Upgrade all snaps
devex plugin run package-manager-snap upgrade
```

## 🚀 Platform Support

- **Ubuntu**: 16.04+, 18.04+, 20.04+, 22.04+, 24.04+
- **Fedora**: 24+, 35+, 36+, 37+, 38+, 39+, 40+
- **openSUSE**: Leap 15+, Tumbleweed
- **Arch Linux**: Rolling release with snapd
- **CentOS/RHEL**: 7+, 8+, 9+
- **Debian**: 9+, 10+, 11+, 12+

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

---

<div align="center">

**[DevEx CLI](../../apps/cli)** • **[Plugin Registry](https://registry.devex.sh)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>

## App-definition options

The CLI forwards Snap flags from `snap.options.flags` alongside `snap.packages`.
For example, `packages: [nvim]` with `options.flags: [--classic, --channel=latest/edge]`
reaches this plugin as native argv. See the
[package options guide](../../apps/cli/docs/configuration/package-options.md).
Both `update` and `upgrade` run `snap refresh`.

## Operations

| Command | Native command | Privilege |
| --- | --- | --- |
| `install` | `snap install [--classic] [--channel=<ch>] <snaps>`; options come from the app definition and are forwarded unchanged | sudo (system) |
| `uninstall` | `snap remove <snaps>` | sudo (system) |
| `update` | `snap refresh [snaps]` | sudo (system) |
| `upgrade` | `snap refresh` | sudo (system) |
| `search` | `snap find <phrase>` | none |
| `list` | `snap list` | none |
| `is-installed` | `snap list`, matched on the Name column; reports per-item `not_installed` results for missing snaps | none |

snap never prompts, so unattended mode (`CI=true`, `DEVEX_UNATTENDED=1`) adds no
flags; mutations use `sudo -n` and fail fast when authorization is unavailable.

## Compatibility and release order

The plugin forwards install arguments verbatim, so it accepts the options the
CLI sends and still works with older CLIs. Release the Snap plugin before the
CLI that sends `--classic` / `--channel` arrays (see the package-options guide)
so installs on machines with an older plugin never see unforwarded options.

## DevEx package queries

Read-only package queries include `repository-status`, which reports a publisher that Snap does not mark as verified. It fails, with Snap's own message, when `snap info` fails. Inventory uses the version from a single-package `is-installed` result.
