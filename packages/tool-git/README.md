# DevEx Git Tool Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![Git](https://img.shields.io/badge/Git-Version%20Control-F05032?logo=git)](https://git-scm.com/)

Git version control system configuration plugin for DevEx. Owns global Git identity, aliases, Git settings, global excludes inspection, status reporting, and optional Linux SSH key setup over DevEx plugin protocol v2.

## 🚀 Features

- **⚙️ Identity & Settings**: Read and update global `user.name` and `user.email` with undo records; apply missing aliases and `section[.subsection].key` settings without overwriting existing values
- **🌿 Aliases & Defaults**: Install custom aliases and optionally apply missing recommended aliases and global settings with `--defaults`
- **🔐 Explicit SSH Setup (Linux)**: Preview and generate an unencrypted Ed25519 key pair or display an existing public key without touching SSH or Git config
- **📊 Inspection & Previews**: Check `core.excludesfile`, inspect Git status, publish `item` and `settings` JSON Schemas, and preview planned changes with `describe`

## 📦 Supported Commands

- `identity get` / `identity set [--name=NAME] [--email=EMAIL]` — read or update global `user.name` and `user.email`; `identity get` prints `key: value` lines (`(unset)` when unset) and returns `name`, `email`, `name_set`, and `email_set` in protocol result data; `identity set` returns `{changes, undo}` in protocol result data (prints nothing under `devex plugin run` and does not add to `devex undo` history)
- `excludes-file` — print `core.excludesfile: <path>` (or `(unset)`)
- `setup [--name=NAME] [--email=EMAIL] [--defaults]` — set `user.name`/`user.email` when given, apply missing configured aliases and flat `section[.subsection].key` settings, and optionally apply `--defaults`; its `{changes, undo}` protocol result data covers only the missing configured aliases and settings it created (use `identity set` for identity undo records)
- `config [--name=NAME] [--email=EMAIL] [--defaults]` — configure global `user.name` and `user.email`, plus missing recommended settings when `--defaults` is set
- `aliases [--defaults] [--alias=NAME --command=CMD]` — without `--defaults`, set configured custom aliases as given (overwriting existing values); with `--defaults`, install missing configured custom aliases first (taking precedence over matching recommended names) and then missing recommended aliases without overwriting existing values
- `ssh --mode=generate|existing --path=/abs/path [--apply]` — preview/generate an Ed25519 key pair or display an existing public key (Linux only)
- `status` — display Git version, user config, key settings, and configured alias count
- `is-installed` — report whether `git` is installed; fails with `git is installed but can't run: ...` when `git` is on `PATH` but `git --version` fails
- `schema` / `describe <command>` — emit item and settings JSON Schemas or preview planned changes

## 🚀 Quick Start

```bash
# Read global Git identity (prints user.name and user.email lines)
devex plugin run tool-git identity get

# Update global Git identity
devex plugin run tool-git identity set --name="Your Name" --email="your@email.com"

# Read global core.excludesfile path
devex plugin run tool-git excludes-file

# Configure only the Git identity
devex plugin run tool-git config --name="Your Name" --email="your@email.com"

# Also apply recommended settings that are not already configured
devex plugin run tool-git config --name="Your Name" --email="your@email.com" --defaults

# Preview SSH key generation (Linux), then add --apply to consent to an unencrypted key
devex plugin run tool-git ssh --mode=generate --path="$HOME/.ssh/id_devex"

# Install missing configured custom aliases and missing recommended aliases
# without overwriting existing values
devex plugin run tool-git aliases --defaults

# Show Git configuration status
devex plugin run tool-git status
```

`config` changes only `user.name` and `user.email` by default. `setup` sets
`user.name` and `user.email` when provided and applies missing `aliases` and
flat `section[.subsection].key` `settings` (keeping existing global values).
Its `{changes, undo}` protocol result data covers only the missing configured
aliases and settings it created; use `identity set` for identity undo records.
Passing `--defaults` to `config` or `setup` opts into
the nine recommended settings without overwriting existing values.
Without `--defaults`, `aliases` sets configured custom aliases (from
`--alias`/`--command` or `plugins.tool-git.aliases`) as given, overwriting
existing values, and installs nothing when none are configured. With
`--defaults`, nothing is overwritten: configured custom aliases are applied
first where missing (so a custom alias wins over a recommended alias of the
same name when unset), followed by the missing recommended aliases. A value
that the global config pulls in through an `[include]` section counts as
existing, so these missing-only writes never shadow it. If Git refuses a
recommended setting or alias (for example, because `~/.gitconfig` is locked),
`config`, `setup`, and `aliases` still try the other recommended ones, then fail
and name those that were not set. `devex setup` uses `identity set`
for `user.name`/`user.email` and `setup` for `system/git.yaml` aliases and
settings, and does not pass `--defaults`. For Git changes, only `devex setup`
records an undoable operation in `devex undo` history; running `tool-git` commands via
`devex plugin run` does not add to `devex undo` history.

## 🔧 Configuration

### Shared Git settings (`system/git.yaml`)

`devex setup` reads shared Git defaults from `system/git.yaml` (under
`$DEVEX_DATA_DIR/config/system/git.yaml` or `$DEVEX_CONFIG_DIR/config/system/git.yaml`):

