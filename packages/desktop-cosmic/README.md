# DevEx Desktop COSMIC Plugin

Configure the COSMIC desktop environment with DevEx.

## Requirements

- Linux with a COSMIC session (`XDG_CURRENT_DESKTOP` or `XDG_SESSION_DESKTOP`
  containing `cosmic`, or `XDG_SESSION_TYPE=wayland` with `cosmic-comp` on
  `PATH`).
- The COSMIC binary that reads each command's settings:
  - `cosmic-panel` for `configure-panel` and `configure`
  - `cosmic-comp` for `configure-comp` and `configure`
  - `cosmic-bg` for `set-background`

If a required program is not installed, the command fails and names it.

## Where settings live

COSMIC stores one file per setting under `<config-dir>/cosmic/<component>/v1/<key>`,
where `<config-dir>` is `$XDG_CONFIG_HOME` (when set to an absolute path) or
`~/.config`.

Running COSMIC programs watch these folders and pick up file edits live,
including on a first run. There are two exceptions:

- `restore` replaces the whole `cosmic` folder; after a restore, log out and
  back in so running COSMIC programs pick up the restored files and future live
  edits.
- Live updates do not reach a setting file that is a symbolic link to a file
  outside the COSMIC folder, because COSMIC watches the folder itself; edits to
  such files take effect after logging out and back in.

## Usage

Run plugin commands through `devex plugin run desktop-cosmic <command>`.
Pass flag values inline with `--flag=value`, or pass a single positional
argument.

### Configure panel and compositor

```bash
devex plugin run desktop-cosmic configure
```

Example output:

```text
Configuring COSMIC desktop environment...
✓ Configured COSMIC panel
✓ Configured COSMIC compositor
COSMIC configuration complete!
```

You can also run each part on its own:

```bash
devex plugin run desktop-cosmic configure-panel
devex plugin run desktop-cosmic configure-comp
```

`configure` does not change your wallpaper. If one part fails (for example,
`cosmic-panel` is missing), the other part still runs, the command exits
nonzero naming the failed part, and its result keeps the changes that did
succeed. The same applies if any multi-file command (`configure-panel`,
`configure-comp`, `set-background`, or `apply-theme`) fails partway through.

### Set wallpaper

```bash
devex plugin run desktop-cosmic set-background /path/to/wallpaper.png
# or
devex plugin run desktop-cosmic set-background --wallpaper=/path/to/wallpaper.png
```

Example output:

```text
✓ Wallpaper set to: /path/to/wallpaper.png
```

Only local image files that `cosmic-bg` can decode (PNG, JPEG, WebP, JXL, AVIF,
and HDR) and slideshow directories containing at least one such image directly
in the folder are accepted (subfolders are searched only inside packaged
backgrounds directories under `$XDG_DATA_DIRS/backgrounds`). Non-image files,
folders without direct images, and unsupported formats are rejected.

### Apply theme mode

Accepted values: `light`, `dark`, `cosmic-light`, `cosmic-dark`
(case-insensitive).

```bash
devex plugin run desktop-cosmic apply-theme light
# or
devex plugin run desktop-cosmic apply-theme --theme=dark
```

Example output:

```text
Applying theme: light
✓ Theme 'light' applied successfully!
```

### Preview changes (`--dry-run` and `describe`)

Pass `--dry-run` to print the files a command would touch without changing
anything:

```bash
devex plugin run desktop-cosmic set-background --dry-run /path/to/wallpaper.png
```

Example output:

```text
Would write /home/user/.config/cosmic/com.system76.CosmicBackground/v1/all
Would write /home/user/.config/cosmic/com.system76.CosmicBackground/v1/same-on-all
```

Use `describe` for a machine-readable JSON list of target files for
`configure`, `configure-panel`, `configure-comp`, `set-background`, or
`apply-theme`:

```bash
devex plugin run desktop-cosmic describe configure
```

### Backup and restore

Create a `.tar.gz` archive of your `cosmic` settings folder:

```bash
devex plugin run desktop-cosmic backup
# or choose a directory
devex plugin run desktop-cosmic backup /path/to/backups
devex plugin run desktop-cosmic backup --backup-dir=/path/to/backups
```

Example output:

```text
✓ Backup created successfully: /home/user/.local/share/devex/backups/cosmic/cosmic-settings-2026-12-30-192150.tar.gz
```

Backups are readable only by your user (`0600`). Directories DevEx creates use
`0700`; an existing custom directory keeps its permissions. Earlier DevEx
backups in the same directory are tightened to `0600` on the next backup.

Restore from a backup archive:

```bash
devex plugin run desktop-cosmic restore /path/to/cosmic-settings-2026-12-30-192150.tar.gz
# or
devex plugin run desktop-cosmic restore --backup-file=/path/to/cosmic-settings-2026-12-30-192150.tar.gz
```

Example output:

```text
Restoring from backup: /path/to/cosmic-settings-2026-12-30-193957.tar.gz
WARNING: This will overwrite your current COSMIC settings!
Continue? [y/N]: y
  Previous settings saved as: /home/user/.local/share/devex/backups/cosmic/cosmic-settings-2026-12-30-193958.tar.gz
✓ Settings restored successfully!
Log out and back in for all restored settings and future live changes to take effect.
```

