# DevEx Desktop MATE Plugin

[![License](https://img.shields.io/github/license/jameswlane/devex)](https://github.com/jameswlane/devex/blob/main/LICENSE)
[![Plugin Version](https://img.shields.io/badge/plugin-v1.0.0-blue)](https://github.com/jameswlane/devex/tree/main/packages/desktop-mate)
[![DevEx Compatibility](https://img.shields.io/badge/devex-compatible-green)](https://github.com/jameswlane/devex)

A DevEx plugin for configuring the MATE desktop environment on Linux.

## Overview

This plugin applies default MATE desktop and panel settings, sets wallpapers and themes, prints applet recommendations, and backs up or restores MATE dconf settings.

## Features

- Apply a fixed set of MATE panel, theme, Marco window manager, Caja, sound, session, and background settings via `gsettings`
- Set desktop wallpaper from a local image file
- Apply a GTK theme, optional icon theme, and Marco window theme
- Print a list of recommended MATE panel applets and where to manage them
- Back up and restore `/org/mate/` via `dconf`
- Preview the `gsettings` changes for `configure` and `configure-panel` with `describe`

## Installation

`devex setup` installs this plugin when it detects MATE on a supported distribution (`ubuntu`, `debian`, `fedora`, `arch`, or `mint`, including derivatives). To install it yourself:

```bash
devex plugin install desktop-mate
```

### Prerequisites
- Linux system with MATE desktop environment (1.24+ recommended)
- `gsettings` command-line tool
- `dconf` configuration database
- `mate-panel` (for `install-applets`)

### Verify Installation
```bash
# Check if plugin is available
devex plugin list | grep desktop-mate

# List commands provided by the plugin
devex plugin info desktop-mate

# Show help for a command
devex plugin run desktop-mate configure --help

# Check MATE version
mate-about --version
```

## Usage

Run plugin commands with `devex plugin run desktop-mate <command> [value]`.

### Preview Settings

With `--dry-run`, a command changes nothing and prints no preview. Use `describe` to print the planned `gsettings` calls as JSON without changing anything. The calls are for reading: values with spaces or semicolons are not quoted, so don't paste them into a shell.

```bash
devex plugin run desktop-mate describe configure
devex plugin run desktop-mate describe configure-panel
```

### Desktop and Panel Configuration

`configure` and `configure-panel` take no options and apply fixed defaults. You cannot choose panel position, size, or layout.

- `configure` sets panel default layout, tooltips, and animations; `TraditionalOk` GTK and Marco themes, `mate` icon theme, and `Sans 10` font; Marco button layout (`menu:minimize,maximize,close`), click-to-focus, and auto-raise off; Caja list view with hidden files off; event sounds off; logout prompt on and session auto-save off; and background zoom/solid-color defaults.
- `configure-panel` enables panel tooltips, animations, and panel removal confirmation, disables the program list, and sets `org.mate.panel` `default-layout` to `default`.

```bash
# Apply default MATE desktop settings
devex plugin run desktop-mate configure

# Apply default MATE panel settings
devex plugin run desktop-mate configure-panel
```

### Wallpaper and Themes

- `set-background` takes a local image path (or `--wallpaper=<path>`) and sets `org.mate.background` `picture-filename`, `picture-options=zoom`, and `draw-background=true`.
- `apply-theme` takes a theme name (or `--theme=<name>`) and sets `org.mate.interface` `gtk-theme`, sets `icon-theme` if the name contains `icon`, and attempts to set `org.mate.Marco.general` `theme`.

```bash
# Set desktop wallpaper
devex plugin run desktop-mate set-background /path/to/wallpaper.jpg

# Apply a theme
devex plugin run desktop-mate apply-theme "TraditionalOk"
```

### Applets

`install-applets` does not install packages. It checks that `mate-panel` is present and prints a list of recommended applets (Clock, Window List, Notification Area, Volume Control, Network Manager, Weather Report) and where to manage them.

```bash
devex plugin run desktop-mate install-applets
```

### Backup and Restore

Backups are readable only by your user (`0600`, with `0700` for directories DevEx creates). An existing directory you pass keeps its permissions, and earlier DevEx backups in the directory are tightened to `0600` on the next backup.

`backup` dumps `/org/mate/` via `dconf dump` to `<dir>/mate-settings-<time>.conf` (pass a directory as the argument or with `--backup-dir=<dir>`). `restore` loads the file back into `/org/mate/` with `dconf load` (pass the file as the argument or with `--backup-file=<file>`). It asks you to type `y` before it changes anything, so run it in a terminal without `--non-interactive`.

```bash
# Create a backup in the default backup directory
devex plugin run desktop-mate backup

# Create a backup in a custom directory
devex plugin run desktop-mate backup /path/to/backup/directory

# Restore from a backup file
devex plugin run desktop-mate restore /path/to/mate-settings-2024-01-15.conf
```

## Supported Platforms

### Linux Distributions with MATE
- **Ubuntu MATE**: Official Ubuntu flavor with MATE
- **Linux Mint MATE**: MATE edition of Linux Mint
- **Debian**: MATE desktop environment packages
- **Fedora MATE Spin**: Fedora with MATE desktop
- **Arch Linux**: Community MATE packages
- **openSUSE**: MATE desktop pattern
- **Gentoo**: MATE desktop environment packages

### Version Compatibility
- **MATE 1.26+**: Full feature support with latest features
- **MATE 1.24+**: Complete feature support
- **MATE 1.20+**: Core features supported
- **Older Versions**: Basic functionality available

## Failure Behavior

Configure operations apply independent settings best-effort. A failed setting is
reported as a warning and the remaining settings still apply; the command
succeeds when at least one setting applied. When every write fails (for example
when the settings backend or schemas are unavailable), the command fails with
`<operation> applied no settings: all <n> writes failed: <first native error>`,
and the plugin exits with that native exit status.

This applies to `configure` and `configure-panel`.

## Troubleshooting

### Common Issues

#### Plugin Not Detected
```bash
# Check MATE session
echo $XDG_CURRENT_DESKTOP
echo $DESKTOP_SESSION

# Verify MATE processes
ps aux | grep mate
mate-about --version
```

#### Panel Configuration Issues
```bash
# Reset panels to default
dconf reset -f /org/mate/panel/

# Restart MATE panel
mate-panel --reset --replace &
```

#### Theme Not Applied
```bash
# Check theme installation
ls ~/.themes ~/.local/share/themes /usr/share/themes

# Verify theme configuration
gsettings get org.mate.interface gtk-theme
gsettings get org.mate.Marco.general theme

# Reset to default theme
gsettings reset org.mate.interface gtk-theme
```

#### Applet Problems
```bash
# Check applet installation
ls /usr/lib/mate-panel/ ~/.local/share/mate-panel/applets/

# Reset applet configuration
dconf reset -f /org/mate/panel/objects/
```

#### Window Manager Issues
```bash
# Check Marco configuration
ps aux | grep marco

# Reset Marco settings
dconf reset -f /org/mate/marco/

# Restart Marco
marco --replace &
```

## Plugin Architecture

### Command Structure
```
desktop-mate/
├── configure          # Apply default desktop settings
├── set-background     # Set desktop wallpaper
├── configure-panel    # Apply default panel settings
├── install-applets    # Print recommended applets and management instructions
├── apply-theme        # Apply GTK, optional icon, and Marco theme
├── backup             # Dump /org/mate/ to a .conf file
├── restore            # Load a .conf backup into /org/mate/
└── describe           # Print planned gsettings calls for configure or configure-panel
```

### Integration Points
- **dconf Database**: Configuration backup and restore (`/org/mate/`)
- **gsettings**: Desktop, panel, Marco, Caja, and theme settings

### Plugin Dependencies
```yaml
Required Commands:
  - gsettings
  - dconf
  - mate-panel
```

## Development

### Building the Plugin
```bash
cd packages/desktop-mate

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
type MATEPlugin struct {
    *sdk.BasePlugin
}

// Protocol v2 sdk.RequestHandler implementation
func (p *MATEPlugin) Info() sdk.PluginInfo
func (p *MATEPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error)
```

### Testing
```bash
# Run all plugin tests
go test ./...
```

### Contributing

We welcome contributions to improve MATE desktop support:

1. **Fork** the repository
2. **Create** a feature branch: `git checkout -b feat/mate-enhancement`
3. **Develop** following traditional desktop principles
4. **Test** across MATE versions and distributions
5. **Submit** a pull request

#### Development Guidelines
- Follow Go coding standards and project conventions
- Respect MATE's traditional desktop metaphor
- Test with various MATE versions and GTK versions
- Consider backward compatibility with older systems
- Maintain consistency with MATE's design principles

#### MATE-Specific Considerations
- MATE preserves GNOME 2 workflow and appearance
- Configuration uses dconf but maintains GNOME 2 structure
- Theme compatibility spans GTK2 and GTK3 applications
- Panel applets use the MATE panel applet API
- Consider both modern features and classic behavior

## License

This plugin is part of the DevEx project and is licensed under the [Apache License 2.0](https://github.com/jameswlane/devex/blob/main/LICENSE).

## Links

- **DevEx Project**: https://github.com/jameswlane/devex
- **Plugin Documentation**: https://docs.devex.sh/cli-reference/plugin
- **MATE Desktop**: https://mate-desktop.org/
- **Ubuntu MATE**: https://ubuntu-mate.org/
- **Issue Tracker**: https://github.com/jameswlane/devex/issues
- **Community Discussions**: https://github.com/jameswlane/devex/discussions
