# DevEx Desktop Cinnamon Plugin

[![License](https://img.shields.io/github/license/jameswlane/devex)](https://github.com/jameswlane/devex/blob/main/LICENSE)
[![Plugin Version](https://img.shields.io/badge/plugin-v1.0.0-blue)](https://github.com/jameswlane/devex/tree/main/packages/desktop-cinnamon)
[![DevEx Compatibility](https://img.shields.io/badge/devex-compatible-green)](https://github.com/jameswlane/devex)

A DevEx plugin for configuring the Cinnamon desktop environment on Linux.

## Overview

This plugin applies default Cinnamon desktop and panel settings, sets wallpapers and themes, prints applet recommendations, and backs up or restores Cinnamon dconf settings.

## Features

- Apply a fixed set of Cinnamon panel, clock, window manager, theme, and sound settings via `gsettings`
- Set desktop wallpaper from a local image file
- Apply a GTK theme, optional icon theme, and Cinnamon theme
- Print a list of recommended Cinnamon applets and where to install them
- Back up and restore `/org/cinnamon/` via `dconf`
- Preview the `gsettings` changes for `configure` and `configure-panel` with `describe`

## Installation

`devex setup` installs this plugin when it detects Cinnamon on a supported distribution (`mint`, `debian`, `ubuntu`, `fedora`, or `arch`, including derivatives). To install it yourself:

```bash
devex plugin install desktop-cinnamon
```

### Prerequisites
- Linux system with Cinnamon desktop environment
- `gsettings` command-line tool
- `dconf` configuration system
- `cinnamon` (for `install-applets`)

### Verify Installation
```bash
# Check if plugin is available
devex plugin list | grep desktop-cinnamon

# List commands provided by the plugin
devex plugin info desktop-cinnamon

# Show help for a command
devex plugin run desktop-cinnamon configure --help
```

## Usage

Run plugin commands with `devex plugin run desktop-cinnamon <command> [value]`.

### Preview Settings

With `--dry-run`, a command changes nothing and prints no preview. Use `describe` to print the planned `gsettings` calls as JSON without changing anything. The calls are for reading: values with spaces or semicolons are not quoted, so don't paste them into a shell.

```bash
devex plugin run desktop-cinnamon describe configure
devex plugin run desktop-cinnamon describe configure-panel
```

### Desktop and Panel Configuration

`configure` and `configure-panel` take no options and apply fixed defaults. You cannot choose panel position, size, or transparency.

- `configure` sets panel height to 32 and zone text sizes to 0, clock date on (seconds off), window button layout (`close,minimize,maximize:menu`) and `Sans Bold 10` titlebar font, `cinnamon` shell theme, `Mint-Y` GTK and icon themes, and disables event sounds.
- `configure-panel` sets panel height to 32, disables panel edit mode and autohide, and sets panel zone icon sizes to 24px across left, center, and right zones.

```bash
# Apply default Cinnamon desktop settings
devex plugin run desktop-cinnamon configure

# Apply default Cinnamon panel settings
devex plugin run desktop-cinnamon configure-panel
```

### Wallpaper and Themes

- `set-background` takes a local image path (or `--wallpaper=<path>`) and sets `org.cinnamon.desktop.background` `picture-uri` and `picture-options=zoom`.
- `apply-theme` takes a theme name (or `--theme=<name>`) and sets `org.cinnamon.desktop.interface` `gtk-theme`, sets `icon-theme` if the name contains `icon`, and attempts to set `org.cinnamon.theme` `name`.

```bash
# Set desktop wallpaper
devex plugin run desktop-cinnamon set-background /path/to/wallpaper.jpg

# Apply a theme
devex plugin run desktop-cinnamon apply-theme "Mint-Y-Dark"
```

### Applets

`install-applets` does not install packages. It checks that `cinnamon` is present and prints a list of recommended applets (`weather@mockturtl`, `system-monitor@pixunil`, `calendar@cinnamon.org`, `download-and-upload-speed@cardsurf`) and where to install them via System Settings or Cinnamon Spices.

```bash
devex plugin run desktop-cinnamon install-applets
```

### Backup and Restore

Backups are readable only by your user (`0600`, with `0700` for directories DevEx creates). An existing directory you pass keeps its permissions, and earlier DevEx backups in the directory are tightened to `0600` on the next backup.

`backup` dumps `/org/cinnamon/` via `dconf dump` to `<dir>/cinnamon-settings-<time>.conf` (pass a directory as the argument or with `--backup-dir=<dir>`). `restore` loads the file back into `/org/cinnamon/` with `dconf load` (pass the file as the argument or with `--backup-file=<file>`). It asks you to type `y` before it changes anything, so run it in a terminal without `--non-interactive`.

```bash
# Create a backup in the default backup directory
devex plugin run desktop-cinnamon backup

# Create a backup in a custom directory
devex plugin run desktop-cinnamon backup /path/to/backup/directory

# Restore from a backup file
devex plugin run desktop-cinnamon restore /path/to/cinnamon-settings-2024-01-15.conf
```

## Supported Platforms

### Linux Distributions with Cinnamon
- **Linux Mint**: Native Cinnamon experience (recommended)
- **Debian**: Cinnamon desktop environment
- **Ubuntu**: Community Cinnamon packages
- **Fedora**: Cinnamon Spin available
- **Arch Linux**: Community Cinnamon packages
- **openSUSE**: Cinnamon pattern available
- **Manjaro**: Cinnamon edition

### Version Compatibility
- **Cinnamon 5.0+**: Full feature support
- **Cinnamon 4.8+**: Most features supported
- **Cinnamon 4.6+**: Core features supported
- **Older Versions**: Limited compatibility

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
# Check Cinnamon session
echo $XDG_CURRENT_DESKTOP
echo $DESKTOP_SESSION

# Verify Cinnamon processes
ps aux | grep cinnamon

# Check required tools
which gsettings dconf cinnamon-settings
```

#### Panel Configuration Issues
```bash
# Reset panel to defaults
dconf reset -f /org/cinnamon/panels/

# Restart Cinnamon (in-place)
cinnamon --replace &

# Full Cinnamon restart
pkill cinnamon-session && cinnamon-session &
```

#### Theme Not Applied
```bash
# Check theme directories
ls ~/.themes ~/.local/share/themes /usr/share/themes

# Verify theme compatibility
cinnamon --version
gsettings get org.cinnamon.theme name

# Reset theme to default
gsettings reset org.cinnamon.theme name
```

#### Applets Not Loading
```bash
# Check applet installation
ls ~/.local/share/cinnamon/applets/
ls /usr/share/cinnamon/applets/

# Reset applet configuration
dconf reset -f /org/cinnamon/enabled-applets/

# Reload Cinnamon configuration
cinnamon-settings applets
```

### Recovery Procedures
```bash
# Safe mode boot (add to grub)
# cinnamon-session-cinnamon2d

# Back up current settings before major changes
devex plugin run desktop-cinnamon backup

# Reset all Cinnamon settings
dconf reset -f /org/cinnamon/
```

## Plugin Architecture

### Command Structure
```
desktop-cinnamon/
├── configure          # Apply default desktop settings
├── set-background     # Set desktop wallpaper
├── configure-panel    # Apply default panel settings
├── install-applets    # Print recommended applets and install instructions
├── apply-theme        # Apply GTK, optional icon, and Cinnamon theme
├── backup             # Dump /org/cinnamon/ to a .conf file
├── restore            # Load a .conf backup into /org/cinnamon/
└── describe           # Print planned gsettings calls for configure or configure-panel
```

### Integration Points
- **dconf Database**: Configuration backup and restore (`/org/cinnamon/`)
- **gsettings**: Desktop, panel, window manager, and theme settings

### Plugin Dependencies
```yaml
Required Commands:
  - gsettings
  - dconf
  - cinnamon
```

## Development

### Building the Plugin
```bash
cd packages/desktop-cinnamon

# Build plugin binary
task build

# Run tests
task test

# Install locally
task install:local

# Lint code
task lint
```

### Plugin API
```go
type CinnamonPlugin struct {
    *sdk.BasePlugin
}

// Protocol v2 sdk.RequestHandler implementation
func (p *CinnamonPlugin) Info() sdk.PluginInfo
func (p *CinnamonPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error)
```

### Testing
```bash
# Run all plugin tests
go test ./...
```

### Contributing

We welcome contributions to enhance Cinnamon desktop support:

1. **Fork** the repository
2. **Create** a feature branch: `git checkout -b feat/cinnamon-enhancement`
3. **Develop** with comprehensive tests
4. **Test** on multiple Cinnamon versions
5. **Submit** a pull request

#### Development Guidelines
- Follow Go coding standards and project conventions
- Add thorough tests for new functionality  
- Update documentation for user-visible changes
- Test across different Cinnamon versions
- Handle errors gracefully with informative messages

#### Cinnamon-Specific Considerations
- Respect Cinnamon's traditional desktop metaphor
- Test with various Linux Mint versions
- Consider compatibility with older Cinnamon versions
- Test applet and theme compatibility
- Validate Spices integration functionality

## License

This plugin is part of the DevEx project and is licensed under the [Apache License 2.0](https://github.com/jameswlane/devex/blob/main/LICENSE).

## Links

- **DevEx Project**: https://github.com/jameswlane/devex
- **Plugin Documentation**: https://docs.devex.sh/cli-reference/plugin
- **Cinnamon Desktop**: https://cinnamon-spices.linuxmint.com/
- **Linux Mint**: https://linuxmint.com/
- **Issue Tracker**: https://github.com/jameswlane/devex/issues
- **Community Discussions**: https://github.com/jameswlane/devex/discussions