```yaml
name: "Your Name"       # optional default when global user.name is unset
email: "your@email.com" # optional default when global user.email is unset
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

`settings` maps Git `section[.subsection].key` keys to single non-empty scalar
values (strings, booleans, or numbers, with no lists, nested maps, `null`, or
control characters other than tab). `section` starts with a letter or digit and
uses letters, digits, and `-`; optional `subsection` may contain dots and any
non-control characters; `key` starts with a letter and uses letters, digits,
and `-`. `section` and `key` are case-insensitive while `subsection` is
case-sensitive; duplicate keys for the same setting are rejected. Put
`user.name`/`user.email` in top-level `name`/`email` and `alias.*` in
`aliases`. Do not put secrets in `settings`: values are shown on the setup
Confirmation screen and stored in undo history. `devex setup` applies only
missing aliases and settings (keeping existing global values), and `devex undo`
removes what setup added if still unchanged. Alias names must match
`^[a-zA-Z][a-zA-Z0-9-]*$` and commands cannot start with `!` or contain shell
metacharacters.

### Plugin settings (`plugins.yaml`)

`tool-git` declares `item` and `settings` JSON Schemas (`devex plugin schema tool-git`)
and rejects unknown settings keys. Persistent plugin settings live under
`plugins.tool-git` in `$DEVEX_CONFIG_DIR/config/plugins.yaml`:

```yaml
plugins:
  tool-git:
    name: "Your Name"
    email: "your@email.com"
    aliases:
      co: checkout
      st: status
    settings:
      init.defaultBranch: main
      pull.rebase: true
      fetch.prune: true
      url.git@github.com:.insteadOf: https://github.com/
```

This block applies to direct runs such as `devex plugin run tool-git setup`;
`devex setup` takes Git aliases and settings from `system/git.yaml`, or a `git:`
section in a root file such as `dotfiles.yaml`, and always ignores `aliases`,
`settings`, and `defaults` here. `devex plugin schema tool-git` prints every accepted key, and a flag
typed on the command line overrides the configured value. See
[USAGE.md](USAGE.md#plugin-schema-and-previews) for the provider settings and
preview examples.

### Running under sudo

Under `sudo` on Linux or macOS, `tool-git` reads, sets, and undoes global Git
identity, aliases, and settings as the invoking user (`SUDO_USER`), so that
user's global Git config is used and owned by them. The `status` and
`excludes-file` commands read that user's configuration too. On Linux, `ssh`
creates the key pair as that user so they own it, and the key path must be one
that user can write to. A dry run under `sudo` shows the preview once, but does
not check whether that user can write to the key path. `GIT_CONFIG_GLOBAL` is
respected, and `XDG_CONFIG_HOME` is respected except for paths inside root's
home directory. Running as root without `SUDO_USER` uses root's own Git
configuration.

## 🧪 Testing

```bash
# Run the plugin test suite
go test -v ./...

# Or with Task
task test
```

## 🚀 Platform Support

### Operating Systems
- **Linux**: All distributions with Git support
- **macOS**: 10.15+, 11+, 12+, 13+, 14+
- **Windows**: Windows 10+, Windows 11 (via WSL or native)

### Git Versions
- **Git 2.25+**: Full feature support
- **Git 2.20+**: Core features supported
- **Older versions**: Limited compatibility

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

---

<div align="center">

**[DevEx CLI](../../apps/cli)** • **[Plugin Registry](https://registry.devex.sh)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>

## Explicit SSH setup (Debian/Ubuntu)

SSH is optional and skipped by default. In `devex setup`, open Git
Configuration (`p` from Confirmation if an existing identity was detected),
cycle SSH to `existing` or `generate`, and enter an absolute private-key path.
The Confirmation screen previews the operation before installation. Existing
identity remains unchanged when only SSH was selected.

Create the parent directory yourself with mode 0700 (for example,
`mkdir -m 700 ~/.ssh` if it does not exist). Existing private keys must have
mode 0600 or stricter and a regular public `.pub` file alongside them. Symlink
paths are rejected. DevEx does not change existing files or permissions, so
there are no existing files to back up. Generation refuses either occupied
key path, stages files in a protected directory, and publishes without overwrite.

The standalone plugin command also supports preview and public-key display:

```sh
devex plugin run tool-git ssh --mode=generate --path="$HOME/.ssh/id_devex"
# Review the preview before explicitly consenting:
devex plugin run tool-git ssh --mode=generate --path="$HOME/.ssh/id_devex" --apply
# Display/export only the public key (never the private key):
devex plugin run tool-git ssh --mode=existing --path="$HOME/.ssh/id_devex"
cat "$HOME/.ssh/id_devex.pub"  # copy this public key to your host
```

Generation creates an **unencrypted Ed25519 key** for unattended setup. For a
passphrase-protected key, generate it yourself with
`ssh-keygen -t ed25519 -f ~/.ssh/id_devex` and select `existing` in setup.
OpenSSH prompts for the passphrase; DevEx never collects it. You can also add a
passphrase afterward with `ssh-keygen -p -f ~/.ssh/id_devex`.

DevEx never starts an agent, loads a key, edits SSH/Git configuration, or
contacts a remote host for SSH setup. In your current shell, use an existing
agent or start one with `eval "$(ssh-agent -s)"`, then explicitly load your key
with `ssh-add -t 1h ~/.ssh/id_devex`. The key expires after an hour; the agent
lasts until stopped (`ssh-agent -k`) or its session ends. Agents started by a
subprocess cannot export their environment into your parent shell.

Register the displayed public key in your Git host's account SSH keys settings
(GitHub: Settings → SSH and GPG keys; GitLab: Preferences → SSH Keys).
Registration is manual: DevEx performs no upload. Setup captures public-key
output in its log; the `.pub` file is also always available for copying.
Verify the host fingerprint independently before accepting a first connection,
then test authentication (for example, `ssh -T git@github.com`). Use an SSH remote
URL. For a custom key name, load it with ssh-add or explicitly use
`git -c core.sshCommand='ssh -i ~/.ssh/id_devex -o IdentitiesOnly=yes' fetch`.
Windows/macOS integration and automatic agent/keychain configuration are deferred.
