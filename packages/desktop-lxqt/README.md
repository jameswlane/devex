# DevEx Desktop LXQt Plugin

Configure the LXQt desktop environment with DevEx.

## Requirements

- Linux with an LXQt session (`XDG_CURRENT_DESKTOP` or `XDG_SESSION_DESKTOP`
  containing `lxqt`, case-insensitive) and either `lxqt-config` or `pcmanfm-qt`
  on `PATH`.
- `restore` works outside an LXQt session. Run it in a terminal without
  `--non-interactive` so you can confirm the restore.
- The program that reads each command's settings:
  - `lxqt-panel` for `configure-panel` and the panel part of `configure`
  - `lxqt-session` for the session and Qt mouse parts of `configure`
  - `openbox` for `configure-openbox` (X11 only)
  - `pcmanfm-qt` for `set-background`
  - `apply-theme` and `backup` need only the base LXQt check (`lxqt-config` or
    `pcmanfm-qt`, plus an LXQt session)

If a required program is not installed, the command fails and names it
(including with `--dry-run`).

## Where settings live

Settings are stored under `<config-dir>`, where `<config-dir>` is
`$XDG_CONFIG_HOME` (when set to an absolute path) or `~/.config`:

- `lxqt/panel.conf` (`configure-panel`, `configure`)
- `lxqt/session.conf` (`configure`)
- `lxqt/lxqt.conf` (`configure`, `apply-theme`)
- `openbox/rc.xml` (`configure-openbox`)
- `pcmanfm-qt/lxqt/settings.conf` (`set-background`)

When changes show up:

- **At once:** `apply-theme`, and `set-background` when `pcmanfm-qt` is running
  with the `lxqt` profile.
- **After `openbox --reconfigure`:** `configure-openbox`.
- **After logging out and back in:** `configure`, `configure-panel`, `restore`,
  and `set-background` when `pcmanfm-qt` is not running.

## Usage

Run plugin commands through `devex plugin run desktop-lxqt <command>`.
Pass flag values inline with `--flag=value`, or pass a single positional
argument. `configure`, `configure-panel`, and `configure-openbox` take no
arguments.

### Configure panel, session, and Qt mouse settings

```bash
devex plugin run desktop-lxqt configure
```

Example output on X11:

```text
Configuring LXQt desktop environment...
✓ Configured panel
✓ Configured session
✓ Configured Qt mouse settings
LXQt configuration complete!
Log out and back in to load the saved settings.
```

On Wayland (`XDG_SESSION_TYPE=wayland`), `configure` skips the X11 keyboard and
mouse settings and still writes the session environment and Qt mouse settings:

```text
Configuring LXQt desktop environment...
✓ Configured panel
Skipping X11 keyboard and mouse settings on Wayland.
✓ Configured session environment
✓ Configured Qt mouse settings
LXQt configuration complete!
Log out and back in to load the saved settings.
```

You can run the panel step on its own:

```bash
devex plugin run desktop-lxqt configure-panel
```

Example output:

```text
Panel configuration complete!
Log out and back in to load the saved settings.
```

`configure` does not change your wallpaper or Openbox settings. If one part
fails (for example, `lxqt-panel` is missing), the other parts still run, the
command exits nonzero naming the failed parts, and its result keeps the changes
that succeeded. The logout reminder on `configure` and `configure-panel` appears
only when at least one file changed.

### Configure Openbox

```bash
devex plugin run desktop-lxqt configure-openbox
```

Example output:

```text
✓ Configured Openbox window manager
To reload Openbox, run openbox --reconfigure
```

`configure-openbox` runs only in an LXQt X11 session configured to use Openbox.
The reload reminder appears only when the file changed.

### Apply theme

```bash
devex plugin run desktop-lxqt apply-theme dark
# or
devex plugin run desktop-lxqt apply-theme --theme=dark
```

Example output:

```text
✓ LXQt theme set to: dark
```

Theme names must match an installed directory under
`$XDG_DATA_HOME/lxqt/themes` (`~/.local/share/lxqt/themes`) or
`$XDG_DATA_DIRS/lxqt/themes` (`/usr/local/share`, `/usr/share`). If the theme
is not installed, the command fails and lists the installed themes.

### Set wallpaper

