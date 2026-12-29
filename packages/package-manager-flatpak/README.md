# DevEx Flatpak Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![Flatpak](https://img.shields.io/badge/Flatpak-Universal%20Packages-4A90E2?logo=flatpak)](https://flatpak.org/)

Flatpak universal package manager plugin for DevEx. Provides comprehensive sandboxed application management across all Linux distributions.

## 🚀 Features

- **📦 Universal Packages**: Cross-distribution application installation
- **🛡️ Sandboxed Applications**: Enhanced security with application isolation
- **🔄 Automatic Updates**: Background updates for installed applications
- **🏪 Flathub Integration**: Access to thousands of applications
- **🔧 Permission Management**: Fine-grained application permission control
- **📊 Runtime Management**: Shared runtime and SDK management

## 🚀 Quick Start

```bash
# Install applications via DevEx
devex install org.mozilla.firefox org.gimp.GIMP

# Search available applications
devex plugin run package-manager-flatpak search editor

# Upgrade installed applications and runtimes
devex plugin run package-manager-flatpak upgrade

# Show application information
devex plugin run package-manager-flatpak info org.mozilla.firefox
```

## User and System Installations

Every command (check, install, update, remove, list, remotes) takes `--user`
or `--system` (or `--scope=user` / `--scope=system`) and acts only on that
installation. Changes to the system installation use `sudo`, so they also work
over SSH.

```bash
devex plugin run package-manager-flatpak add-flathub --user
```

Without a scope, `add-flathub` always uses the system installation. Checks,
installs, updates of named apps, uninstalls, and `remote-remove` use the
installation that already has the app or remote, or else the one with Flathub
(system by default, or user if only user has Flathub). An install with
`--remote` uses the installation that has that remote. `upgrade` and `update`
without app names cover both installations and skip one with nothing installed.

Under `sudo`, `--user` commands still run as the invoking user, so they change
that user's installation, not root's. Checks and lists show the system
installation and the invoking user's apps, never root's own.

The plugin's `describe` command reports the scope a change will actually use
(`system` or `user`), and reports nothing to do for `ensure-installed` when
Flatpak is already installed. On Linux, this lets the CLI ask for `sudo` before
the full-screen installer opens only when a system-scope change is needed.

The item and settings schemas annotate `url` with `x-devex-source: url`, the
item schema declares `x-devex-operand-sources` (`url`) for `remote-add`, and it
declares `x-devex-command-sources` for `add-flathub`
(`https://dl.flathub.org/repo/flathub.flatpakrepo`), so organization `sources`
policy checks remote URLs. An allow list that should permit Flathub needs
`https://dl.flathub.org/`.

## 🚀 Platform Support

- **Universal**: All Linux distributions with Flatpak support
- **Popular Distros**: Ubuntu, Fedora, Debian, Arch, openSUSE, etc.
- **Container**: Available in containers and immutable systems

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

## DevEx package queries

Read-only package queries include `repository-status`. Inventory uses the version from a single-package `is-installed` result.
