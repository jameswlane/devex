# DevEx Desktop GNOME Plugin

[![License](https://img.shields.io/github/license/jameswlane/devex)](https://github.com/jameswlane/devex/blob/main/LICENSE)
[![Plugin Version](https://img.shields.io/badge/plugin-v1.0.0-blue)](https://github.com/jameswlane/devex/tree/main/packages/desktop-gnome)
[![DevEx Compatibility](https://img.shields.io/badge/devex-compatible-green)](https://github.com/jameswlane/devex)

A DevEx plugin for configuring the GNOME desktop environment on Linux.

## Overview

This plugin applies default GNOME desktop, Dash-to-Dock, and font settings, sets wallpapers and themes, installs declared GNOME Shell extensions and development font packages, lists installed themes and backups, and backs up or restores dconf settings.

## Features

- Apply a fixed set of GNOME desktop, Dash-to-Dock, and font settings via `gsettings`
- Set desktop wallpaper (light and dark URIs) from a local image file
- Install and enable declared GNOME Shell extensions from a JSON manifest after plan preview
- Apply a GTK theme, optional icon theme, and GNOME Shell theme, and list installed themes
- Install distribution font packages (system scope) and configure GNOME font preferences
- Back up, restore, and list full dconf (`/`) backups
- Preview exact `configure`, `install-extensions`, and `install-fonts` commands as JSON with `describe`

## Installation

`devex setup` installs this plugin when it detects GNOME. To install it yourself:

```bash
devex plugin install desktop-gnome
```

### Prerequisites
- Linux system with GNOME desktop environment (3.38+ recommended)
- `gsettings` command-line tool
- `dconf` configuration database
- `gnome-extensions` and `gdbus` (for `install-extensions`)

### Verify Installation
```bash
# Check if plugin is available
devex plugin list | grep desktop-gnome

# List commands provided by the plugin
devex plugin info desktop-gnome

# Show help for a command
devex plugin run desktop-gnome configure --help

# Check GNOME version
gnome-shell --version
```

## Usage

Run plugin commands with `devex plugin run desktop-gnome <command> [value] [--flag=value]`.

### Preview Settings

With `--dry-run`, a command that changes settings does nothing and prints no preview. `install-extensions --dry-run` is the exception: it lists each file it would save and each command it would run, and refuses an `--expected-plan` that is out of date. Use `describe` to print exact planned commands as JSON without changing anything:

```bash
devex plugin run desktop-gnome describe
devex plugin run desktop-gnome describe configure
devex plugin run desktop-gnome describe install-fonts
```

### Desktop and Dock Configuration

`configure` and `configure-dock` take no options (except `--expected-plan=HASH` on `configure`) and apply fixed defaults. You cannot choose dock position, icon size, or focus mode.

- `configure` sets window button layout (`close,minimize,maximize:appmenu`), enables hot corners, weekday clock, touchpad natural scroll and tap-to-click, battery percentage, locate pointer, and `prefer-dark` color scheme.
- `configure-dock` sets Dash-to-Dock defaults (`dock-position=BOTTOM`, `dash-max-icon-size=48`, `click-action=minimize`, `show-trash=true`, `show-mounts=true`, `show-apps-at-top=true`, `animate=true`, `autohide=true`, `intellihide=false`).

```bash
# Apply default GNOME desktop settings
devex plugin run desktop-gnome configure

# Apply default Dash-to-Dock settings
devex plugin run desktop-gnome configure-dock
```

### Shell Extension Management

Extensions are explicit opt-in operations, separate from setup's `configure`.
No recommended extensions are installed automatically. Declare UUIDs in a JSON
file, for example `extensions.json`:

```json
{
  "shell_version": "48.2",
  "extensions": [
    {
      "uuid": "dash-to-dock@micxgx.gmail.com",
      "name": "Dash to Dock",
      "settings": [
        {"schema": "org.gnome.shell.extensions.dash-to-dock", "key": "dock-position", "value": "'BOTTOM'"}
      ]
    }
  ]
}
```

`name` is optional. With a name, the plan, the progress and the status show
`Dash to Dock (dash-to-dock@micxgx.gmail.com)`; without one they show the UUID.
A name is one line of visible characters. It is part of the plan, so a changed
name needs a new preview and a new hash.

Use the version from `gnome-shell --version`. For offline installation add
`"archive": "./extension.zip"` to an entry. Relative archive paths are relative
to the declaration file. UUIDs must match the archive's root `metadata.json`.
Entries without archives use extensions.gnome.org's `extension-info` endpoint,
passing UUID and Shell version, then download the compatible release.

```bash
# Preview only: no writes, native commands, or desktop session required.
devex plugin run desktop-gnome describe install-extensions --extensions=extensions.json > plan.json
# Review all actions and bundle sources before accepting.
cat plan.json
# Hash compact canonical JSON (without a trailing newline).
HASH=$(python3 -c 'import hashlib; print(hashlib.sha256(open("plan.json","rb").read().strip()).hexdigest())')
devex plugin run desktop-gnome install-extensions --extensions=extensions.json --expected-plan="$HASH"
```

The preview contains `extension-bundle` records (UUID or `name (UUID)`, source,
SHA-256, Shell compatibility version), followed by exact native install, enable and settings
arguments. Bundle records describe cache writes; they are not executable commands.
Preview fetches remote metadata/archives into memory; it never persists them.
Under organization `sources` rules, `install-extensions` and this preview need
`https://extensions.gnome.org/` for entries without an `archive`; a declaration
with only local archives passes any allow list.
Execution resolves again and rejects changed bytes, sources or settings before
writes. It reads `org.gnome.Shell.ShellVersion` through session D-Bus using `gdbus`
and checks the running Shell version against the declaration before writing.
A live GNOME session with `gdbus`, `gnome-extensions`, and `gsettings` is required
for execution. After upgrading Shell packages, log out and back in first.

Archives must declare support in `shell-version`: GNOME 40+ matches major version,
older Shell releases match major.minor. Development versions are rejected.
Compatibility declarations do not guarantee runtime behavior. Archives and HTTP
responses are limited to 32 MiB. Version validation is never disabled. Installation
uses `gnome-extensions install --force` for the current user, replacing an existing
copy. Bundles are cached under `$XDG_CACHE_HOME/devex/gnome-extensions` (default
`~/.cache/devex/gnome-extensions`). Settings are ordered GVariant strings passed
to `gsettings`; bundled compiled schemas use the installed extension schema path.
Schema compilation and arbitrary dconf imports are not performed.

Log out and back in to load newly installed or replaced extension code, especially
on Wayland. No restart is performed automatically. If enable fails because the
session has not discovered the extension, the command returns failure with retry
instructions; previously applied changes remain. After logging back in, preview
and accept again. Native install, enable and settings failures stop further
operations and return nonzero; successful enable requests do not prove extension
runtime health. Remove extensions with `gnome-extensions uninstall UUID`, and
restore settings from a prior `dconf dump /` backup if needed.

#### Deferred: disposable GNOME session smoke test

Not run in the headless worker environment. In a disposable Linux VM with a GNOME
Wayland session:

1. Build with `task build` in `packages/desktop-gnome`, install the built
   `devex-plugin-desktop-gnome` binary into `~/.local/share/devex/plugins/`, and run the
   `devex plugin run desktop-gnome` examples above.
2. Record `gnome-shell --version`; export settings with `dconf dump / > before.ini`.
   Declare a compatible UUID (or a local bundle) and one observable setting.
3. Generate and inspect the preview; confirm no extension is installed or setting
   changed. Run without a hash and with a stale hash; confirm both fail unchanged.
4. Accept the exact hash and execute. If discovery prevents enable, verify a
   nonzero exit and logout instructions, log out/back in, preview and retry.
5. Log out/back in after success, verify `gnome-extensions list --enabled`, inspect
   `gnome-extensions info UUID` and read the configured value with `gsettings get`.
6. Repeat with incompatible metadata and a nonexistent UUID; confirm no installs.
   Exercise an invalid settings key and confirm failure with partial-change notice.
7. Remove the extension, restore `dconf load / < before.ini`, and discard the VM.

### Wallpaper, Themes, and Fonts

- `set-background` takes a local image path (or `--wallpaper=<path>`) and sets `org.gnome.desktop.background` `picture-uri`. It also sets `picture-uri-dark`, and only warns if that fails.
- `apply-theme` takes a theme name (or `--theme=<name>`) and sets `org.gnome.desktop.interface` `gtk-theme`, sets `icon-theme` if the name contains `icon`, and attempts to set `org.gnome.shell.extensions.user-theme` `name` (requires the User Theme extension).
- `list-themes` lists installed GTK, Shell, and icon themes along with the active theme values.
- `install-fonts` installs distribution font packages (default set or named font arguments) and refreshes the user font cache if `fc-cache` is available.
- `configure-fonts` sets default GNOME font preferences (`Ubuntu 11`, `Sans 11`, `JetBrains Mono 10`, `Ubuntu Bold 11`, `rgba` antialiasing, `slight` hinting). Passing one font name overrides the monospace font.

```bash
# Set desktop wallpaper
devex plugin run desktop-gnome set-background /path/to/wallpaper.jpg

# List installed themes
devex plugin run desktop-gnome list-themes

# Apply a theme
devex plugin run desktop-gnome apply-theme "Adwaita-dark"

# Install default development font packages
devex plugin run desktop-gnome install-fonts

# Configure GNOME font settings (optional custom monospace font)
devex plugin run desktop-gnome configure-fonts
devex plugin run desktop-gnome configure-fonts "JetBrains Mono 10"
```

### Backup and Restore

Backups are readable only by your user (`0600`, with `0700` for directories DevEx creates). An existing directory you pass keeps its permissions, and earlier DevEx backups in the directory are tightened to `0600` on the next backup.

If you answer anything other than `y` or `Y` at the restore prompt, the plugin leaves your settings unchanged and reports the restore as skipped.

`backup` dumps all of dconf (`/`) via `dconf dump /` to `<dir>/gnome-settings-<time>.conf` (pass a directory as the argument or with `--backup-dir=<dir>`). `restore` loads the file back into `/` with `dconf load /` (pass the file as the argument or with `--backup-file=<file>`). It asks you to type `y` before it changes anything, so run it in a terminal without `--non-interactive`. `list-backups` lists `gnome-settings-*` files in the default or given backup directory.

```bash
# Create a backup in the default backup directory
devex plugin run desktop-gnome backup

# Create a backup in a custom directory
devex plugin run desktop-gnome backup /path/to/backup/directory

# List available backups
devex plugin run desktop-gnome list-backups

# Restore from a backup file
devex plugin run desktop-gnome restore /path/to/gnome-settings-2024-01-15.conf
```

## Supported Extensions

### Popular GNOME Extensions
- **Dash to Dock**: Transform dash into a dock
- **AppIndicator Support**: System tray support for legacy applications
- **User Themes**: Enable custom shell themes
- **Workspace Indicator**: Show workspace switcher in panel
- **Places Status Indicator**: Quick access to bookmarked locations
- **Removable Drive Menu**: Easy access to mounted drives

### Extension Categories
- **Panel**: Modify top panel behavior and appearance
- **Window Management**: Advanced window manipulation
- **Workspace**: Enhanced workspace functionality  
- **System**: System monitoring and quick toggles
- **Appearance**: Visual enhancements and themes

## Supported Platforms

### Linux Distributions with GNOME
- **Ubuntu**: Native GNOME experience with Ubuntu customizations
- **Fedora Workstation**: Vanilla GNOME with latest features
- **Debian**: Stable GNOME environment
- **Arch Linux**: Rolling-release GNOME packages
- **openSUSE**: GNOME with openSUSE integration
- **Pop!_OS**: GNOME with System76 modifications
- **CentOS/RHEL**: Enterprise GNOME deployment

### Version Compatibility
- **GNOME 45+**: Full feature support with latest APIs
- **GNOME 42-44**: Complete feature support
- **GNOME 40-41**: Core features supported
- **GNOME 3.38+**: Legacy feature support

## Failure Behavior

Configure operations apply independent settings best-effort. A failed setting is
reported as a warning and the remaining settings still apply; the command
succeeds when at least one setting applied. When every write fails (for example
when the settings backend or schemas are unavailable), the command fails with
`<operation> applied no settings: all <n> writes failed: <first native error>`,
and the plugin exits with that native exit status.

This applies to `configure`, `configure-dock` and `configure-fonts`. When every
`configure-dock` write fails, the error also suggests installing Dash-to-dock.

`install-fonts` declares system privilege scope. The selected package manager
(`apt-get`, `dnf`, `pacman` or `zypper`) runs directly when DevEx is already
elevated, and otherwise through `sudo -n`; an interactive run first makes a
non-prompting `sudo -n true` probe, so authorize with `sudo -v` beforehand.
Unattended runs skip the probe. A sudo authorization failure is reported as an
`authorization-denied` error, distinct from a package-manager failure, whose exit
status is preserved. `fc-cache` stays a user-scope process: under sudo it runs as
`SUDO_USER`. Because sudo drops desktop session variables, `install-fonts`
requires GNOME (`gsettings`) to be installed but not a running session.

## Troubleshooting

### Common Issues

#### Plugin Not Detected
```bash
# Check GNOME session
echo $XDG_CURRENT_DESKTOP
echo $DESKTOP_SESSION

# Verify GNOME Shell
ps aux | grep gnome-shell
gnome-shell --version
```

#### Extensions Not Working
```bash
# Check extensions service
systemctl --user status gnome-shell-extension-prefs.service

# Reset extensions
gnome-extensions reset dash-to-dock@micxgx.gmail.com

# Check extension compatibility
gnome-extensions list --enabled --details
```

#### Theme Not Applied
```bash
# Check theme installation
ls ~/.themes ~/.local/share/themes /usr/share/themes

# Verify theme compatibility
gsettings get org.gnome.desktop.interface gtk-theme
gsettings get org.gnome.shell.extensions.user-theme name

# Reset theme to default
gsettings reset org.gnome.desktop.interface gtk-theme
```

#### Display Configuration Issues
```bash
# Check display settings
gnome-control-center display

# Reset display configuration
rm ~/.config/monitors.xml

# Check Wayland vs X11 session
echo $XDG_SESSION_TYPE
```

### Recovery Procedures
```bash
# Reset GNOME Shell configuration
dconf reset -f /org/gnome/shell/

# Safe mode restart
alt+f2 -> r -> enter (X11 only)

# Reset all GNOME settings
dconf reset -f /org/gnome/
```

## Plugin Architecture

### Command Structure
```
desktop-gnome/
├── describe            # Preview configure, install-extensions, or install-fonts commands as JSON
├── configure           # Apply default desktop settings (accepts --expected-plan)
├── set-background      # Set desktop wallpaper
├── configure-dock      # Apply default Dash-to-Dock settings
├── install-extensions  # Install declared extensions (--extensions, --expected-plan)
├── apply-theme         # Apply GTK, optional icon, and Shell theme
├── install-fonts       # Install distribution font packages (system scope)
├── configure-fonts     # Apply default GNOME font settings (optional monospace font)
├── list-themes         # List installed GTK, Shell, and icon themes
├── backup              # Dump all of dconf (/) to a .conf file
├── restore             # Load a .conf backup into dconf (/)
└── list-backups        # List gnome-settings-* files in the backup directory
```

### Integration Points
- **dconf**: Full database backup and restore (`/`)
- **gsettings**: Desktop, Dash-to-Dock, font, and theme settings
- **gnome-extensions / gdbus**: Extension installation, enabling, and Shell version checks
- **System package manager / fc-cache**: Font package installation and cache refresh

### Plugin Dependencies
```yaml
Required Commands:
  - gsettings
  - dconf

Optional Commands:
  - gnome-extensions
  - gdbus
  - fc-cache
```

## Development

### Building the Plugin
```bash
cd packages/desktop-gnome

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
type GNOMEPlugin struct {
    *sdk.BasePlugin
}

// Protocol v2 sdk.RequestHandler implementation
func (p *GNOMEPlugin) Info() sdk.PluginInfo
func (p *GNOMEPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error)
```

### Testing
```bash
# Run all plugin tests
go test ./...
```

### Contributing

We welcome contributions to improve GNOME desktop support:

1. **Fork** the repository
2. **Create** a feature branch: `git checkout -b feat/gnome-enhancement`
3. **Develop** with GNOME guidelines in mind
4. **Test** across GNOME versions and distributions
5. **Submit** a pull request

#### Development Guidelines
- Follow Go coding standards and project conventions
- Respect GNOME's design principles and HIG
- Test with both X11 and Wayland sessions
- Consider accessibility implications
- Handle dconf changes gracefully

#### GNOME-Specific Considerations
- GNOME Shell extensions have version compatibility requirements
- Wayland sessions have different capabilities than X11
- Theme compatibility varies across GNOME versions
- Extension APIs change between major GNOME releases
- Consider impact on GNOME Shell performance

## License

This plugin is part of the DevEx project and is licensed under the [Apache License 2.0](https://github.com/jameswlane/devex/blob/main/LICENSE).

## Links

- **DevEx Project**: https://github.com/jameswlane/devex
- **Plugin Documentation**: https://docs.devex.sh/cli-reference/plugin
- **GNOME Project**: https://www.gnome.org/
- **GNOME Extensions**: https://extensions.gnome.org/
- **GNOME Shell**: https://wiki.gnome.org/Projects/GnomeShell
- **Issue Tracker**: https://github.com/jameswlane/devex/issues
- **Community Discussions**: https://github.com/jameswlane/devex/discussions

## Preview desktop settings

Run `devex plugin run desktop-gnome describe` to print the exact
`configure` commands as JSON without changing settings or requiring a desktop
session. Setup displays this plan disabled by default and requires opt-in.
Setup passes `configure --expected-plan=HASH` to reject settings that differ
from the accepted preview.

See [font package mappings and exact install previews](FONT_PACKAGES.md) for
distribution-specific font packages, repository sources, and unavailable fonts.
