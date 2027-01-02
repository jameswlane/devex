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
updates of named apps, uninstalls, and `remote-remove` use the installation
that already has the app or remote, or else the one with Flathub (system by
default, or user if only user has Flathub).

An app that is already installed stays where it is. When installing a new app
without `--user` or `--system`, the plugin installs it into the installation
whose remote has the app. If only one installation has remotes (or has the
remote named with `--remote`), that one is used. If both do, the plugin looks
the app up in their remotes. If both have it, or the lookup fails, it uses the
installation with Flathub (system by default, or user if only user has
Flathub). `upgrade` and `update` without app names cover both installations and
skip one with nothing installed.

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

## Remotes and Command Behavior

When `remote-add` or `add-flathub` finds an existing remote with the same name:

- Same repository URL: returns `already_installed` and changes nothing. If the
  existing remote has a filter that hides apps (some distributions ship Flathub
  this way), the filter is replaced by the one from the `.flatpakrepo` file,
  which for Flathub means none.
- Different repository URL: fails and names both URLs.
- Disabled remote: fails and shows the command that enables it.

`remote-add <name> <url> --gpg-import=<file>` makes Flatpak verify the remote's
signatures. A new remote trusts only that key, even when its `.flatpakrepo` file
has another one, and stays disabled until verification is on. A remote that
already exists trusts the key as well as the ones it has. The command fails when
the key cannot be read or Flatpak refuses it: it then adds no remote, and leaves
an existing one as it was. Without the option, Flatpak verifies a remote only
when its `.flatpakrepo` file has a key:

```bash
devex plugin run package-manager-flatpak remote-add example https://example.com/example.flatpakrepo --gpg-import=example.gpg

# A remote that is not verified shows no-gpg-verify here
flatpak remote-list --columns=name,options
```

`list`, `remote-list` and `add-flathub` take no names and refuse them.

`info` returns `not_installed` for an app that is not installed, `failed` for
one it cannot read, and exits non-zero in both cases. With several apps, it
shows all it can first.

`uninstall --unused` exits non-zero if removing the unused runtimes fails, even
though the app was removed.

## 🚀 Platform Support

- **Universal**: All Linux distributions with Flatpak support
- **Popular Distros**: Ubuntu, Fedora, Debian, Arch, openSUSE, etc.
- **Container**: Available in containers and immutable systems

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

## DevEx package queries

Read-only package queries include `repository-status`, which reads the installed application's origin with `flatpak info --show-origin`. It accepts Flathub (always verifying that the remote's URL is Flathub's official URL, even when the remote is named `flathub`) as well as any other remote explicitly declared in the item's `remote`, `options.remote`, `settings.remote`, or `<remote>/<app-id>` identifier (exact remote name match). Undeclared remotes and look-alike `flathub` remotes pointing elsewhere are reported; the query fails, with Flatpak's own message, when `flatpak info` fails. Inventory uses the version from a single-package `is-installed` result.
