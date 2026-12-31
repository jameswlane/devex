# DevEx Desktop XFCE Plugin

[![License](https://img.shields.io/github/license/jameswlane/devex)](https://github.com/jameswlane/devex/blob/main/LICENSE)
[![Plugin Version](https://img.shields.io/badge/plugin-v1.0.0-blue)](https://github.com/jameswlane/devex/tree/main/packages/desktop-xfce)
[![DevEx Compatibility](https://img.shields.io/badge/devex-compatible-green)](https://github.com/jameswlane/devex)

A DevEx plugin for configuring the XFCE desktop environment on Linux.

## Overview

This plugin applies default XFCE desktop, panel, and XFWM4 window manager settings, sets wallpapers and themes, and backs up or restores xfconf channels as XML.

## Features

- Apply a fixed set of XFCE desktop, panel, XFWM4 window manager, appearance, and keyboard layout settings via `xfconf-query`
- Set desktop wallpaper from a local image file across common monitor paths
- Apply a GTK theme, optional icon theme, and XFWM4 window manager theme
- Back up xfconf channels as XML and restore them
- Preview the `xfconf-query` changes for `configure`, `configure-panel`, and `configure-wm` with `describe`

## Installation

`devex setup` installs this plugin when it detects XFCE. To install it yourself:

```bash
devex plugin install desktop-xfce
```

### Prerequisites
- Linux system with XFCE desktop environment (4.12+ recommended, 4.16+ preferred)
- `xfconf-query` command-line tool
- `gdbus` (only needed when restoring backups that contain empty arrays)

### Verify Installation
```bash
# Check if plugin is available
devex plugin list | grep desktop-xfce

# List commands provided by the plugin
devex plugin info desktop-xfce

# Show help for a command
devex plugin run desktop-xfce configure --help

# Check XFCE version
xfce4-about --version
```

## Usage

Run plugin commands with `devex plugin run desktop-xfce <command> [value]`.

### Preview Settings

With `--dry-run`, a command changes nothing and prints no preview. Use `describe` to print the planned `xfconf-query` calls as JSON without changing anything. The calls are for reading: values with spaces or semicolons are not quoted, so don't paste them into a shell.

```bash
devex plugin run desktop-xfce describe configure
devex plugin run desktop-xfce describe configure-panel
devex plugin run desktop-xfce describe configure-wm
```

### Desktop, Panel, and Window Manager Configuration

`configure`, `configure-panel`, and `configure-wm` take no options and apply fixed defaults. You cannot choose panel position, size, transparency, or focus mode.

- `configure` sets desktop backdrop image/color style (`monitorVGA-1`), panel-1 size (32), length (100%), and autohide off, XFWM4 `Default` theme, button layout (`O|SHMC`), click-to-focus, and 250ms focus delay, `Adwaita` GTK and icon themes, `Sans 10` font, and `us` keyboard layout.
- `configure-panel` sets panel-1 position (`p=8;x=0;y=0`), size (32), length (100% with adjust), span-monitors off, autohide off, and background style 0.
- `configure-wm` sets XFWM4 `Default` theme, button layout (`O|SHMC`), click-to-focus, 250ms focus/raise delays, double-click time (400ms) and distance (5), window wrapping on, workspace wrapping off, and desktop zoom on.

```bash
# Apply default XFCE desktop settings
devex plugin run desktop-xfce configure

# Apply default XFCE panel settings
devex plugin run desktop-xfce configure-panel

# Apply default XFWM4 window manager settings
devex plugin run desktop-xfce configure-wm
```

### Wallpaper and Themes

- `set-background` takes a local image path (or `--wallpaper=<path>`) and tries to set `last-image` under `xfce4-desktop` for `monitor0`, `monitorVGA-1`, `monitorHDMI-1`, and `monitorDP-1` (workspace 0). It succeeds if at least one is set. It also tries to set `image-style=5` on `monitor0`.
- `apply-theme` takes a theme name (or `--theme=<name>`) and sets `xsettings` `/Net/ThemeName`, sets `/Net/IconThemeName` if the name contains `icon`, and attempts to set `xfwm4` `/general/theme`.

```bash
# Set desktop wallpaper
devex plugin run desktop-xfce set-background /path/to/wallpaper.jpg

# Apply a theme
devex plugin run desktop-xfce apply-theme "Adwaita-dark"
```

### Backup and Restore

Backups are readable only by your user (`0600`, with `0700` for directories DevEx creates). An existing directory you pass keeps its permissions, and earlier DevEx backups in the directory are tightened to `0600` on the next backup.

`backup` lists all channels with `xfconf-query -l`, reads their properties, and writes `<dir>/xfce-settings-<time>.xml` (pass a directory as the argument or with `--backup-dir=<dir>`). It warns about any channel or property it can't read and leaves it out. `restore` validates the XML and restores each property with `xfconf-query` or `gdbus` (pass the file as the argument or with `--backup-file=<file>`). It asks you to type `y` before it changes anything, so run it in a terminal without `--non-interactive`.

```bash
# Create a backup in the default backup directory
devex plugin run desktop-xfce backup

# Create a backup in a custom directory
devex plugin run desktop-xfce backup /path/to/backup-directory

# Restore from a backup file
devex plugin run desktop-xfce restore /path/to/backup/xfce-settings-2024-01-15.xml
```

## Supported Platforms

### Linux Distributions with XFCE
- **Xubuntu**: Official Ubuntu flavor with XFCE
- **Debian XFCE**: Lightweight Debian installation
- **Fedora XFCE**: Fedora Spin with XFCE desktop
- **Arch Linux**: Minimal XFCE installation
- **openSUSE**: XFCE desktop environment option
- **Manjaro XFCE**: User-friendly Arch-based distribution
- **MX Linux**: Debian-based with customized XFCE
- **Void Linux**: Minimalist distribution with XFCE option

### Version Compatibility
- **XFCE 4.18+**: Full feature support with latest APIs
- **XFCE 4.16+**: Complete feature support
- **XFCE 4.14+**: Core features supported
- **XFCE 4.12+**: Basic feature support (legacy)

## Failure Behavior

Configure operations apply independent settings best-effort. A failed setting is
reported as a warning and the remaining settings still apply; the command
succeeds when at least one setting applied. When every write fails (for example
when the settings backend or schemas are unavailable), the command fails with
`<operation> applied no settings: all <n> writes failed: <first native error>`,
and the plugin exits with that native exit status.

This applies to `configure`, `configure-panel` and `configure-wm`.

`backup` parses `xfconf-query -l` as upstream prints it: the first line is a
translated `Channels:` header and is skipped whatever its language, and the
indented channel names are trimmed. An unreadable channel or property is reported
and skipped; a successful backup must capture at least one property. Otherwise
no file is written. Each backup is a new file, so earlier ones are kept.

Backups are XML shaped like xfconf's own channel files:

```xml
<xfce-config format="devex-xfce-backup" version="2">
  <channel name="xfwm4">
    <property name="/general/theme" type="string" value="Default"></property>
    <property name="/general/workspace_names" type="array">
      <value type="string" value="Main"></value>
    </property>
  </channel>
</xfce-config>
```

Xfconf 4.20.0 prints identical plain and verbose property reads, without type
prefixes, including for arrays. The plugin recovers types and complete values
from native `xfce4/xfconf/xfce-perchannel-xml/<channel>.xml` files, searching
`XDG_CONFIG_HOME` (default `~/.config`) before `XDG_CONFIG_DIRS` (default
`/etc/xdg`). Nested properties, mixed types, embedded newlines and empty arrays
are preserved. Native XML reflects persisted settings, so its values must match
the live CLI read before its types are used. Array checks include the localized
header's item count and the exact rendered body, preserving embedded newlines.
Stale or unverifiable native values are skipped with a warning to let xfconfd
flush settings and retry; they are never silently saved in place of live values.
If native data is unavailable, compatible
`[type] value` reads remain supported; equal single-line reads are saved without
a type, and ambiguous multiline values are skipped with a warning.

The behavior follows the upstream [4.20.0 query implementation](https://github.com/xfce-mirror/xfconf/blob/xfconf-4.20.0/xfconf-query/main.c)
and [native XML backend](https://github.com/xfce-mirror/xfconf/blob/xfconf-4.20.0/xfconfd/xfconf-backend-perchannel-xml.c).

`restore` validates the whole file first (one leading UTF-8 byte order mark is
accepted) and rejects malformed XML, unsupported
formats or types, invalid channel or property names, duplicates and backups with
no properties. Each property is then set with
`xfconf-query -c <channel> -p <property> -n -t <type> -s <value>` (arrays pass
`-a` and one `-t`/`-s` pair per item, even for one item). Empty arrays use
`gdbus call --session` to invoke `org.xfce.Xfconf.SetProperty` with an empty
variant array (`<@av []>`); `gdbus` must be installed for these restores.
The upstream [D-Bus interface](https://github.com/xfce-mirror/xfconf/blob/xfconf-4.20.0/common/xfconf-dbus.xml.in)
and [value conversion](https://github.com/xfce-mirror/xfconf/blob/xfconf-4.20.0/common/xfconf-gvaluefuncs.c)
explicitly support this representation. Untyped values use
`xfconf-query -c <channel> -p <property> -s <value>`, which keeps the existing
property's type and fails if the property no longer exists. If a property fails,
the rest are still restored and the command fails, naming the failed properties.
Each backup and restore subprocess (`xfconf-query` or `gdbus`) has its own
30-second timeout, so large configurations are not limited by one shared
deadline. A timed-out subprocess, or interrupting the command, fails the whole
operation: backup writes no file and restore makes no further writes. Native errors include
nonempty stderr and retain their exit status.

## Troubleshooting

### Common Issues

#### Plugin Not Detected
```bash
# Check XFCE session
echo $XDG_CURRENT_DESKTOP
echo $XDG_SESSION_DESKTOP

# Verify XFCE components
ps aux | grep xfce
xfce4-about --version
```

#### Panel Configuration Issues
```bash
# Reset panel to defaults
xfce4-panel --quit
killall xfce4-panel
xfce4-panel &

# Check panel configuration
xfconf-query -c xfce4-panel -l

# Restart panel service
xfce4-panel --restart
```

#### Theme Not Applied
```bash
# Check theme installation
ls ~/.themes ~/.local/share/themes /usr/share/themes

# Verify theme settings
xfconf-query -c xsettings -p /Net/ThemeName
xfconf-query -c xfwm4 -p /general/theme

# Reset theme to default
xfconf-query -c xsettings -p /Net/ThemeName -r
```

#### Window Manager Issues
```bash
# Restart window manager
xfwm4 --replace &

# Check compositor status
xfconf-query -c xfwm4 -p /general/use_compositing

# Reset window manager settings
xfconf-query -c xfwm4 -r
```

### Recovery Procedures
```bash
# Reset XFCE configuration
mv ~/.config/xfce4 ~/.config/xfce4.backup
xfce4-session-logout --logout

# Reset specific component
xfconf-query -c xfce4-panel -r
xfconf-query -c xfwm4 -r

# Safe mode restart (from TTY)
startx /usr/bin/xfce4-session
```

## Plugin Architecture

### Command Structure
```
desktop-xfce/
├── configure          # Apply default desktop settings
├── set-background     # Set desktop wallpaper
├── configure-panel    # Apply default panel settings
├── configure-wm       # Apply default XFWM4 window manager settings
├── apply-theme        # Apply GTK, optional icon, and XFWM4 theme
├── backup             # Export all xfconf channels to an XML file
├── restore            # Validate and restore an XML backup via xfconf-query/gdbus
└── describe           # Print planned xfconf-query calls for configure, configure-panel, or configure-wm
```

### Integration Points
- **xfconf-query**: Setting, listing, backing up, and restoring xfconf properties
- **gdbus**: Restoring empty array properties via `org.xfce.Xfconf.SetProperty`

### Plugin Dependencies
```yaml
Required Commands:
  - xfconf-query

Optional Commands:
  - gdbus
```

## Development

### Building the Plugin
```bash
cd packages/desktop-xfce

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
type XFCEPlugin struct {
    *sdk.BasePlugin
}

// Protocol v2 sdk.RequestHandler implementation
func (p *XFCEPlugin) Info() sdk.PluginInfo
func (p *XFCEPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error)
```

### Testing
```bash
# Run all plugin tests
go test ./...
```

### Contributing

We welcome contributions to improve XFCE desktop support:

1. **Fork** the repository
2. **Create** a feature branch: `git checkout -b feat/xfce-enhancement`
3. **Develop** with XFCE principles in mind
4. **Test** across XFCE versions and distributions
5. **Submit** a pull request

#### Development Guidelines
- Follow Go coding standards and project conventions
- Respect XFCE's modular architecture and configuration system
- Test with different XFCE versions and panel configurations
- Consider resource usage and performance impact
- Handle xfconf changes gracefully

#### XFCE-Specific Considerations
- XFCE components can be used independently
- Configuration changes require careful xfconf handling
- Panel plugins have version-specific APIs
- Theme compatibility varies across XFCE versions
- Consider impact on system resource usage

## License

This plugin is part of the DevEx project and is licensed under the [Apache License 2.0](https://github.com/jameswlane/devex/blob/main/LICENSE).

## Links

- **DevEx Project**: https://github.com/jameswlane/devex
- **Plugin Documentation**: https://docs.devex.sh/cli-reference/plugin
- **XFCE Project**: https://xfce.org/
- **XFCE Documentation**: https://docs.xfce.org/
- **XFCE Panel Plugins**: https://docs.xfce.org/xfce/xfce4-panel/plugins
- **Issue Tracker**: https://github.com/jameswlane/devex/issues
- **Community Discussions**: https://github.com/jameswlane/devex/discussions
