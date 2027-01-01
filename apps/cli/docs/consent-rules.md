# Consent rules for app and plugin authors

DevEx must show users every install and system change before they agree to it.
Use these rules when reviewing application YAML and plugins:

1. Build previews from the same plan execution consumes. List packages, required
   dependencies (including mise and Docker), apt list refreshes, hook commands,
   rc changes, config destinations and exact desktop settings. Do not install
   additional tools from a post-install hook.
2. Scope effects to the selected app and shell. Use `shell_init` keyed by bash,
   zsh, fish or (on Windows) powershell and `path` for managed shell initialization. Do not run setup
   scripts with options such as `--all` that modify other shells. Optional
   settings need visible consent; desktop settings start disabled and use `s`
   on Confirmation to opt in. Unattended setup does not apply desktop settings.
3. Keep `default: true` apps in the visible Default tools section. On
   Confirmation, use Up/Down (or `j`/`k`) and Space to skip or restore the
   highlighted app; excluded apps remain visible as `[ ] name — skipped`. The
   `d` key still toggles the whole group and preserves individual exclusions.
   Use `--skip-default NAME` (repeatable or comma-separated),
   `setup.skip_defaults` in configuration, or `DEVEX_SETUP_SKIP_DEFAULTS` with
   comma-separated names to exclude specific defaults in interactive or
   unattended setup. Names are case-insensitive and must identify defaults
   available on the current platform. `--no-defaults` disables the whole group.
4. Check whether an app is already installed; skip it and report the skip.
5. Back up user files and settings before writing, and record restoration data
   for undo. Use managed shell actions and backed-up config-file handling.
   Setup snapshots the managed rc blocks and every desktop key in the accepted
   plan before changing them, collects `git-config` undo records returned by
   `tool-git` (`identity set` for global `user.name`/`user.email` and `setup`
   for missing `system/git.yaml` aliases and settings), and records one
   `setup` undo operation (`internal/setupundo`). The setup Confirmation screen
   lists each configured Git setting as `key = value` because settings can name
   programs Git runs. `devex undo` restores each
   `git-config` record through the installed `tool-git` plugin: it removes a
   setup-created alias or setting only when its single value still matches
   what setup wrote, skips one already removed, preserves a changed single
   value, and fails if a key now has several values. Desktop plans must use
   `gsettings set SCHEMA KEY VALUE` or `kwriteconfig5 --file F --group G --key K
   VALUE` records; setup reports any other command as not undoable.
6. Report installed, skipped and failed items accurately. Propagate failures;
   successful package installation does not erase a failed configuration step.
7. Enforce these rules in validation and behavior tests with fake executors.
   Test success, skipped work, changed previews, failures and cancellation.

`InstallCommand.Validate` rejects raw rc appends and raw hooks referencing user
configuration (`~/.config`, `$XDG_CONFIG_HOME`, rc files, Git identity and SSH
configuration, including common HOME and absolute-home spellings). Structured
copy hooks cannot target those paths either. This conservative rule also rejects
reads in raw hooks: use `config_files` for configuration and managed shell actions
for initialization. OS validation recurses into alternatives on all platforms;
the directory loader and `devex config validate` apply it to shipped and custom YAML.

Static validation is a review guard, not a shell sandbox. At run time every raw
shell hook (user and system scope), legacy `command` hook, and copy hook also
runs inside a scope guard (and copy hooks resolve symlinks in their destination
before writing): DevEx
snapshots the invoking user's protected files (bash, zsh and fish rc and profile
files, `~/.gitconfig`, `~/.config/git/config`, `~/.git-credentials`,
`~/.ssh/config` and `~/.ssh/authorized_keys`) before the hook and compares them
afterwards. If a hook changed one, through a computed path or an external script,
DevEx restores the original content, mode and owner (or removes a file the hook
created) and fails the app, even when the hook is optional. It refuses to restore
through a parent directory the hook replaced and reports that file instead. There is no trusted escape hatch: move such
changes into `shell_init`, `alias`, `path`, `systemd_user` or `config_files`. System-level effects outside
the user's home still require human scope review. Never move a
forbidden write into a script or disguise its path to bypass validation. Config
file destinations must belong to the selected app.

Desktop plugins expose `describe` as JSON records without making changes. The
CLI displays these records, then passes their SHA-256 digest to `configure
--expected-plan`. Plugins must reject a changed plan before writing anything.
Existing GNOME/KDE plugins must support this contract before enabling their
settings in setup. Dry-run discovers installed plugins without downloading any;
when a supported preview is unavailable, desktop settings remain skipped.

The shipped catalog no longer bootstraps LazyVim or removes a Neovim config's
`.git` directory automatically. Install/configure LazyVim separately after
reviewing its setup instructions. DevEx writes no Neovim files for a fresh
configuration. Existing plain Neovim configurations can receive the transparency
snippet; `lazyvim.json` and theme plugin specs require a detected lazy.nvim /
LazyVim marker. These mappings use declarative `requires_any` conditions shown
on Confirmation. Typora's theme/config file handler creates parent directories;
a raw mkdir hook is unnecessary. Homebrew fzf initialization uses the selected
shell's managed rc block instead of running its all-shell setup.
