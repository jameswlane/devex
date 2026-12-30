# Git Tool Plugin - Usage Guide

The Git tool plugin (`tool-git`) configures global Git identity, recommended Git defaults, aliases, SSH keys, and status reporting over DevEx plugin protocol v2.

## Table of Contents

- [Verification](#verification)
- [Configuration and Setup](#configuration-and-setup)
- [Identity Management](#identity-management)
- [Alias Management](#alias-management)
- [SSH Key Management](#ssh-key-management)
- [Status and Inspection](#status-and-inspection)
- [Plugin Schema and Previews](#plugin-schema-and-previews)

## Verification

```bash
# Check Git installation
git --version

# Check if the Git plugin is installed
devex plugin list | grep tool-git

# Inspect supported commands and schema
devex plugin info tool-git
devex plugin run tool-git schema

# Check whether Git is installed via the plugin
devex plugin run tool-git is-installed
```

`is-installed` reports `installed` or `not_installed`, and fails with `git is installed but can't run: ...` when `git` is on `PATH` but `git --version` fails.

## Configuration and Setup

Flag values must be passed inline (`--key=value`). Bare flags mean `true`.

`config` changes only `user.name` and `user.email` by default. `setup` sets `user.name` and `user.email` when given, applies missing `aliases` and flat `section[.subsection].key` `settings` from plugin settings without overwriting existing global values, and returns `{changes, undo}` in its protocol v2 result data covering only the missing configured aliases and settings it created (use `identity set` for identity undo records). Pass `--defaults` to either command to also apply the nine recommended global settings without overwriting existing values.

In `setup`, alias names must match `^[a-zA-Z][a-zA-Z0-9-]*$` and commands cannot start with `!` or contain shell metacharacters. Each `settings` key must follow `section[.subsection].key` (section: letters, digits, `-`, starting with a letter or digit; optional subsection: non-control characters, may contain dots; key: letter then letters, digits, `-`; case-insensitive section/key, case-sensitive subsection) with a single non-empty scalar value (no lists, maps, `null`, or control characters other than tab). Put `user.name`/`user.email` in `name`/`email` and `alias.*` in `aliases`, and do not put secrets in `settings` (values show on setup Confirmation and are kept in undo history).

```bash
# Configure Git user name and email
devex plugin run tool-git config --name="Your Name" --email="your.email@example.com"

# Configure identity and apply missing recommended global settings
devex plugin run tool-git config \
  --name="Your Name" \
  --email="your.email@example.com" \
  --defaults

# Run setup (applies identity, configured aliases/settings, and optional --defaults)
devex plugin run tool-git setup --name="Your Name" --email="your.email@example.com"
devex plugin run tool-git setup --defaults
```

### Recommended Global Settings (`--defaults`)

Each key is set only if it is currently unset in global Git config. If Git refuses a key (for example, because `~/.gitconfig` is locked), the others are still tried, and the command fails and names the ones that were not set:

- `init.defaultBranch = main`
- `core.editor = vim`
- `color.ui = auto`
- `pull.rebase = false`
- `push.default = simple`
- `credential.helper = cache --timeout=3600`
- `merge.conflictstyle = diff3`
- `diff.colorMoved = default`
- `fetch.prune = true`

### Per-Repository Configuration

```bash
# Set repository-specific configuration
cd /path/to/repo
git config user.name "Project Specific Name"
git config user.email "project@company.com"

# Use different SSH key for specific repository
git config core.sshCommand "ssh -i ~/.ssh/project_key"
```

## Identity Management

`identity get` prints `user.name` and `user.email` as `key: value` lines (`(unset)` when unset) and returns `name`, `email`, `name_set`, and `email_set` in protocol v2 result data. `excludes-file` prints `core.excludesfile: <path>` (or `(unset)`).

`identity set` updates global `user.name` and `user.email` and returns `{changes, undo}` records in protocol v2 result data. Running `identity set` through `devex plugin run` prints nothing to the terminal and does not add entries to `devex undo` history; for Git changes, only `devex setup` records an undoable operation.

```bash
# Read global Git identity
devex plugin run tool-git identity get
# user.name: Your Name
# user.email: your.email@example.com

# Update global Git identity (no terminal output; does not add to devex undo history)
devex plugin run tool-git identity set --name="Your Name" --email="your.email@example.com"

# Read the global excludes file path
devex plugin run tool-git excludes-file
# core.excludesfile: /home/you/.gitignore_global
```

When `devex undo` calls `identity set` with a recorded undo item, it restores previous `user.name` and `user.email` values (unsetting keys that were unset before setup) and handles setup-created aliases or settings as follows: if a key still has the single value setup wrote, it is removed; if it was already removed, it is skipped; if it now has a single different value, `tool-git` keeps it and reports `Preserved global Git <key> because it changed after setup`; if it now has several values, undo fails and asks you to review them with `git config --global --get-all <key>` and remove unwanted entries before retrying.

## Alias Management

Without `--defaults`, `aliases` sets configured custom aliases (via `--alias=` / `--command=` or `plugins.tool-git.aliases`) as given, overwriting existing values; with no custom aliases configured, it installs nothing and prints a hint. With `--defaults`, nothing is overwritten: configured custom aliases are set first if not already set globally (so a custom alias wins over a recommended alias of the same name when unset), and then missing recommended Git aliases are installed. If Git refuses a recommended alias, the others are still tried, and the command fails and names the ones that were not set.

```bash
# Install missing configured custom aliases and missing recommended aliases without overwriting existing ones
devex plugin run tool-git aliases --defaults

# Set a custom global alias (overwrites any existing alias.st value)
devex plugin run tool-git aliases --alias=st --command="status -sb"

# List installed Git aliases
git config --global --get-regexp '^alias\.'
```

## SSH Key Management

On Linux, `ssh` previews generating an unencrypted Ed25519 key pair or displays an existing public key. See [README.md](README.md#explicit-ssh-setup-debianubuntu) for directory and file permission requirements.

```bash
# Preview SSH key generation (does not write files)
devex plugin run tool-git ssh --mode=generate --path="$HOME/.ssh/id_devex"

# Generate the key pair after reviewing the preview
devex plugin run tool-git ssh --mode=generate --path="$HOME/.ssh/id_devex" --apply

# Display an existing public key
devex plugin run tool-git ssh --mode=existing --path="$HOME/.ssh/id_devex"
```

## Status and Inspection

```bash
# Show Git version, user config, key settings, and configured alias count
devex plugin run tool-git status
```

## Plugin Schema and Previews

```bash
# Print the plugin's item and settings JSON Schema
devex plugin schema tool-git
devex plugin run tool-git schema

# Preview planned changes as JSON without modifying Git config
devex plugin run tool-git describe identity set --name="Your Name" --email="your.email@example.com"
devex plugin run tool-git describe setup --name="Your Name" --email="your.email@example.com"
devex plugin run tool-git describe config --name="Your Name" --email="your.email@example.com" --defaults
devex plugin run tool-git describe aliases --defaults
devex plugin run tool-git describe ssh --mode=generate --path="$HOME/.ssh/id_devex"
```

Persistent settings for `tool-git` go under `plugins.tool-git` in `$DEVEX_CONFIG_DIR/config/plugins.yaml` (normally `~/.config/devex/config/plugins.yaml`; see [Files and directories](https://docs.devex.sh/files-and-directories) for XDG and Windows paths). Requests validate settings strictly against the `settings` schema (`name`, `email`, `aliases`, `settings`, `defaults`, `mode`, `path`, `apply`, `alias`, `command`) and reject unknown fields or malformed `settings` keys:

```yaml
plugins:
  tool-git:
    name: "Your Name"
    email: "your.email@example.com"
    aliases:
      co: checkout
      br: branch
      ci: commit
      st: status
    settings:
      init.defaultBranch: main
      pull.rebase: true
      fetch.prune: true
      url.git@github.com:.insteadOf: https://github.com/
```
