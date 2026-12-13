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

## Configuration and Setup

Flag values must be passed inline (`--key=value`). Bare flags mean `true`.

`config` and `setup` change only `user.name` and `user.email` by default. Pass `--defaults` to apply the nine recommended global settings without overwriting existing values.

```bash
# Configure Git user name and email
devex plugin run tool-git config --name="Your Name" --email="your.email@example.com"

# Configure identity and apply missing recommended global settings
devex plugin run tool-git config \
  --name="Your Name" \
  --email="your.email@example.com" \
  --defaults

# Run setup (applies identity, configured aliases/pull settings, and optional --defaults)
devex plugin run tool-git setup --name="Your Name" --email="your.email@example.com"
devex plugin run tool-git setup --defaults
```

### Recommended Global Settings (`--defaults`)

Each key is set only if it is currently unset in global Git config:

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

`identity` reads or updates global `user.name` and `user.email` and returns structured undo records in its protocol v2 result data. `excludes-file` prints `core.excludesfile`.

```bash
# Read global Git identity
devex plugin run tool-git identity get

# Update global Git identity
devex plugin run tool-git identity set --name="Your Name" --email="your.email@example.com"

# Read the global excludes file path
devex plugin run tool-git excludes-file
```

## Alias Management

`aliases` installs missing recommended Git aliases with `--defaults`, or sets a custom alias with `--alias=` and `--command=`.

```bash
# Install recommended aliases without overwriting existing ones
devex plugin run tool-git aliases --defaults

# Set a custom global alias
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
devex plugin run tool-git describe config --name="Your Name" --email="your.email@example.com" --defaults
devex plugin run tool-git describe aliases --defaults
devex plugin run tool-git describe ssh --mode=generate --path="$HOME/.ssh/id_devex"
```

Persistent settings for `tool-git` go under `plugins.tool-git` in `$DEVEX_CONFIG_DIR/config/plugins.yaml` (normally `~/.config/devex/config/plugins.yaml`; see [Files and directories](https://docs.devex.sh/files-and-directories) for XDG and Windows paths), validated against the schema above.