```bash
devex plugin run desktop-lxqt set-background /path/to/wallpaper.png
# or
devex plugin run desktop-lxqt set-background --wallpaper=/path/to/wallpaper.png
```

`--path=/path/to/wallpaper.png` is also accepted.

Example output:

```text
✓ Wallpaper set to: /path/to/wallpaper.png
```

Only regular local image files are accepted. When `pcmanfm-qt` is running with
the `lxqt` profile, DevEx asks the running desktop to apply the wallpaper live
(with a 10-second timeout) and checks that `pcmanfm-qt/lxqt/settings.conf`
recorded both `Wallpaper` and `WallpaperMode`. When `pcmanfm-qt` is not
running, DevEx edits `pcmanfm-qt/lxqt/settings.conf` directly. If your profile
does not exist, DevEx starts from the system profile in `XDG_CONFIG_DIRS`.

### Preview changes (`--dry-run` and `describe`)

Pass `--dry-run` to print the paths a command would touch without changing
anything:

```bash
devex plugin run desktop-lxqt configure --dry-run
```

Example output:

```text
Would update: /home/user/.config/lxqt/panel.conf
Would update: /home/user/.config/lxqt/session.conf
Would update: /home/user/.config/lxqt/lxqt.conf
```

`--dry-run` still checks required programs and inputs. For `backup`, it prints
the destination backup directory. For `restore`, it validates the archive,
checks whether `pcmanfm-qt` is running, and prints the safety backup directory
(when existing settings are present) plus the folders the archive will replace.

Use `describe` for a machine-readable JSON list of target paths for
`configure`, `configure-panel`, `configure-openbox`, `apply-theme`,
`set-background`, `backup`, or `restore <archive>`:

```bash
devex plugin run desktop-lxqt describe configure
```

### Backup and restore

Create a `.tar.gz` archive of your existing `lxqt`, `openbox`, and
`pcmanfm-qt/lxqt` settings folders:

```bash
devex plugin run desktop-lxqt backup
# or choose a directory
devex plugin run desktop-lxqt backup /path/to/backups
devex plugin run desktop-lxqt backup --backup-dir=/path/to/backups
```

`--path=/path/to/backups` is also accepted.

Example output:

```text
✓ Backup created successfully: /home/user/.local/share/devex/backups/lxqt/lxqt-settings-2026-12-30-194702.tar.gz
```

The default backup directory is `$XDG_DATA_HOME/devex/backups/lxqt` (or
`~/.local/share/devex/backups/lxqt`). Backups are readable only by your user
(`0600`) and capped at 1 GiB uncompressed. Directories DevEx creates use
`0700`; an existing custom directory keeps its permissions. DevEx tightens its
default backup directory to `0700` and tightens earlier DevEx backups in the
same directory to `0600` on the next backup.

Choose a backup directory outside the settings folders, including any folders
you have linked to another location. A restore replaces those folders and
would also remove the backup.

Restore from a backup archive:

```bash
devex plugin run desktop-lxqt restore /path/to/lxqt-settings-2026-12-30-194702.tar.gz
# or
devex plugin run desktop-lxqt restore --backup-file=/path/to/lxqt-settings-2026-12-30-194702.tar.gz
```

`--path=/path/to/lxqt-settings-2026-12-30-194702.tar.gz` is also accepted.

Example output:

```text
Restoring from backup: /path/to/lxqt-settings-2026-12-30-194702.tar.gz
This will save current settings and replace the folders in the backup.
Continue? [y/N]: y
  Previous settings saved as: /home/user/.local/share/devex/backups/lxqt/lxqt-settings-2026-12-30-194705.tar.gz
✓ Settings restored successfully!
Log out and back in to load the saved settings.
```

DevEx checks the archive and the running desktop before prompting. Type `y`
to restore. Pressing Enter or answering `n` prints `Restore cancelled.`, leaves
the files unchanged and exits with status 0. Unattended mode or missing input
causes an error.

Before replacing any folder, `restore` stages the archive, saves
a backup of your current settings in the default backup directory, and then
replaces only the folders present in the archive (removing newer files inside
those folders). Any of the three folders missing from the archive is left alone
and reported (`Not in backup, left unchanged: <folder>`). If moving a folder
fails partway through, DevEx tries to put the original folders back. If that
also fails, DevEx keeps the staging folder and prints its path so you can
recover your settings.

