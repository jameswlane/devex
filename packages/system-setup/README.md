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

On Windows, the `wsl` step of `configure --apply` runs
`wsl --install --no-distribution`. It installs Windows Subsystem for Linux
without Ubuntu or another distribution, and WSL works after a restart. To add a
distribution, run `wsl --list --online`, then `wsl --install <name>`.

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

## 🖥️ iTerm2 profiles and color schemes

`devex plugin run system-setup iterm2` adds profiles to iTerm2 from the `iterm2:`
section of `system/macos/config.yaml`. It reads the same files as `dock`, and
`--config=FILE` reads another file. The shipped default is `iterm2: null`, so
nothing changes until you set it.

This example works as it is. It uses a profile and a color scheme that DevEx
ships in `system/macos/iterm2/`:

```yaml
iterm2:
  profiles:
    - name: DevEx         # required; the name that iTerm2 shows
      file: ~/.local/share/devex/config/system/macos/iterm2/devex.json
      colors: ~/.local/share/devex/config/system/macos/iterm2/devex-dark.itermcolors
      parent: Default     # the profile that supplies every other setting
```

```bash
devex install iterm2                          # Homebrew cask
devex plugin run system-setup iterm2          # preview
devex plugin run system-setup iterm2 --apply
```

Then choose the profile in iTerm2 under **Profiles**. To start with it, select it
in **Settings > Profiles** and choose **Other Actions > Set as Default**. DevEx
doesn't change the default profile.

- **`file`** is a profile that iTerm2 saved: **Settings > Profiles > Other
  Actions > Save Profile as JSON**. Its name, Guid, parent and place in iTerm2
  are replaced.
- **`colors`** is an `.itermcolors` file. It replaces all the colors in `file`. A
  scheme with light and dark colors keeps both. Colors that the scheme leaves out
  come from the parent.
- **`parent`** is the name of any other profile. Without it, iTerm2 uses its
  default profile. The preview warns when there is no profile with that name.
- Paths are absolute or start with `~/`. Unknown keys, a missing file, a file of
  another kind and a name that is listed twice stop the command before it changes
  anything.
