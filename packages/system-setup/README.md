# DevEx System Setup Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![System](https://img.shields.io/badge/System-Setup-28A745?logo=linux)](https://github.com/jameswlane/devex)

Core system configuration and optimization plugin for DevEx. Provides essential system setup, security hardening, and performance optimization for development environments.

## 🚀 Features

- **⚙️ System Configuration**: Essential system settings and optimizations
- **🛡️ Security Hardening**: Firewall, user permissions, and security policies
- **🚀 Performance Tuning**: Memory management, I/O optimization, and caching
- **🔧 Development Tools**: Core development utilities and dependencies
- **📊 System Monitoring**: Health checks and performance monitoring
- **🔄 Service Management**: System service configuration and management

## 📦 System Components

### Core Configuration
- **User Management**: Developer user setup with appropriate permissions
- **System Limits**: File descriptors, process limits, and memory settings
- **File System**: Mount points, permissions, and directory structure
- **Network**: DNS, hosts file, and network optimization
- **Time & Locale**: Timezone, locale, and system clock configuration

### Security Features
- **Firewall Setup**: UFW, iptables configuration for development
- **SSH Hardening**: Secure SSH configuration and key management
- **User Permissions**: Sudo configuration and group memberships
- **Service Security**: Disable unnecessary services and ports

### Performance Optimization
- **Memory Management**: Swap configuration and memory optimization
- **I/O Performance**: Disk scheduling and file system tuning
- **CPU Scaling**: Power management and performance governors
- **Cache Optimization**: System and application cache tuning

## 🚀 Quick Start

```bash
# Check system settings (preview only)
devex plugin run system-setup configure

# Apply missing system settings (Linux uses sudo when needed)
devex plugin run system-setup configure --apply

# Apply a macOS system setting (finder-hidden-files, developer-mode, or disable-gatekeeper)
devex plugin run system-setup configure finder-hidden-files --apply

# Check which settings managed by configure are set
devex plugin run system-setup validate

# Back up system configuration
devex plugin run system-setup backup
```

On Linux, `configure --apply` uses `sudo` when needed to raise
`fs.inotify.max_user_watches` (to at least `524288`) and set `vm.swappiness` to
`10`, saving both in `/etc/sysctl.d/99-devex.conf` while keeping other lines in
the file.

Only `configure` and `apply` on macOS take names of settings. Elsewhere, and for
`validate` and `backup`, names are refused, also when DevEx asks for the plan.

`validate` checks the same platform settings that `configure` manages and
reports each one as already configured or not configured, exiting `0` even when
settings are not configured. On macOS, `configure finder-hidden-files --apply`
keeps a marker file in `~/.local/state/devex/system-setup/` until Finder
restarts: if the restart fails or the command is interrupted, it reports an
error and `validate` reports `finder-hidden-files` as not configured until the
next `--apply` restarts Finder, even when the saved setting already matches (a
Finder that is not running counts as restarted, since it reads its settings
when it starts). `backup` saves every configuration file, preference domain, or
registry key it can, and if any item fails to export or write, it exits
non-zero and lists the items that were not saved. On Linux and macOS, only your
user can open the backup folders (`0700`), and the files DevEx writes in them are
`0600`. Files copied from `/etc` are not made private one by one; the folder
protects them. Earlier backups in `backups/system` get the same permissions at
the next backup. On Windows, the backups have the permissions of the folder they
are in.

## 🧭 macOS Dock

`devex plugin run system-setup dock` orders and removes Dock items from the `dock:`
section of `system/macos/config.yaml`. DevEx reads
`~/.config/devex/config/system/macos/config.yaml` first, then the shipped
defaults; `--config=FILE` reads another file.

```yaml
dock:
  replace: false          # true: the Dock holds only the listed items
  apps:                   # ordered; absolute paths or ~/
    - /Applications/Safari.app
    - /System/Applications/Utilities/Terminal.app
  folders:                # ordered; shown right of the divider
    - ~/Downloads
  remove:
    - /System/Applications/Music.app
```

- Listed apps and folders come first, in the given order. Other items keep
  their current order after them, except those under `remove`. Spacers and
  other tiles without a path are kept unless `replace` is true.
- Only a listed path that does not exist is skipped with a warning. If a
  listed path cannot be checked for another reason (such as permission
  denied), the command stops before the backup and changes nothing. The same
  applies to a path under `remove`, unless the Dock stores that exact path
  (which is removed without checking) or `replace` is true (when `remove` is
  not used).
- Without `--apply` the command only prints the current and planned Dock.
  `--dry-run`, `DEVEX_DRY_RUN=true`, or `dry-run: true` in the CLI config does
  the same with `--apply`. Passing `--dry-run=false` overrides `DEVEX_DRY_RUN`
  and the config file, while a global `devex --dry-run plugin run ...` always
  previews.
- Spaces at the start or end of a quoted path are kept. `~`, `..` and extra
  slashes are resolved; empty or whitespace-only entries are rejected.
- Paths are matched by file identity, so `/Applications/Safari.app` matches
  the Cryptex path macOS stores for Safari.
- Unknown keys under `dock:` are rejected, so a typo cannot empty the Dock.
- When the Dock already matches and no restart is pending, nothing is written
  and the Dock is not restarted, so reruns are safe.