Before replacing your `cosmic` folder, `restore` checks the backup, asks for
typed confirmation (it refuses to run unattended or without stdin confirmation
— run it in an interactive terminal without `--non-interactive`), and saves a
backup of your current settings in the default backup directory. Because
replacing the `cosmic` folder swaps the watched directories out from under
running COSMIC programs, log out and back in after restoring so all restored
settings and later live edits take effect. A symbolic link inside the settings
folder is saved as a link, so `restore` does not undo a change to the file it
points to; the per-file safety copy does. Archives created by earlier DevEx
versions still restore.

## Settings changed by each command

All paths below are relative to `$XDG_CONFIG_HOME/cosmic` (or `~/.config/cosmic`).
Other files and other fields inside edited RON structs are left untouched.

### `configure-panel` (also run by `configure`)

| File | Value |
| --- | --- |
| `com.system76.CosmicPanel/v1/entries` | Adds `"Panel"` to the effective list (user file, else packaged default) if missing, keeping other entries (uses `["Panel", "Dock"]` only when neither exists) |
| `com.system76.CosmicPanel.Panel/v1/output` | `All` |
| `com.system76.CosmicPanel.Panel/v1/layer` | `Top` |
| `com.system76.CosmicPanel.Panel/v1/anchor` | `Top` |
| `com.system76.CosmicPanel.Panel/v1/expand_to_edges` | `true` |
| `com.system76.CosmicPanel.Panel/v1/size` | `XS` (32 px) |
| `com.system76.CosmicPanel.Panel/v1/margin` | `0` |
| `com.system76.CosmicPanel.Panel/v1/plugins_center` | Ensures `CosmicAppletTime` is present; keeps all existing applets and skips the file when already present (left untouched on stock COSMIC) |
| `com.system76.CosmicPanel.Panel/v1/plugins_wings` | Ensures left (`CosmicPanelLauncherButton`, `CosmicPanelWorkspacesButton`) and right (`CosmicAppletStatusArea`, `CosmicAppletNetwork`, `CosmicAppletBattery`, `CosmicAppletAudio`) applets are present while keeping all existing user or packaged default applets (skipped if all are already present) |

For `entries`, `plugins_center`, and `plugins_wings` (and background defaults),
DevEx reads your user file first and otherwise falls back to the first data
directory (`$XDG_DATA_HOME`, then `$XDG_DATA_DIRS`) that contains
`cosmic/<component>/v1`, reading packaged keys only from that folder just as
`libcosmic` does. It never removes default or user-added applets, and it
skips any applet that already appears in another panel slot. If DevEx cannot
parse `entries` or an applet list, the command fails, names the file and leaves
it unchanged. On stock COSMIC,
this leaves `plugins_center` untouched and prepends
`CosmicPanelLauncherButton` to the left wing while keeping the rest of the
default applets (including App Button, Input Sources, Accessibility, Tiling,
Bluetooth, Notifications, and Power).

### `configure-comp` (also run by `configure`)

| File | Value |
| --- | --- |
| `com.system76.CosmicComp/v1/active_hint` | `true` |
| `com.system76.CosmicComp/v1/focus_follows_cursor` | `false` |
| `com.system76.CosmicComp/v1/cursor_follows_focus` | `false` |

### `set-background`

| File | Value |
| --- | --- |
| `com.system76.CosmicBackground/v1/all` | Sets `source` to `Path("<absolute path>")` while keeping `scaling_mode` and other fields (from your file, else the packaged entry) |
| `com.system76.CosmicBackground/v1/same-on-all` | `true` |
| `com.system76.CosmicBackground/v1/backgrounds` | `[]` (whenever the effective list from user or packaged defaults is non-empty; `output.*` files are left untouched) |

On COSMIC 1.12+, when `com.system76.CosmicBackground.Dark` or
`com.system76.CosmicBackground.Light` exists in the config directory,
`set-background` updates those `v1` folders in the same way so the change
takes effect live in dark and light modes.

If an existing user `all` entry is missing a required `cosmic-bg` field
(`output` or `rotation_frequency`) or has a known field value `cosmic-bg`
cannot read, `set-background` fails before writing anything and names the file
and field (an incomplete or unreadable packaged entry is ignored in favor of
DevEx's default). If an existing `all` file is not a valid RON struct, or
repeats a field, DevEx saves a copy and replaces it with a default entry
(`scaling_mode: Zoom`). It fails instead if the file has a comment in a comment
or a raw string with more than two hashes, which are valid but which DevEx can't
edit. A missing `filter_by_theme` is added as `false`, because COSMIC 1.0.9 needs
it. A field that COSMIC 1.12 doesn't know is kept, with a warning.

### `apply-theme`

| File | Value |
| --- | --- |
| `com.system76.CosmicTheme.Mode/v1/auto_switch` | `false` (prevents `cosmic-settings-daemon` from reverting the mode) |
| `com.system76.CosmicTheme.Mode/v1/is_dark` | `true` for dark modes, `false` for light modes |

## Safety copies

Before a command replaces an existing settings file, it writes a private
(`0600`) copy next to it named `<file>.devex-backup-<YYYY-MM-DD>-<HHMMSS>` and
prints the path. If the copy cannot be written, the settings file is not
changed.

A file that already has the target value is left alone and gets no copy. To
undo one file edit, copy the backup file back over the original with `cp`.

## Development

```bash
cd packages/desktop-cosmic
mise exec -- task --force lint test build
```

## License

Apache License 2.0. See [LICENSE](../../LICENSE).
