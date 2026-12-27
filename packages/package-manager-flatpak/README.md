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

By default, Flathub goes into the system installation, using sudo.
Applications go where Flathub is: the system installation, or your own if only
it has Flathub. Pass `--user` (or `--scope=user`) to use your own installation:

```bash
devex plugin run package-manager-flatpak add-flathub --user
```

Under `sudo`, `--user` commands still run as the user who invoked sudo, so they
change that user's installation, not root's.

The plugin's `describe` command reports the scope an install will actually use
(`system` or `user`), and reports nothing to do for `ensure-installed` when
Flatpak is already installed. On Linux, this lets the CLI ask for `sudo` before
the full-screen installer opens only when a system-scope change is needed.

## 🚀 Platform Support

- **Universal**: All Linux distributions with Flatpak support
- **Popular Distros**: Ubuntu, Fedora, Debian, Arch, openSUSE, etc.
- **Container**: Available in containers and immutable systems

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

## DevEx package queries

Read-only package queries include `repository-status`. Inventory uses the version from a single-package `is-installed` result.