- Before each change the command saves `defaults export com.apple.dock` to
  `~/.local/share/devex/backups/system/com.apple.dock-<time>.plist`, writes
  the new preferences with `defaults import com.apple.dock`, and runs
  `killall Dock`. DevEx keeps a marker file in
  `~/.local/state/devex/system-setup/` until the Dock restarts: if the restart
  fails or the command is interrupted, it reports an error and the next
  `--apply` restarts the Dock even when the saved settings already match. A
  Dock that is not running counts as restarted, since it reads its settings
  when it starts. Restore a backup with
  `devex plugin run system-setup dock --restore=<backup.plist>`.
- It uses only the `defaults` and `killall` commands that ship with macOS
  (no dockutil), in the user's session, without administrator rights.
  Verified on macOS 26 (Apple silicon).

## 🔦 macOS Spotlight

`devex plugin run system-setup spotlight` turns Spotlight indexing on or off
per volume and keeps directories out of the index, from the `spotlight:`
section of `system/macos/config.yaml`. It reads the same files as `dock`, and
`--config=FILE` reads another file. The shipped default is `spotlight: null`,
so nothing changes until you set it.

```yaml
spotlight:
  indexing:               # volume mount point: true (on) or false (off)
    /Volumes/Backup: false
  exclude:                # directories on the startup disk; absolute or ~/
    - ~/Projects
    - ~/Library/Caches
```

- `exclude` adds each directory to the Spotlight Privacy list, the same list
  as System Settings → Spotlight → Search Privacy. It never removes entries,
  and volumes not listed under `indexing` are left alone.
- A listed directory that does not exist is skipped with a warning. Spaces at
  the start or end of a quoted path are kept, and `~`, `..` and extra slashes
  are resolved. Empty or whitespace-only entries, files, paths with line breaks,
  the whole startup disk and directories on other volumes are rejected.
  `/System/Volumes/Data/Users/...` is stored as `/Users/...`, the form
  Spotlight honors.
- A volume under `indexing` must be a mount point, such as `/` or
  `/Volumes/<name>`; `mdutil -s` is used to read its current state.
- Without `--apply` the command only prints the plan. `--dry-run`,
  `DEVEX_DRY_RUN=true`, `dry-run: true` in the CLI config, or
  `devex --dry-run plugin run ...` preview too; `--dry-run=false` overrides
  `DEVEX_DRY_RUN` and the config file, while a global
  `devex --dry-run plugin run ...` always previews.
- Applying needs administrator rights: DevEx asks once (the macOS
  administrator prompt, or `sudo` in unattended sessions) and runs
  `mdutil -i on|off <volume>` and `plutil` on
  `/System/Volumes/Data/.Spotlight-V100/VolumeConfiguration.plist`, then
  restarts `mds` with `launchctl kickstart` (or, where System Integrity
  Protection refuses that, the normal case on a Mac, with `killall mds`, after
  which macOS starts it again) so it reads the new list. A denied prompt
  changes nothing.
- After the restart DevEx checks that the list kept its changes (an `mds`
  that is still starting can save its old copy) and applies them again, up
  to three restarts. A volume switch counts only once `mdutil -s` shows the
  new state: macOS 15 accepts `mdutil -i on` for a disk image but keeps
  indexing off, and DevEx reports that as an error.
- If restarting `mds` fails, the command reports an error and leaves
  `/var/run/devex-spotlight-restart` so the next `--apply` or `--restore`
  restarts `mds` even when the list already matches or there is nothing to
  restore. macOS clears `/var/run/devex-spotlight-restart` when the Mac
  restarts (`mds` then reads the list anyway), and a preview notes when a
  restart is still due.
- Reruns are safe: unless an `mds` restart is still due, volumes that already
  match are skipped without a prompt and `mds` is not restarted when the list
  did not change. Directories already in the Privacy list are not added again
  or recorded. Reading the list needs administrator rights, so a rerun with
  `exclude` still asks.
- Each apply that changes something writes
  `~/.local/share/devex/backups/system/spotlight-<time>.json`, listing the
  previous indexing state of each switched volume, its macOS volume UUID (read
  with `diskutil info -plist`, querying `/System/Volumes/Data` for `/`), and
  the directories DevEx added. If a volume's UUID cannot be read during apply,
  DevEx still applies, prints a warning that `--restore` cannot switch that
  volume back, and omits it from `volume_uuids`.
  `devex plugin run system-setup spotlight --restore=<file>` checks each
  recorded volume's current UUID (including under `--dry-run`), skips any
  volume whose UUID is missing, unreadable, or changed with a warning, and
  switches matching volumes back while removing only the recorded directories.
  If an apply fails part way, the changes it made are still recorded.
- Tested on macOS 15 and 26 (GitHub-hosted Apple silicon runners, with the
  real binary and `mdfind`), and the preview, dry-run and denied-prompt paths
  on macOS 27. Spotlight
  ignores `.metadata_never_index` files in directories on macOS 27, so DevEx
  does not use them.

## 🚀 Platform Support

- **Linux**: Ubuntu, Debian, Fedora, Arch, openSUSE, CentOS
- **macOS**: System preferences and Homebrew integration
- **Container**: Docker and Podman environment setup

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).
