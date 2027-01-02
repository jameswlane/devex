# DevEx Desktop Pantheon Plugin

[![License](https://img.shields.io/github/license/jameswlane/devex)](https://github.com/jameswlane/devex/blob/main/LICENSE)
[![Plugin Version](https://img.shields.io/badge/plugin-v1.0.0-blue)](https://github.com/jameswlane/devex/tree/main/packages/desktop-pantheon)
[![DevEx Compatibility](https://img.shields.io/badge/devex-compatible-green)](https://github.com/jameswlane/devex)

A DevEx plugin for configuring the Pantheon desktop environment on Linux.

## Overview

This plugin applies default Pantheon desktop, Plank dock, and Wingpanel settings, sets wallpapers and themes, and backs up or restores Pantheon dconf settings.

## Features

- Apply a fixed set of Pantheon interface, Plank dock, window manager, elementary Files, sound, privacy, and session settings via `gsettings`
- Apply default Plank dock and Wingpanel top panel settings
- Set desktop wallpaper (light and dark URIs) from a local image file
- Apply a GTK theme, optional icon theme, and elementary cursor theme
- Back up and restore `/org/gnome/desktop/`, `/io/elementary/`, and `/net/launchpad/plank/` via `dconf`
- Preview the `gsettings` changes for `configure`, `configure-dock`, and `configure-wingpanel` with `describe`

## Installation

`devex setup` installs this plugin when it detects Pantheon on a supported distribution (`elementary`, `ubuntu`, or `debian`, including derivatives). To install it yourself:

```bash
devex plugin install desktop-pantheon
```

### Prerequisites
- Linux system with Pantheon desktop environment (elementary OS 6+ recommended)
- `gsettings` command-line tool
- `dconf` configuration database
- Plank and Wingpanel schemas for `configure-dock` and `configure-wingpanel`

### Verify Installation
```bash
# Check if plugin is available
devex plugin list | grep desktop-pantheon

# List commands provided by the plugin
devex plugin info desktop-pantheon

# Show help for a command
devex plugin run desktop-pantheon configure --help

# Check elementary OS version
lsb_release -a | grep elementary
```

## Usage

Run plugin commands with `devex plugin run desktop-pantheon <command> [value]`.

### Preview Settings

With `--dry-run`, a command changes nothing and prints no preview. Use `describe` to print the planned `gsettings` calls as JSON without changing anything. The calls are for reading: values with spaces or semicolons are not quoted, so don't paste them into a shell.

```bash
devex plugin run desktop-pantheon describe configure
devex plugin run desktop-pantheon describe configure-dock
devex plugin run desktop-pantheon describe configure-wingpanel
```

### Desktop, Dock, and Wingpanel Configuration

`configure`, `configure-dock`, and `configure-wingpanel` take no options and apply fixed defaults. You cannot choose dock position, icon size, or panel transparency.

- `configure` sets `elementary` GTK, icon, and cursor themes; `Open Sans` and `Roboto Mono` fonts; disables desktop icons and sets background zoom; sets Plank dock defaults (bottom, center, 48px, intelligent hide, `Gtk+` theme); window manager button layout (`close:maximize`), titlebar font, and click-to-focus; elementary Files list view and 200px sidebar; event sounds on; recent files privacy (30 days); and session idle delay (300s).
- `configure-dock` sets Plank dock defaults (`theme=Gtk+`, `icon-size=48`, `hide-mode=intelligent`, `position=bottom`, `alignment=center`, `items-alignment=center`, `show-dock-item=false`, `lock-items=false`, `pinned-only=false`).
- `configure-wingpanel` enables Wingpanel transparency, sets the datetime format to `%A, %B %e %H:%M`, hides seconds, and shows the weekday.

```bash
# Apply default Pantheon desktop settings
devex plugin run desktop-pantheon configure

# Apply default Plank dock settings
devex plugin run desktop-pantheon configure-dock

# Apply default Wingpanel top panel settings
devex plugin run desktop-pantheon configure-wingpanel
```

### Wallpaper and Themes

- `set-background` takes a local image path (or `--wallpaper=<path>`) and sets `org.gnome.desktop.background` `picture-uri`, `picture-uri-dark`, and `picture-options=zoom`.
- `apply-theme` takes a theme name (or `--theme=<name>`) and sets `org.gnome.desktop.interface` `gtk-theme`. If the name contains `icon`, it also sets `icon-theme`. If the name contains `elementary`, it also sets `cursor-theme` to `elementary`.

```bash
# Set desktop wallpaper
devex plugin run desktop-pantheon set-background /path/to/wallpaper.jpg

# Apply a theme
devex plugin run desktop-pantheon apply-theme "elementary"
```

### Backup and Restore

Backups are readable only by your user (`0600`, with `0700` for directories DevEx creates). An existing directory you pass keeps its permissions, and earlier DevEx backups in the directory are tightened to `0600` on the next backup.

`backup` dumps `/org/gnome/desktop/`, `/io/elementary/`, and `/net/launchpad/plank/` into `<dir>/pantheon-settings-<time>.conf` (pass a directory as the argument or with `--backup-dir=<dir>`). `restore` validates the backup sections and loads each schema with `dconf load` (pass the file as the argument or with `--backup-file=<file>`). It asks you to type `y` before it changes anything, so run it in a terminal without `--non-interactive`.

```bash
# Create a backup in the default backup directory
devex plugin run desktop-pantheon backup

# Create a backup in a custom directory
devex plugin run desktop-pantheon backup /path/to/backup/directory

# Restore from a backup file
devex plugin run desktop-pantheon restore /path/to/pantheon-settings-2024-01-15.conf
```

## Supported Platforms

### Primary Platform
- **elementary OS 6+**: Native Pantheon experience (highly recommended)
- **elementary OS 5.1+**: Full compatibility with minor feature differences
- **elementary OS Hera/Juno**: Basic functionality with legacy features

### Other Distributions
- **Ubuntu**: Pantheon packages available via PPA (limited functionality)
- **Arch Linux**: Community Pantheon packages (experimental)
- **Debian**: Limited Pantheon package availability

### Version Compatibility
- **Pantheon 6+**: Full feature support with latest design updates
- **Pantheon 5+**: Core features supported
- **Older Versions**: Basic functionality only

## Failure Behavior

Configure operations apply independent settings best-effort. A failed setting is
reported as a warning and the remaining settings still apply; the command
succeeds when at least one setting applied. When every write fails (for example
when the settings backend or schemas are unavailable), the command fails with
`<operation> applied no settings: all <n> writes failed: <first native error>`,
and the plugin exits with that native exit status.

This applies to `configure`, `configure-dock` and `configure-wingpanel`. When
every dock or Wingpanel write fails, the error also suggests that Plank or the
Wingpanel schemas may be missing.

`backup` dumps `/org/gnome/desktop/`, `/io/elementary/` and `/net/launchpad/plank/`
into one file, each under a `# Schema: <dir>` header. A schema that cannot be
dumped is reported and omitted; when none can be dumped, no file is written and
the command fails.

`restore` loads each non-empty section with `dconf load <dir>`, passing the
section on stdin. It rejects, before loading anything, a backup that is empty,
has settings before the first header, names a directory it did not back up,
repeats a schema, or has a section that does not start with a `[group]` line.
If a schema fails to load, the remaining schemas are still loaded and the command
fails, naming the failed schemas.

## Troubleshooting

### Common Issues

#### Plugin Not Detected
```bash
# Check Pantheon session
echo $XDG_CURRENT_DESKTOP
echo $DESKTOP_SESSION

# Verify Pantheon components
ps aux | grep gala
ps aux | grep plank
ps aux | grep wingpanel
```

#### Dock (Plank) Issues
```bash
# Reset Plank configuration
rm -rf ~/.config/plank/
plank --preferences

# Restart Plank dock
killall plank && plank &
```

#### Panel (Wingpanel) Problems
```bash
# Check Wingpanel process
ps aux | grep wingpanel

# Restart Wingpanel
killall wingpanel && wingpanel &

# Check indicator plugins
ls /usr/lib/x86_64-linux-gnu/wingpanel/
```

#### Window Manager (Gala) Issues
```bash
# Check Gala configuration
gsettings list-recursively org.pantheon.desktop.gala

# Reset Gala settings
dconf reset -f /org/pantheon/desktop/gala/

# Restart Gala (will restart session)
killall gala && gala &
```

#### Elementary Applications
```bash
# Check elementary app versions
dpkg -l | grep elementary

# Reset application preferences
rm ~/.config/io.elementary.*

# Check for missing dependencies
apt list --installed | grep elementary
```

## Plugin Architecture

### Command Structure
```
desktop-pantheon/
├── configure            # Apply default desktop settings
├── set-background       # Set desktop wallpaper
├── configure-dock       # Apply default Plank dock settings
├── configure-wingpanel  # Apply default Wingpanel top panel settings
├── apply-theme          # Apply GTK, optional icon, and elementary cursor theme
├── backup               # Dump Pantheon dconf schemas to a .conf file
├── restore              # Validate and load a .conf backup into dconf
└── describe             # Print planned gsettings calls for configure, configure-dock, or configure-wingpanel
```

### Integration Points
- **gsettings**: Desktop, Plank dock, Wingpanel, and theme settings
- **dconf**: Backup and restore of `/org/gnome/desktop/`, `/io/elementary/`, and `/net/launchpad/plank/`

### Plugin Dependencies
```yaml
Required Commands:
  - gsettings
  - dconf
```

## Development

### Building the Plugin
```bash
cd packages/desktop-pantheon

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
type PantheonPlugin struct {
    *sdk.BasePlugin
}

// Protocol v2 sdk.RequestHandler implementation
func (p *PantheonPlugin) Info() sdk.PluginInfo
func (p *PantheonPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error)
```

### Testing
```bash
# Run all plugin tests
go test ./...
```

### Contributing

We welcome contributions to improve Pantheon desktop support:

1. **Fork** the repository
2. **Create** a feature branch: `git checkout -b feat/pantheon-enhancement`
3. **Develop** following elementary design principles
4. **Test** on elementary OS systems
5. **Submit** a pull request

#### Development Guidelines
- Follow Go coding standards and project conventions
- Respect elementary's Human Interface Guidelines
- Test primarily on elementary OS
- Consider elementary OS version compatibility
- Focus on simplicity and user experience

#### Pantheon-Specific Considerations
- Pantheon emphasizes simplicity and elegance
- Configuration should maintain elementary's design philosophy
- Test with elementary OS applications for full integration
- Consider the macOS-inspired workflow patterns
- Respect elementary's opinionated design decisions

## License

This plugin is part of the DevEx project and is licensed under the [Apache License 2.0](https://github.com/jameswlane/devex/blob/main/LICENSE).

## Links

- **DevEx Project**: https://github.com/jameswlane/devex
- **Plugin Documentation**: https://docs.devex.sh/cli-reference/plugin
- **elementary OS**: https://elementary.io/
- **Pantheon Desktop**: https://github.com/elementary
- **elementary Developer Documentation**: https://docs.elementary.io/
- **Issue Tracker**: https://github.com/jameswlane/devex/issues
- **Community Discussions**: https://github.com/jameswlane/devex/discussions