**Restoring desktop settings (`pcmanfm-qt/lxqt`):** if the archive contains
`pcmanfm-qt/lxqt` and `pcmanfm-qt` is running, `restore` refuses before
changing anything:

```text
pcmanfm-qt would overwrite the restored desktop settings. Run pcmanfm-qt --quit, restore, then log out and back in
```

Finish any file operations first. Run `pcmanfm-qt --quit` to close the file
manager and desktop, run the restore command, then log out and back in.
`--desktop-off` can leave the file manager running when a window is open.

**Links and special files in backups and restores:**

- On `backup`, a top-level settings folder that is a symlink is followed so its
  contents are archived. Symlinks inside a folder are stored as links without
  archiving their targets' contents
  (`Saving link <name> -> <target> without the target's contents.`). Special
  files such as FIFOs and sockets are skipped with a warning
  (`Skipping special file: <name>`).
- On `restore`, if an existing top-level settings folder is a symlink and the
  archive contains a directory, the symlink is kept and its target directory is
  replaced. Nested symlinks from the archive are recreated without changing
  their targets
  (`Restored link <name> -> <target>. The linked file was not changed.`). Hard
  links to regular files already in the archive and legacy archives containing
  a top-level folder link still restore.

## When a command refuses

`configure` still applies the parts that can run and reports any failures.
Other commands stop before changing settings in the following cases.

- **Not in LXQt or missing program:** `XDG_CURRENT_DESKTOP` and
  `XDG_SESSION_DESKTOP` do not contain `lxqt`, neither `lxqt-config` nor
  `pcmanfm-qt` is on `PATH`, or the program needed by the command
  (`lxqt-panel`, `lxqt-session`, `openbox`, or `pcmanfm-qt`) is not installed.
- **Unknown theme (`apply-theme`):** the name is not an installed directory
  under `lxqt/themes` (or contains path separators, newlines, or `..`). The
  error lists the installed themes.
- **Unsupported `rc.xml` (`configure-openbox`):** the file must be valid UTF-8
  XML with one `openbox_config` root, no custom DOCTYPE entities and no XInclude elements.
- **Another window manager (`configure-openbox`):** `window_manager` in user or
  system `lxqt/session.conf` is set to something other than `openbox`.
- **Wayland (`configure-openbox`):** `XDG_SESSION_TYPE` is `wayland`.
- **Per-screen wallpapers or slideshows (`set-background`):**
  `PerScreenWallpaper=true` or a non-zero `SlideShowInterval` is set in
  `pcmanfm-qt/lxqt/settings.conf`. Turn them off in PCManFM-Qt first.
- **Another `pcmanfm-qt` profile (`set-background`, `restore`):** `pcmanfm-qt`
  is running with a profile other than `lxqt`. Close it first.
- **Running `pcmanfm-qt` during desktop restore (`restore`):** the archive
  contains `pcmanfm-qt/lxqt` while `pcmanfm-qt` is running.
- **Invalid wallpaper file (`set-background`):** the path does not exist, is
  not a regular file, or does not start with a recognized image signature.
- **Invalid arguments:** passing arguments to `configure`, `configure-panel`,
  or `configure-openbox`, or passing both a positional argument and a flag.

## Settings changed by each command

All paths below are relative to `$XDG_CONFIG_HOME` (or `~/.config`). Other
files, sections, keys, and comments are left alone unless noted.

### `configure-panel` (also run by `configure`)

File: `lxqt/panel.conf`

| Section | Keys and values |
| --- | --- |
| `[General]` | `panels` adds `panel1` if missing, keeping other panels |
| `[panel1]` | `alignment=-1`, `animation-duration=0`, `desktop=0`, `hidable=false`, `hide-on-overlap=false`, `iconSize=22`, `lineCount=1`, `lockPanel=false`, `opacity=100`, `panelSize=32`, `position=Bottom`, `reserve-space=true`, `show-delay=0`, `visible-margin=true`, `width=100`, `width-percent=true` |

