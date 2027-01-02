# DevEx Desktop Budgie Plugin

[![License](https://img.shields.io/github/license/jameswlane/devex)](https://github.com/jameswlane/devex/blob/main/LICENSE)
[![Plugin Version](https://img.shields.io/badge/plugin-v1.0.0-blue)](https://github.com/jameswlane/devex/tree/main/packages/desktop-budgie)
[![DevEx Compatibility](https://img.shields.io/badge/devex-compatible-green)](https://github.com/jameswlane/devex)

A DevEx plugin for configuring the Budgie desktop environment on Linux.

## Overview

This plugin applies default Budgie desktop and panel settings, sets wallpapers and themes, prints applet recommendations, and backs up or restores Budgie panel dconf settings.

## Features

- Apply a fixed set of Budgie desktop, panel, window manager, theme, sound, and Raven sidebar settings via `gsettings`
- Set desktop wallpaper (light and dark URIs) from a local image file
- Apply a GTK theme, optional icon theme, and Budgie panel dark/light mode
- Print a list of recommended Budgie applets and where to manage them
- Back up and restore `/com/solus-project/budgie-panel/` via `dconf`
- Preview the `gsettings` changes for `configure` and `configure-panel` with `describe`

## Installation

`devex setup` installs this plugin when it detects Budgie on a supported distribution (`ubuntu`, `debian`, `solus`, `arch`, or `fedora`, including derivatives). To install it yourself:

```bash
devex plugin install desktop-budgie
```

### Prerequisites
- Linux system with Budgie desktop environment
- `gsettings` command-line tool
- `dconf` configuration system
- `budgie-panel` (for `install-applets`)

### Verify Installation
```bash
# Check if plugin is available
devex plugin list | grep desktop-budgie

# List commands provided by the plugin
devex plugin info desktop-budgie

# Show help for a command
devex plugin run desktop-budgie configure --help
```

## Usage

Run plugin commands with `devex plugin run desktop-budgie <command> [value]`.

### Preview Settings

With `--dry-run`, a command changes nothing and prints no preview. Use `describe` to print the planned `gsettings` calls as JSON without changing anything. The calls are for reading: values with spaces or semicolons are not quoted, so don't paste them into a shell.

```bash
devex plugin run desktop-budgie describe configure
devex plugin run desktop-budgie describe configure-panel
```

### Desktop and Panel Configuration

`configure` and `configure-panel` take no options and apply fixed defaults. You cannot choose panel position, size, or transparency.

- `configure` sets Budgie panel dark and built-in theme, clock date (no seconds) and battery percentage, window button layout (`appmenu:minimize,maximize,close`) and system titlebar font, `Arc-Dark` GTK theme, `Arc` icon theme, `Adwaita` cursor theme, disables event sounds, and enables Raven power strip, calendar, and sound output widgets.
- `configure-panel` sets `dark-theme` and `builtin-theme` to `true` and `migration-level` to `1` on `com.solus-project.budgie-panel`.

```bash
# Apply default Budgie desktop settings
devex plugin run desktop-budgie configure

# Apply default Budgie panel settings
devex plugin run desktop-budgie configure-panel
```

### Wallpaper and Themes

- `set-background` takes a local image path (or `--wallpaper=<path>`) and sets `picture-uri`, `picture-uri-dark`, and `picture-options=zoom` under `org.gnome.desktop.background`.
- `apply-theme` takes a theme name (or `--theme=<name>`) and sets `org.gnome.desktop.interface` `gtk-theme`. If the name contains `icon`, it also sets `icon-theme`. It enables `com.solus-project.budgie-panel` `dark-theme` when the name contains `dark` and disables it otherwise.

```bash
# Set desktop wallpaper
devex plugin run desktop-budgie set-background /path/to/wallpaper.jpg

# Apply a theme
devex plugin run desktop-budgie apply-theme "Arc-Dark"
```

### Applets

`install-applets` does not install packages. It checks that `budgie-panel` is present and prints a list of recommended applets (WeatherShow, Workspace Switcher, Night Light, Applications Menu, System Tray) along with instructions for adding them.

```bash
devex plugin run desktop-budgie install-applets
```

### Backup and Restore

Backups are readable only by your user (`0600`, with `0700` for directories DevEx creates). An existing directory you pass keeps its permissions, and earlier DevEx backups in the directory are tightened to `0600` on the next backup.

`backup` dumps only `/com/solus-project/budgie-panel/` via `dconf dump` to `<dir>/budgie-settings-<time>.conf` (pass a directory as the argument or with `--backup-dir=<dir>`). `restore` loads the file back into `/com/solus-project/budgie-panel/` with `dconf load` (pass the file as the argument or with `--backup-file=<file>`). It asks you to type `y` before it changes anything, so run it in a terminal without `--non-interactive`.

```bash
# Create a backup in the default backup directory
devex plugin run desktop-budgie backup

# Create a backup in a custom directory
devex plugin run desktop-budgie backup /path/to/backup/directory

# Restore from a backup file
devex plugin run desktop-budgie restore /path/to/budgie-settings-2024-01-15.conf
```

## Supported Platforms

### Linux Distributions with Budgie
- **Solus**: Native Budgie experience (recommended)
- **Ubuntu Budgie**: Official Ubuntu flavor
- **Arch Linux**: Community Budgie packages
- **Fedora**: Budgie spin available
- **openSUSE**: Budgie desktop pattern
- **Debian**: Budgie packages in repository

### Version Compatibility
- **Budgie 10.5+**: Full feature support
- **Budgie 10.4**: Core features supported
- **Budgie 10.3**: Limited compatibility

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

#### Plugin Not Recognized
```bash
# Check if Budgie is running
echo $XDG_CURRENT_DESKTOP

# Verify Budgie processes
ps aux | grep budgie

# Check for required commands
which gsettings dconf
```

#### Panel Configuration Fails
```bash
# Reset panel to default
dconf reset -f /com/solus-project/budgie-panel/

# Restart Budgie panel
nohup budgie-panel --replace &
```

#### Theme Not Applied
```bash
# Check theme installation
ls ~/.themes ~/.local/share/themes /usr/share/themes

# Verify GTK theme compatibility
gsettings get org.gnome.desktop.interface gtk-theme
```

#### Applets Not Loading
```bash
# Check applet directory
ls /usr/lib/budgie-desktop/plugins/

# Reset applet configuration
dconf reset -f /com/solus-project/budgie-panel/applets/
```

## Plugin Architecture

### Command Structure
```
desktop-budgie/
├── configure          # Apply default desktop settings
├── set-background     # Set desktop wallpaper
├── configure-panel    # Apply default panel settings
├── install-applets    # Print recommended applets and install instructions
├── apply-theme        # Apply GTK, optional icon, and panel dark/light theme
├── backup             # Dump /com/solus-project/budgie-panel/ to a .conf file
├── restore            # Load a .conf backup into /com/solus-project/budgie-panel/
└── describe           # Print planned gsettings calls for configure or configure-panel
```

### Integration Points
- **dconf Database**: Panel backup and restore (`/com/solus-project/budgie-panel/`)
- **gsettings**: Desktop, panel, theme, and Raven settings

### Plugin Dependencies
```yaml
Required Commands:
  - gsettings
  - dconf
  - budgie-panel
```

## Development

### Building the Plugin
```bash
cd packages/desktop-budgie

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
type BudgiePlugin struct {
    *sdk.BasePlugin
}

// Protocol v2 sdk.RequestHandler implementation
func (p *BudgiePlugin) Info() sdk.PluginInfo
func (p *BudgiePlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error)
```

### Testing
```bash
# Run all plugin tests
go test ./...
```

### Contributing

We welcome contributions to improve Budgie desktop support:

1. **Fork** the repository
2. **Create** a feature branch: `git checkout -b feat/budgie-enhancement`
3. **Implement** your changes with tests
4. **Test** thoroughly on Budgie systems
5. **Submit** a pull request

#### Development Guidelines
- Follow Go coding standards and conventions
- Add comprehensive tests for new features
- Update documentation for user-facing changes
- Test on multiple Budgie versions when possible
- Use proper error handling and user feedback

#### Budgie-Specific Considerations
- Respect Budgie's design philosophy of elegance and simplicity
- Test applet compatibility across Budgie versions
- Consider performance impact on older hardware
- Maintain compatibility with Solus-specific enhancements

## License

This plugin is part of the DevEx project and is licensed under the [Apache License 2.0](https://github.com/jameswlane/devex/blob/main/LICENSE).

## Links

- **DevEx Project**: https://github.com/jameswlane/devex
- **Plugin Documentation**: https://docs.devex.sh/cli-reference/plugin
- **Budgie Desktop**: https://buddiesofbudgie.org/
- **Solus Project**: https://getsol.us/
- **Issue Tracker**: https://github.com/jameswlane/devex/issues
- **Community Discussions**: https://github.com/jameswlane/devex/discussions