- **Where it goes.** DevEx writes one file of its own, `devex.json`, in iTerm2's
  [dynamic profiles](https://iterm2.com/documentation-dynamic-profiles.html)
  folder: `~/Library/Application Support/iTerm2/DynamicProfiles`, or the folder set
  in iTerm2's advanced settings. Your own profiles, other dynamic profiles and
  iTerm2's preferences file stay as they are; DevEx only reads them. If
  `devex.json` has a profile that DevEx did not write, DevEx stops.
- **No restart.** A running iTerm2 reads the folder again as soon as it changes.
- **Changes in iTerm2.** iTerm2 doesn't save changes to a dynamic profile, unless
  you allow it to. The next `--apply` then replaces them. Change the
  configuration instead, or duplicate the profile in iTerm2.
- **Color presets.** The colors are part of the profile. They don't appear in
  iTerm2's own list of color presets, because that list is in the preferences file.
- **Removing.** A profile that you take off the list is removed at the next
  `--apply`. `profiles: []` removes them all. `iterm2: null` changes nothing.
  A profile with a new name is a new profile for iTerm2.
- Without `--apply` the command only prints each profile that is new, changed
  (with the names of its settings) or removed. `--dry-run` works as for `dock`.
- **Going back.** Each change first saves DevEx's previous profiles to
  `~/.local/share/devex/backups/system/iterm2-<time>.json`.
  `devex plugin run system-setup iterm2 --restore=<file>` puts them back, and
  removes `devex.json` if there were none. Reruns without a change write nothing.

## 🖼️ Wallpaper and screen saver

`devex plugin run system-setup wallpaper` sets the macOS wallpaper and screen saver
from the `wallpaper:` section of `system/macos/config.yaml`. It reads the same files
as `dock`, and `--config=FILE` reads another file. The shipped default is
`wallpaper: null`, so nothing changes until you set it.

```yaml
wallpaper:
  image: ~/Pictures/wallpaper.heic   # absolute, or starts with ~/
  scaling: fill                      # fill, fit, stretch or center
  screensaver: Flurry                # macOS 26 or later
```

```bash
devex plugin run system-setup wallpaper          # preview
devex plugin run system-setup wallpaper --apply
```

| Setting | macOS | How |
| --- | --- | --- |
| `image`, `scaling` | 13 and later | [`NSWorkspace`](https://developer.apple.com/documentation/appkit/nsworkspace), Apple's public interface for the wallpaper |
| `screensaver` | 26 and later | `current screen saver` of System Events, Apple's scripting interface |

- Leave out what you don't want to set. `scaling` needs `image`; without `scaling`,
  each display keeps the scaling that it has.
- The image goes on every connected display. Keep it where it is: macOS reads it from
  there.
- `screensaver` is a name, such as `Flurry`, `Arabesque`, `Drift`, `Hello` or
  `Tahoe Night`. On an older macOS, DevEx stops and changes nothing.
- macOS asks once whether your terminal may control System Events. That is only for
  `screensaver`, also in a preview. If you refused it, allow it in **System Settings >
  Privacy & Security > Automation**. Nothing needs administrator rights.
- DevEx doesn't touch the files where macOS stores these choices.
- Unknown keys, a missing image, a file that macOS can't read as an image and an
  unknown screen saver stop the command before it changes anything.
- Run it while you are logged in on the Mac's own screen. Without a display, such
  as over SSH to a Mac where nobody is logged in, DevEx can't set the wallpaper.
- Without `--apply` the command only prints what is set now and what would change.
  `--dry-run` works as for `dock`. A rerun without a change does nothing.
- **Going back.** Each apply first saves what it replaces to
  `~/.local/share/devex/backups/system/wallpaper-<time>.json`.
  `devex plugin run system-setup wallpaper --restore=<file>` puts it back. It skips,
  with a warning, a display that isn't connected, a picture that is gone and a screen
  saver that is gone.

What DevEx doesn't do, because Apple has no supported way for it:

- **Other Spaces.** The wallpaper changes in the Space that you are in. Other Spaces
  can keep their picture. To change them all, turn on **Show on all Spaces** in
  **System Settings > Wallpaper** afterwards, or run the command in each Space.
- **Aerials, albums, colors and shuffle as wallpaper.** DevEx can't choose them, and
  macOS doesn't say that one of them is in use: it reports a still picture.
  `--restore` puts back that picture, so choose an aerial, album or color again in
  **System Settings**.
- **The screen saver before macOS 26.** macOS 14 rebuilt screen savers. It
  [no longer reads](https://developer.apple.com/forums/thread/739314) the
  `com.apple.screensaver` settings that scripts used to write, which were never
  documented, and is reported to ignore System Events too. DevEx was not tried on
  macOS 15.
- **When the screen saver starts, and its options.** System Events has a property for
  the time, but macOS 26 answers it with an error. Apple documents only a
  [configuration profile](https://developer.apple.com/documentation/devicemanagement/screensaveruser)
  for it, which a person or a device management service has to install.

## 🪟 Windows features

`devex plugin run system-setup features` turns Windows optional features and
capabilities on or off and starts listed services, using the `features:`
section of `system/windows/config.yaml`. DevEx reads
`%APPDATA%\DevEx\config\system\windows\config.yaml` first, then the shipped
defaults; `--config=FILE` reads another file. The shipped default is
`features: null`, so nothing changes until you set it.

```yaml
features:
  optional:               # feature name: true (on) or false (off)
    VirtualMachinePlatform: true
  capabilities:           # capability name (or prefix before ~): true or false
    OpenSSH.Server: true
  services:               # started now and set to start with Windows
    - sshd
```

- `optional` and `capabilities` turn each named item on (`true`) or off
  (`false`). `services` sets each listed service to start with Windows and
  starts it now. Anything not listed is left alone.
- A capability name may leave out everything from the first `~` when only one
  capability matches (for example `OpenSSH.Server` instead of
  `OpenSSH.Server~~~~0.0.1.0`). If several capabilities share the prefix, DevEx
  asks for the full name.
- Unknown keys under `features:`, missing `true`/`false` values, wildcards, and
  duplicate entries (including a short and full name for the same capability)
  are refused before Windows is changed.
- Without `--apply`, the command only prints the plan. `--dry-run`,
  `DEVEX_DRY_RUN=true`, or `dry-run: true` in the CLI config preview even with
  `--apply`. Passing `--dry-run=false` overrides `DEVEX_DRY_RUN` and the config
  file, while a global `devex --dry-run plugin run ...` always previews.
- A normal terminal can preview optional features and services, but Windows
  does not report capability states without administrator rights. Open a
  terminal with **Run as administrator** to see the exact plan.
- `--apply` and `--restore` require a terminal opened with **Run as
  administrator**. Without administrator rights, nothing changes; DevEx does
  not open a UAC prompt.
- Only items that differ from the current state are changed.
- When a change needs a restart, DevEx reports it as its own `restart` result
  and never restarts Windows. Restart Windows yourself, then run the command
  again to check that the changes are active (and to start any listed service
  that waited for the restart).
- Windows can switch related optional features and capabilities along with a
  listed one. DevEx compares Windows before and after the run, and reports and
  records those changes too. A service that Windows starts as a dependency of a
  listed service is reported, but not recorded, so `--restore` does not stop
  it.
- Turning an item off also removes its services (for example `sshd` with
  `OpenSSH.Server`). DevEx records how `sshd` was set, and any other service
  that goes away during the run. `--restore` sets them again after turning the
  item back on. Other services that Windows only removes after a restart are not
  recorded.
- Enabling `OpenSSH.Server` causes Windows to add the firewall rule
  `OpenSSH-Server-In-TCP` (TCP port 22). If that run added the rule, DevEx
  records it and `--restore` removes it. If DevEx turned `OpenSSH.Server` off
  when the rule was not there before, `--restore` turns `OpenSSH.Server` back
  on and removes the firewall rule Windows adds with it, so the port stays
  closed as it was. DevEx itself never adds a firewall rule.
- Enabling capabilities downloads them from Windows Update, which can take
  several minutes.
- Each `--apply` that changes something writes
  `%LOCALAPPDATA%\DevEx\backups\system\features-<time>.json`. Undo those
  changes with `devex plugin run system-setup features --restore=<file>` in an
  administrator terminal. Restore runs in reverse order and skips any service
  whose startup type was changed since DevEx set it. If the state after a
  change cannot be read, DevEx reports the item as failed and keeps it in the
  record.
- For manual follow-up or recovery, open **Settings > System > Optional
  features** or run `optionalfeatures.exe`.
- Supports Windows 10 1809 or later and Windows 11. Available feature and
  capability names depend on the Windows edition; a name the edition does not
  have is reported as failed while the remaining items are still applied.

## 🪟 Windows Terminal

`devex plugin run system-setup terminal` merges `defaults`, `profiles`, and
`schemes` from the `terminal:` section of `system/windows/config.yaml` into
Windows Terminal's `settings.json`. It reads the same config files as
`features`, and `--config=FILE` reads another file. The shipped default is
`terminal: null`, so nothing changes until you set it. Keys inside `defaults`,
`profiles`, and `schemes` are Windows Terminal's own.

```yaml
terminal:
  defaults:
    colorScheme: My Colors
    font:
      face: Cascadia Code
      size: 11
  profiles:
    - name: PowerShell
      startingDirectory: "%USERPROFILE%"
  schemes:
    - name: My Colors # a new scheme needs all 16 colors
      background: "#101010"
      foreground: "#CCCCCC"
      black: "#0C0C0C"
      red: "#C50F1F"
      green: "#13A10E"
      yellow: "#C19C00"
      blue: "#0037DA"
      purple: "#881798"
      cyan: "#3A96DD"
      white: "#CCCCCC"
      brightBlack: "#767676"
      brightRed: "#E74856"
      brightGreen: "#16C60C"
      brightYellow: "#F9F1A5"
      brightBlue: "#3B78FF"
      brightPurple: "#B4009E"
      brightCyan: "#61D6D6"
      brightWhite: "#F2F2F2"
```

- DevEx updates every existing `settings.json` for the Store, Preview, and
  unpackaged versions of Windows Terminal. Portable and Canary versions are not
  covered. Open Windows Terminal once first so `settings.json` exists.
- A profile is found by `guid`, or else by `name` (add `source` or `guid` when
  several profiles share a name). Two entries can't be about the same profile. A
  missing profile is added. Without a `guid` of its own it gets a fixed one
  derived from its name and `source`. If you rename that profile in Windows
  Terminal, the next apply finds it by this `guid` and plans to set the name back.
  A color scheme is found by `name`, and a new scheme needs all 16 ANSI colors.
- Nested objects such as `font` are merged key by key. Lists and single values
  are replaced. Comments, key order, and unconfigured settings stay as they
  are; if replacing a value would lose a comment inside it, DevEx stops without
  changing any file.
- Unknown keys, values of the wrong type, empty values, and invalid colors are
  refused before any file changes (`null` is allowed where Windows Terminal
  accepts it, except for `source`). Put hex colors in quotes in YAML so `#`
  does not start a comment.
- Preview without `--apply` and the dry-run switches work the same as for
  `features`. No administrator rights are needed. The output hides the values
  of `environment` variables, because they can be passwords or tokens. The
  backup and the record do contain them.
- If any settings file cannot be read or is not valid JSON, nothing changes in
  any of them. A read-only file is reported as failed and left alone.
- Before changing a file, DevEx saves `settings.json.devex-backup-<time>` next
  to it and writes `%LOCALAPPDATA%\DevEx\backups\system\terminal-<time>.json`.
  `devex plugin run system-setup terminal --restore=<file>` undoes only values
  that still match what DevEx wrote and lists any it leaves alone. Removing a
  key from the DevEx config does not undo it; use `--restore`. For manual
  recovery, copy the `settings.json.devex-backup-<time>` file back over
  `settings.json`.
- Supports Windows 10 1809 or later and Windows 11 with a Windows Terminal
  version that uses the current settings format.

## 🛡️ Windows Defender exclusions

`devex plugin run system-setup defender` excludes folders from Microsoft
Defender scans using the `defender:` section of `system/windows/config.yaml`.
Defender stops scanning an excluded folder and everything in it, and no longer
finds malware there. List only folders with code you trust.

Nothing is excluded by default. DevEx reads only your own
`%APPDATA%\DevEx\config\system\windows\config.yaml` or the file given with
`--config=FILE`. A `defender:` section in the shipped defaults is ignored, so
no template or catalog entry can add an exclusion.

```yaml
defender:
  exclude:
    - C:\Code
    - ~\source
```

- Paths must be full paths on a local drive or start with `~\` for your home
  folder.
- DevEx refuses whole drives, home, downloads, and temp folders of every
  account on the PC (moved downloads and temp folders of another account while
  that account is signed in), the shared `Public` folder, system folders
  (`Windows`, `Program Files`, `Program Files (x86)`, `ProgramData`, and their
  environment equivalents), any folder that contains them, the place a
  protected folder leads to, any path with a `downloads`, `temp`, or `tmp`
  segment, wildcards, environment or PowerShell variables, network and
  relative paths, files, and links or junctions that lead to a different path.
- One refused entry, unknown key, empty entry, or duplicate entry refuses the
  whole configuration before anything changes.
- A folder that does not exist fails on its own while the remaining folders are
  still added. Create the folder first and run the command again.
- Preview without `--apply` and the dry-run switches work the same as for
  `features`.
- `--apply` and `--restore` require a terminal opened with **Run as
  administrator**. Without administrator rights, nothing changes; DevEx does
  not open a UAC prompt. If you work in a standard account and open the
  administrator terminal with another account, pass your config file with
  `--config=FILE`; `~` and the record folder then belong to the administrator
  account.
- A normal terminal cannot see existing Defender exclusions, so it cannot tell
  whether a listed folder is already excluded.
- Exclusions that were already present before DevEx ran are not recorded and
  are never removed. Once a recorded exclusion is found gone during an
  `--apply` or `--restore`, DevEx forgets it so a later `--restore` does not
  remove one you added yourself.
- Each `--apply` that adds exclusions writes
  `%LOCALAPPDATA%\DevEx\backups\system\defender-<time>.json`. Remove only the
  exclusions from that run with
  `devex plugin run system-setup defender --restore=<file>` in an administrator
  terminal. `--restore` removes only DevEx's own exclusion; another exclusion
  (for example of a parent folder) can still cover the folder.
- Removing a folder from the configuration does not remove its exclusion.
  Instead, DevEx warns about folders it excluded earlier and prints the
  `Remove-MpPreference -ExclusionPath` command to run in an administrator
  terminal. The same applies if a run stops halfway: DevEx cannot tell who
  added the exclusion, so it names the folder with the removal command and does
  not remove it with `--restore`.
- An organization policy (such as `DisableLocalAdminMerge`) or Tamper
  Protection can block local exclusions; DevEx reports the failure and never
  marks a blocked exclusion as applied. If Windows or an organization policy
  (`HideExclusionsFromLocalAdmins`) hides the list of exclusions from
  administrators, DevEx stops and changes nothing.
- For manual recovery, open **Windows Security > Virus & threat protection >
  Manage settings > Exclusions**.
- Supports Windows 10 1809 or later and Windows 11 with Microsoft Defender as
  the active antivirus.

## 🚀 Platform Support

- **Linux**: Ubuntu, Debian, Fedora, Arch, openSUSE, CentOS
- **macOS**: System preferences and Homebrew integration
- **Windows**: Optional features, capabilities, services, Windows Terminal settings, and Microsoft Defender exclusions (Windows 10 1809+ and Windows 11)
- **Container**: Docker and Podman environment setup

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).
