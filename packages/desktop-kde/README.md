# DevEx Desktop KDE Plugin

[![License](https://img.shields.io/github/license/jameswlane/devex)](https://github.com/jameswlane/devex/blob/main/LICENSE)
[![Plugin Version](https://img.shields.io/badge/plugin-v1.0.0-blue)](https://github.com/jameswlane/devex/tree/main/packages/desktop-kde)
[![DevEx Compatibility](https://img.shields.io/badge/devex-compatible-green)](https://github.com/jameswlane/devex)

A DevEx plugin for configuring the KDE Plasma desktop environment on Linux.

## Overview

This plugin applies default KDE Plasma desktop, panel, and font settings, sets wallpapers and themes, lists and removes Plasma widgets, restarts `plasmashell`, installs development font packages, and backs up or restores KDE configuration archives.

## Features

- Apply a fixed set of KDE Plasma desktop, panel, and font settings via `kwriteconfig5`
- Set desktop wallpaper from a local image file via `plasma-apply-wallpaperimage` (with `kwriteconfig5` fallback)
- List installed widgets (`plasmapkg2 --list`), remove a widget (`plasmapkg2 --remove`), and print widget recommendations or GUI configuration instructions
- Apply Plasma desktop theme, color scheme, and widget style, and list installed themes
- Install distribution font packages (system scope) and configure KDE font and rendering preferences
- Restart `plasmashell`
- Back up, restore, and list `.tar.gz` archives of KDE files under `~/.config` and `~/.local/share`
- Preview exact `configure` and `install-fonts` commands as JSON with `describe`

## Installation

`devex setup` installs this plugin when it detects KDE Plasma. To install it yourself:

```bash
devex plugin install desktop-kde
```

### Prerequisites
- Linux system with KDE Plasma desktop environment (5.12+ recommended)
- `kwriteconfig5` command-line tool
- `kreadconfig5`, `plasmapkg2`, `plasmashell`, and `tar` (used by theme, widget, restart, and backup commands)

### Verify Installation
```bash
# Check if plugin is available
devex plugin list | grep desktop-kde

# List commands provided by the plugin
devex plugin info desktop-kde

# Show help for a command
devex plugin run desktop-kde configure --help

# Check Plasma version
plasmashell --version
```

## Usage

Run plugin commands with `devex plugin run desktop-kde <command> [value] [--flag=value]`.

### Preview Settings

With `--dry-run`, a command that changes settings does nothing and prints no preview. Use `describe` to print exact planned commands as JSON without changing anything:

```bash
devex plugin run desktop-kde describe
devex plugin run desktop-kde describe configure
devex plugin run desktop-kde describe install-fonts
```

### Desktop, Panel, and Shell Configuration

`configure` and `configure-panel` take no options (except `--expected-plan=HASH` on `configure`) and apply fixed defaults. You cannot choose panel position, height, or opacity.

- `configure` enables KWin compositing with animation speed 3, sets click-to-focus and disables auto-raise (`kwinrc`), enables natural scrolling (`kcminputrc`), sets double-click to open files (`kdeglobals`), and sets the panel always visible (`plasmashellrc`).
- `configure-panel` sets panel visibility to always visible (`plasmashellrc`), Plasma theme to `default` (`plasmarc`), and icon theme to `breeze` (`kdeglobals`).
- `restart-plasma` stops `plasmashell` if running and starts a detached `plasmashell` process.

```bash
# Apply default KDE Plasma settings
devex plugin run desktop-kde configure

# Apply default KDE panel settings
devex plugin run desktop-kde configure-panel

# Restart Plasma Shell
devex plugin run desktop-kde restart-plasma
```

### Widgets

- `install-widgets` does not install anything. It checks that `plasmapkg2` exists and prints a list of recommended widgets and where to install them (KDE Store, System Settings, or right-click desktop > Add Widgets).
- `list-widgets` runs `plasmapkg2 --list`.
- `remove-widget` runs `plasmapkg2 --remove <widget>`.
- `configure-widget` prints GUI instructions for adding and configuring widgets.

```bash
# Print recommended widgets and install instructions
devex plugin run desktop-kde install-widgets

# List installed plasmoids
devex plugin run desktop-kde list-widgets

# Remove an installed widget
devex plugin run desktop-kde remove-widget "org.kde.plasma.notes"

# Print GUI instructions for configuring widgets
devex plugin run desktop-kde configure-widget
```

### Wallpaper, Themes, and Fonts

- `set-background` takes a local image path (or `--wallpaper=<path>`) and sets the wallpaper using `plasma-apply-wallpaperimage` (or `kwriteconfig5` fallback).
- `apply-theme` takes a theme name (or `--theme=<name>`) and tries to apply it as Plasma desktop theme (`plasma-apply-desktoptheme` or `kwriteconfig5`), color scheme (`plasma-apply-colorscheme` or `kwriteconfig5`), and widget style (`kdeglobals`, only when that style is installed). It reports each one that fails, and fails itself when none of the three could be applied.
- `list-themes` lists installed Plasma themes, color schemes, known Qt/KDE application styles, icon themes, and current settings via `kreadconfig5`.
- `install-fonts` installs distribution font packages (default set or named font arguments) and refreshes the font and KDE caches if `fc-cache` and `kbuildsycoca5` are available.
- `configure-fonts` sets default `kdeglobals` fonts (`Noto Sans` 10/8, `JetBrains Mono` 10 for fixed width) and Xft rendering (`XftAntialias=true`, `XftHintStyle=hintslight`, `XftSubPixel=rgb`). Passing one font name overrides the fixed-width font.

```bash
# Set desktop wallpaper
devex plugin run desktop-kde set-background /path/to/wallpaper.jpg

# List installed themes
devex plugin run desktop-kde list-themes

# Apply a theme
devex plugin run desktop-kde apply-theme "BreezeDark"

# Install default development font packages
devex plugin run desktop-kde install-fonts

# Configure KDE font settings (optional custom monospace font)
devex plugin run desktop-kde configure-fonts
devex plugin run desktop-kde configure-fonts "JetBrains Mono"
```

### Backup and Restore

Backups are readable only by your user (`0600`, with `0700` for directories DevEx creates). An existing directory you pass keeps its permissions, and earlier DevEx backups in the directory are tightened to `0600` on the next backup.

If you answer anything other than `y` or `Y` at the restore prompt, the plugin leaves your settings unchanged and reports the restore as skipped.

`backup` archives existing KDE config files under `~/.config` (`kdeglobals`, `kwinrc`, `plasmarc`, `plasmashellrc`, `kscreenlockerrc`, `kcminputrc`, `dolphinrc`, `konsolerc`, `kate*`, `plasma*`) and `~/.local/share` (`plasma*`, `kactivitymanagerd`) into `<dir>/kde-settings-<time>.tar.gz` (pass a directory as the argument or with `--backup-dir=<dir>`). `restore` validates every member of the `.tar.gz` archive and extracts files back under `~/.config` and `~/.local/share` (pass the file as the argument or with `--backup-file=<file>`). It asks you to type `y` before it changes anything, so run it in a terminal without `--non-interactive`. `list-backups` lists `kde-settings-*` files in the default or given backup directory.

```bash
# Create a backup in the default backup directory
devex plugin run desktop-kde backup

# Create a backup in a custom directory
devex plugin run desktop-kde backup /path/to/backup/directory

# List available backups
devex plugin run desktop-kde list-backups

# Restore from a backup archive
devex plugin run desktop-kde restore /path/to/kde-settings-2024-01-15.tar.gz
```

## Supported Platforms

### Linux Distributions with KDE
- **openSUSE**: Native KDE experience with extensive integration
- **Kubuntu**: Ubuntu-based KDE distribution
- **KDE neon**: Latest KDE on Ubuntu LTS base
- **Fedora KDE Spin**: Fedora with KDE Plasma
- **Arch Linux**: Rolling-release KDE packages
- **Manjaro KDE**: User-friendly Arch-based KDE
- **Debian**: Stable KDE environment

### Version Compatibility
- **Plasma 5.27+**: Full feature support with latest APIs
- **Plasma 5.24+**: Complete feature support
- **Plasma 5.18+**: Core features supported
- **Older Versions**: Limited compatibility

## Failure Behavior

Configure operations apply independent settings best-effort. A failed setting is
reported as a warning and the remaining settings still apply; the command
succeeds when at least one setting applied. When every write fails (for example
when the settings backend or schemas are unavailable), the command fails with
`<operation> applied no settings: all <n> writes failed: <first native error>`,
and the plugin exits with that native exit status.

This applies to `configure`, `configure-panel`, `configure-fonts` and `apply-theme`.

`install-fonts` declares system privilege scope. The selected package manager
(`apt-get`, `dnf`, `pacman` or `zypper`) runs directly when DevEx is already
elevated, and otherwise through `sudo -n`; an interactive run first makes a
non-prompting `sudo -n true` probe, so authorize with `sudo -v` beforehand.
Unattended runs skip the probe. A sudo authorization failure is reported as an
`authorization-denied` error, distinct from a package-manager failure, whose exit
status is preserved. `fc-cache` and `kbuildsycoca5` stay user-scope processes:
under sudo they run as `SUDO_USER`. Because sudo drops desktop session variables,
`install-fonts` requires KDE (`kwriteconfig5`) to be installed but not a running
session.

`list-widgets` fails, with the native exit status, when `plasmapkg2 --list` fails.

`restart-plasma` leaves the new `plasmashell` running after the plugin exits, and
fails if the new shell ends right away.

`backup` archives existing KDE files relative to HOME, expanding the
`.config/kate*`, `.config/plasma*` and `.local/share/plasma*` patterns. HOME is
literal; unreadable configuration directories cause an error. Tar dereferences
selected symlinks and stores shared-inode files as separate regular files, so
the archive is compatible with restore. A temporary archive must pass restore
validation and contain configuration files before it is saved, and each backup
is a new file.

`restore` reads the archive in-process, checks the complete gzip stream (including
its checksum), and validates every member before writing anything. Absolute
paths, `..` components, members outside `.config` and `.local/share`, and links
or special files reject the whole archive. Legacy `home/<user>/.config` and
`home/<user>/.local/share` members normalize to those HOME-relative trees;
backslashes in Linux filenames remain literal. Each destination is confined to
its corresponding configuration tree, and redirected backup roots are rejected.
Regular files replace destinations atomically with a fresh inode and their
archived permission mode, leaving existing hardlink targets unchanged. Files
outside the backup are left alone.

## Troubleshooting

### Common Issues

#### Plugin Not Detected
```bash
# Check KDE session
echo $XDG_CURRENT_DESKTOP
echo $DESKTOP_SESSION

# Verify Plasma processes
ps aux | grep plasmashell
plasmashell --version
```

#### Panel Configuration Issues
```bash
# Reset panel to defaults
rm ~/.config/plasma-org.kde.plasma.desktop-appletsrc

# Restart Plasma Shell
kquitapp5 plasmashell && kstart5 plasmashell
```

#### Widget Problems
```bash
# Check widget installation
ls ~/.local/share/plasma/plasmoids/
ls /usr/share/plasma/plasmoids/

# Reset widget configuration
rm ~/.config/plasma-org.kde.plasma.desktop-appletsrc
```

#### Theme Not Applied
```bash
# Check theme installation
ls ~/.local/share/plasma/desktoptheme/
ls /usr/share/plasma/desktoptheme/

# Verify theme configuration
kreadconfig5 --file kdeglobals --group General --key ColorScheme
kreadconfig5 --file plasmarc --group Theme --key name

# Reset theme to default
kwriteconfig5 --file plasmarc --group Theme --key name "default"
```

#### KWin Effects Issues
```bash
# Check KWin configuration
kwin_x11 --version  # or kwin_wayland --version

# Reset KWin configuration
rm ~/.config/kwinrc

# Restart KWin
kwin_x11 --replace &  # or kwin_wayland --replace &
```

## Plugin Architecture

### Command Structure
```
desktop-kde/
├── describe          # Preview configure or install-fonts commands as JSON
├── configure         # Apply default KDE Plasma settings (accepts --expected-plan)
├── set-background    # Set desktop wallpaper
├── configure-panel   # Apply default panel settings
├── install-widgets   # Print recommended widgets and install instructions
├── list-widgets      # List installed plasmoids via plasmapkg2
├── remove-widget     # Remove an installed widget via plasmapkg2
├── configure-widget  # Print GUI instructions for configuring widgets
├── apply-theme       # Apply Plasma theme, color scheme, and widget style
├── install-fonts     # Install distribution font packages (system scope)
├── configure-fonts   # Apply default KDE font and Xft rendering settings
├── list-themes       # List installed Plasma themes, color schemes, styles, and icons
├── restart-plasma    # Restart plasmashell
├── backup            # Archive KDE config files under ~/.config and ~/.local/share
├── restore           # Validate and restore a .tar.gz backup archive
└── list-backups      # List kde-settings-* files in the backup directory
```

### Integration Points
- **kwriteconfig5 / kreadconfig5**: Desktop, panel, theme, and font configuration
- **plasma-apply-***: Wallpaper, desktop theme, and color scheme application
- **plasmapkg2**: Listing and removing Plasma widgets
- **plasmashell**: Shell restart
- **tar**: Configuration archive creation

### Plugin Dependencies
```yaml
Required Commands:
  - kwriteconfig5

Optional Commands:
  - kreadconfig5
  - plasma-apply-wallpaperimage
  - plasma-apply-desktoptheme
  - plasma-apply-colorscheme
  - plasmapkg2
  - plasmashell
  - tar
  - fc-cache
  - kbuildsycoca5
```

## Development

### Building the Plugin
```bash
cd packages/desktop-kde

# Build plugin binary
task build

# Run tests
task test

# Install locally for testing
task install:local

# Run linting
task lint
```

### Plugin API
```go
type KDEPlugin struct {
    *sdk.BasePlugin
}

// Protocol v2 sdk.RequestHandler implementation
func (p *KDEPlugin) Info() sdk.PluginInfo
func (p *KDEPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error)
```

### Testing
```bash
# Run all plugin tests
go test ./...
```

### Contributing

We welcome contributions to improve KDE Plasma support:

1. **Fork** the repository
2. **Create** a feature branch: `git checkout -b feat/kde-enhancement`
3. **Develop** following KDE development practices
4. **Test** across KDE versions and distributions
5. **Submit** a pull request

#### Development Guidelines
- Follow Go coding standards and project conventions
- Understand KDE's configuration system and D-Bus APIs
- Test with both X11 and Wayland sessions
- Consider KDE application integration
- Handle configuration updates gracefully

#### KDE-Specific Considerations
- KDE configuration uses hierarchical config files
- Widget APIs change between Plasma versions
- Theme compatibility varies across KDE versions
- Consider both Qt5 and Qt6 migration
- Test performance impact of configuration changes

## License

This plugin is part of the DevEx project and is licensed under the [Apache License 2.0](https://github.com/jameswlane/devex/blob/main/LICENSE).

## Links

- **DevEx Project**: https://github.com/jameswlane/devex
- **Plugin Documentation**: https://docs.devex.sh/cli-reference/plugin
- **KDE Plasma**: https://kde.org/plasma-desktop/
- **KDE Community**: https://kde.org/community/
- **KDE Store**: https://store.kde.org/
- **Issue Tracker**: https://github.com/jameswlane/devex/issues
- **Community Discussions**: https://github.com/jameswlane/devex/discussions

## Preview desktop settings

Run `devex plugin run desktop-kde describe` to print the exact
`configure` commands as JSON without changing settings or requiring a desktop
session. Setup displays this plan disabled by default and requires opt-in.
Setup passes `configure --expected-plan=HASH` to reject settings that differ
from the accepted preview.

See [font package mappings and exact install previews](FONT_PACKAGES.md) for
distribution-specific font packages, repository sources, and unavailable fonts.