DevEx reads your panel file and looks up missing keys in the first
`lxqt/panel.conf` in `XDG_CONFIG_DIRS`. It keeps the order and entries in
`[panel1] plugins` and appends only missing plugin types from `mainmenu`,
`taskbar`, `tray` and `worldclock`. Each instance has its own section. For
example, `[taskbar2] type=taskbar` already provides a taskbar, and `fancymenu`
also counts as a menu.

Leaves alone: other panels (such as `panel2` or `panel10`), `[General] iconTheme`,
and `[panel1]` `background-image`, `background-color`, and `font-color`.

### `configure` (session and Qt mouse settings)

Runs `configure-panel` above, plus:

| File | Section | Keys and values |
| --- | --- | --- |
| `lxqt/session.conf` | `[Environment]` | `GTK_CSD=0` |
| `lxqt/session.conf` | `[Keyboard]` | `delay=500`, `interval=30` (X11 only; skipped on Wayland) |
| `lxqt/session.conf` | `[Mouse]` | `accel_factor=20`, `accel_threshold=10`, `left_handed=false` (X11 only; skipped on Wayland) |
| `lxqt/lxqt.conf` | `[Qt]` | `doubleClickInterval=400`, `wheelScrollLines=3` |

Leaves alone: `window_manager` and other keys in `lxqt/session.conf`,
`[General] theme` and `[Qt] style` in `lxqt/lxqt.conf`, wallpaper settings, and
Openbox settings.

### `configure-openbox`

File: `openbox/rc.xml`

Starts from your `openbox/rc.xml`, falling back to
`$XDG_CONFIG_DIRS/openbox/rc.xml` (`/etc/xdg/openbox/rc.xml`) or a built-in
template if neither exists. Only the elements below are updated in place:

| Element | Values |
| --- | --- |
| `<resistance>` | `strength=10`, `screen_edge_strength=20` |
| `<focus>` | `focusNew=yes`, `followMouse=no`, `focusLast=yes`, `underMouse=no`, `focusDelay=200`, `raiseOnFocus=no` |
| `<placement>` | `policy=Smart`, `center=yes`, `monitor=Primary`, `primaryMonitor=1` |
| `<theme>` | `name=Clearlooks`, `titleLayout=NLIMC`, `keepBorder=yes`, `animateIconify=yes`, `<font place="ActiveWindow">` and `<font place="InactiveWindow">` (`name=sans`, `size=8`, `weight=bold`, `slant=normal`) |
| `<desktops>` | `number=4`, `firstdesk=1`, `<names>` (`Desktop 1` through `Desktop 4`), `popupTime=875` |

Leaves alone: `<keyboard>`, `<mouse>`, `<applications>`, `<margins>`, `<dock>`,
`<menu>`, other `<font place="...">` elements, XML comments, namespaces, and
whitespace outside edited tags.

### `apply-theme`

File: `lxqt/lxqt.conf`

| Section | Key and value |
| --- | --- |
| `[General]` | `theme=<name>` |

Leaves alone: `[Qt] style`, mouse settings, and all other sections and keys.

### `set-background`

File: `pcmanfm-qt/lxqt/settings.conf`

| Section | Keys and values |
| --- | --- |
| `[Desktop]` | `Wallpaper=<absolute path>`, `WallpaperMode=<mode>` |

An existing visible `WallpaperMode` (`fit`, `tile`, `zoom`, `center`, or
`stretch`) is kept; missing or hidden modes become `stretch`. Unrelated keys in
`settings.conf` are kept. When `pcmanfm-qt` is running, `pcmanfm-qt` rewrites
the file itself and may drop comments.

## Safety copies

Before a command replaces an existing settings file, it writes a private
(`0600`) copy next to it named `<file>.devex-backup-<YYYY-MM-DD>-<HHMMSS>`
(adding `-2`, `-3`, ... if more than one copy is written in the same second)
and prints the path:

```text
  Previous lxqt.conf saved as: /home/user/.config/lxqt/lxqt.conf.devex-backup-2026-12-30-194701
```

If the copy cannot be written, the settings file is not changed. For a linked
settings file, DevEx follows the symlink so the link stays a link and its
target is updated.

A file that already has the target values is left alone and gets no copy. To
undo one file edit, copy the backup file back over the original with `cp`.

## Development

```bash
cd packages/desktop-lxqt
mise exec -- task --force lint test build
```

## License

Apache License 2.0. See [LICENSE](../../LICENSE).
