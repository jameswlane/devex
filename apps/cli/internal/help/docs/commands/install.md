# devex install

Install applications and packages defined in your DevEx configuration.

## Synopsis

```bash
devex install [apps...] [flags]
```

## Description

The `install` command installs applications defined in your DevEx configuration files, or runs a lifecycle template with `--template`. It selects the configured install channel for your platform and handles dependencies, configuration file copies, and hooks.

DevEx supports multiple package managers through plugins:
- System packages (apt, dnf, yum, pacman, yay, zypper, apk, emerge, eopkg, xbps, brew)
- Universal and direct packages (flatpak, snap, appimage, deb, rpm, nixpkgs, nixflake)
- Programming language and package tools (mise, pip, npm, pnpm)
- Container applications (docker)
- Verified install scripts (curlpipe) and Windows packages (winget)

## Options

```
      --answer stringArray        Template input answer in key=value form
      --answers stringArray       YAML file containing template input answers
      --approval string           Signed plan approval file for --expect-plan, when the organization policy requires one
      --categories strings        Install apps from specific categories
      --channel string            Install channel to use (for example official, mise, brew); env: DEVEX_CHANNEL; not supported with --template
      --expect-plan string        Install only if the plan digest from 'install --dry-run --format json' still matches
      --format string             Output format (table, json; JSON requires --dry-run) (default "table")
  -h, --help                      help for install
      --help-context              Show contextual help for this command
      --non-interactive           Install without the TUI; fail instead of prompting for template inputs
      --rollback-on-failure       Roll back reversible steps if installation fails
      --template string           Install a DevEx lifecycle template by ID or path
```

## Global Flags

```
      --config string             Config file (default: $DEVEX_CONFIG_DIR/config.yaml)
      --dry-run                   Show what would be done without executing
      --install-concurrency int   Maximum concurrent installations (at least 1) (default 1)
      --log-level string          Log level (debug, info, warn, error) (default "info")
      --no-cache                  Bypass installation artifact and validation caches
      --non-interactive           Run without interactive prompts
      --offline                   Use installed plugins and cached pinned installation artifacts only
  -q, --quiet                     Suppress routine logs and notifications; preserve errors, results and consent prompts
      --skip-plugin-download      Skip automatic plugin downloads
  -v, --verbose                   Enable debug logging unless log-level is configured
```

## Usage Patterns

### Install Default Applications
```bash
devex install
```
Installs the default applications defined in your configuration.

### Install Specific Applications
```bash
devex install Docker git Python
```
Install only the specified applications.

### Install by Category
```bash
devex install --categories "Development Tools"
```
Install all applications in the specified category. Run `devex list categories` to see available category names.

### Select an Install Channel
```bash
devex install neovim --channel snap
```
Override the default install channel for one invocation. You can also set `DEVEX_CHANNEL` or configure `stack:` and `channels:` in `~/.config/devex/config.yaml`. When switching an installed application to another channel, `devex install` checks that the old channel can be removed and the new channel can be installed before removing anything, and keeps the old channel if the check fails. If the install fails after removal, it prints the command to reinstall the old channel.

### Preview an Installation Plan
```bash
devex install git --dry-run
devex install git --dry-run --format json
```
Preview selected applications, resolved channels, already-installed applications (`Already installed: <name>`, with any pending `config_files`, `shell_init`, `alias`, `path`, and `systemd_user` changes listed below it and in `installed_changes` in JSON), shared `config_files` destination warnings (in `warnings` in JSON), pre-install and post-install hook steps, old startup lines that would be removed (`Would remove from <file>: <line>`, or `"action": "shell_remove"` in JSON), notices for applications removed from the active `applications:` list (in `warnings` in JSON, not covered by the digest), and the plan digest (which covers `installed_changes`) without changing your system; URLs and sensitive values are redacted, and a missing plugin is downloaded only into a preview cache.

### Install a Lifecycle Template
```bash
devex install --template databases --answer databases=postgres,redis --non-interactive
devex install --template databases --dry-run --format json --non-interactive
```
Run a DevEx lifecycle template by ID or path, or preview its execution plan as JSON with `--dry-run --format json`. Applications left out for an unknown platform are listed in the plan and install output.

### Upgrade Installed Applications
Use `devex update` to refresh package repository metadata and `devex upgrade` to upgrade configured applications. While `devex install` skips an application whose `platforms` list contains an unknown word, if no option matches this host, and warns with a suggestion (even with `--quiet`), `devex upgrade` and `devex update` stop with an error for any listed application that cannot run on this machine.

## Supported Package Managers

DevEx selects package managers through plugins based on your platform and channel preferences:

### Linux
- **apt** (Debian, Ubuntu) - `sudo apt install`
- **dnf** / **yum** (Fedora, RHEL, CentOS) - `sudo dnf install` / `sudo yum install`
- **pacman** / **yay** (Arch Linux) - `sudo pacman -S` / `yay -S`
- **zypper** (openSUSE) - `sudo zypper install`
- **apk**, **emerge**, **eopkg**, **xbps** - Alpine, Gentoo, Solus, and Void package managers
- **deb** - Direct Debian package files
- **rpm** - Signed local files or HTTPS downloads up to 4 GiB. The rpm, dnf and yum plugins check direct RPMs with `rpmkeys --checksig -v` and apply any configured `verification` checks before installation. The signing key must already be trusted by the system RPM keyring. Use the rpm plugin for direct files on openSUSE.
- **flatpak**, **snap**, **appimage** - Universal Linux desktop packages
- **brew**, **nixpkgs**, **nixflake** - Homebrew on Linux (offered when a chosen app needs it; asks first in a terminal) and Nix

### macOS
- **brew** (Homebrew) - Primary package manager (offered when a chosen app needs it; asks first in a terminal, never added without one)
- **mas** (Mac App Store) - App Store applications
- **macports** (MacPorts) - Alternative to Homebrew; install MacPorts yourself first
- **vendor** - Checks the Apple Team ID and notarization of the app in a .dmg or the .pkg installer, plus any configured checksum or OpenPGP signature
- **nixpkgs**, **nixflake** - Nix packages and flakes

### Windows
- **winget** - Windows Package Manager
- **chocolatey** (Chocolatey) - Alternative to winget; install Chocolatey CLI 2 or later yourself first
- **scoop** (Scoop) - Installs for the current user from a normal terminal; install Scoop yourself first
- **vendor** - Checks the Authenticode publisher of .exe and .msi installers, plus any configured checksum or OpenPGP signature
- **windows-feature** - Windows optional features, and WSL without a Linux distribution

On Windows, Google Chrome, LM Studio, Ollama and Orca install from their vendors
for your account and manage their own updates. Tailscale installs for everyone
on this PC. Windows asks for administrator rights in an interactive session
unless the terminal already has them. Use `--dry-run` to see the download,
checks and installer switches. Use `--channel winget` to choose winget instead.
DevEx keeps existing winget installs on that channel.

### Cross-platform
- **mise** - Language runtime manager
- **npm**, **pnpm** - Global JavaScript packages
- **pip** - Python packages
- **docker** - Container applications
- **curlpipe** - Verified install scripts (Bash on Linux/macOS, PowerShell on Windows)

## Installation Process

1. **Planning**: DevEx resolves the selected applications, their install channels for the current platform, and any required dependencies. Use `--dry-run` to inspect the plan first.
2. **Dependency resolution**: Required catalog dependencies and provider prerequisites (such as `mise` or `Docker`) are ordered ahead of the applications that need them.
3. **Execution**: For each application, DevEx runs pre-install hooks, installs the package via its plugin, copies any managed `config_files`, and runs post-install hooks. For an application DevEx already installed on the same channel, DevEx applies changed `config_files`, `shell_init`, `alias`, `path`, and `systemd_user` entries without reinstalling the package or running `shell` hooks (printing `updated <app> (already installed)` and `installed N of M applications, updated K` when `K > 0`), and skips it when nothing changed. To apply only configuration changes for installed applications without running packages, hooks, or plugins, use `devex config apply`. After all installs finish, DevEx removes old recorded `shell_init`, `alias` and `PATH` lines from the DevEx block for any application installed again with different ones.
4. **Recording**: Installed applications, versions, and receipts are recorded in `~/.local/state/devex/datastore.db` for `devex status`, `devex inventory`, and `devex uninstall`.

## Examples

### Basic Installation
```bash
# Install default applications
devex install

# Install specific applications
devex install git Docker "Visual Studio Code"
```

### Category-Based Installation
```bash
# Install development tools only
devex install --categories "Development Tools"

# Install multiple categories
devex install --categories "Development Tools,Databases"

# Install system utilities
devex install --categories "System Utilities"
```

### Channel and Concurrency Options
```bash
# Run up to 4 installations concurrently
devex install --install-concurrency 4

# Select a specific install channel
devex install neovim --channel flatpak

# Roll back reversible steps if installation fails
devex install git --rollback-on-failure

# Preview exact plan as JSON
devex install git --dry-run --format json
```

## Configuration Examples

### Application Definitions (`applications/<category>/<app>.yaml`)

Store one application per YAML file with an ordered `install` list. Each install option names a `provider`, optional `platforms`, and a section named after that provider. A file whose `name` matches a catalog app replaces that app's whole definition, so include every install option you still need.

```yaml
# applications/utilities/ripgrep.yaml
name: ripgrep
description: Recursively search directories for a regex pattern
category: Utilities
role: system-packages
default: true
install:
  - provider: apt
    platforms: [debian, ubuntu]
    official: true
    apt:
      packages: [ripgrep]
  - provider: brew
    platforms: [macos]
    official: true
    brew:
      packages: [ripgrep]
  - provider: winget
    platforms: [windows]
    official: true
    winget:
      packages: [BurntSushi.ripgrep.MSVC]
```

On Windows, install and upgrade use `--source winget` for community packages and `--source msstore` for Microsoft Store IDs. To use another source, set `options: {flags: [--source, Private]}` under `winget`.

For tools managed the same way on every platform, omit `platforms`:

```yaml
# environments/programming-languages/python.yaml
name: Python
description: Python programming language
category: Programming Languages
role: runtimes
default: false
install:
  - provider: mise
    mise:
      tools:
        - tool: python
          version: "3.11"
```

### Per-Platform Configuration

Use `platforms` on each `install` entry to match an OS (`linux`, `macos`, `windows`) or Linux distribution (`debian`, `ubuntu`, `fedora`, `arch`, `opensuse`):

```yaml
# applications/development/git.yaml
name: git
description: A distributed version control system
category: Dependency
role: system-packages
default: true
install:
  - provider: apt
    platforms: [debian, ubuntu]
    apt:
      packages: [git]
  - provider: brew
    platforms: [macos]
    brew:
      packages: [git]
  - provider: winget
    platforms: [windows]
    winget:
      packages: [Git.Git]
```

## Error Handling

### Installation Failures
```bash
# Retry with verbose logging
devex install --verbose

# Roll back reversible steps on failure
devex install --rollback-on-failure

# Try an alternative install channel
devex install neovim --channel flatpak
```

### Permission Issues
System package managers such as `apt`, `dnf`, and `pacman` require `sudo`. User-scoped channels such as `mise`, `npm`, `pnpm`, and user-scope scripts install to your home directory without `sudo`.

```bash
# Fix Docker group permissions (Linux)
sudo usermod -aG docker "$USER"
newgrp docker
```

### Network Issues
```bash
# Use installed plugins and cached pinned artifacts only
devex install --offline
```

## Performance Optimization

### Parallel Installation
```bash
# Increase concurrent installations (default is 1)
devex install --install-concurrency 4
```

### Caching
DevEx automatically caches downloads and validation data:
```bash
# View cache usage
devex cache stats

# Clean old cache files
devex cache cleanup --no-tui --max-age 720h
```

### Installation Metrics
```bash
# View installation performance metrics
devex cache metrics --no-tui

# Check installed application status
devex status --all --verbose
```

## Troubleshooting

### Common Issues

**Package Not Found**
```bash
# Refresh package metadata
devex update

# Or try another available channel
devex install neovim --channel snap
```

**Permission Denied**
```bash
# Check sudo access for system package managers
sudo -v
```

**Service Not Starting**
```bash
# Check service status
systemctl status docker

# Enable and start service
sudo systemctl enable --now docker
```

**Disk Space Issues**
```bash
# Clean package caches
devex cache cleanup --no-tui

# Check available space
df -h ~/.cache/devex
```

## Related Commands

- `devex status` - Check installation status
- `devex uninstall` - Remove applications
- `devex update` - Refresh package repository metadata
- `devex upgrade` - Upgrade installed packages
- `devex add` - Add new applications to configuration
- `devex config` - Manage configuration files
- `devex cache` - Manage installation cache

## See Also

- [Application Configuration](config) - Configuring applications
- [Command Reference](../commands) - All DevEx commands
- [Troubleshooting](../troubleshooting) - Common installation issues

## Non-interactive automation

Use `devex install --non-interactive --config ./server.yaml` to install without
opening the TUI or switching the login shell. `DEVEX_NONINTERACTIVE=1`, CI
environments, and `non-interactive: true` in the config also enable this mode.
Flags take precedence over environment variables, then config values, then defaults.

The config's `applications` list replaces default applications. Entries can be
known application names or full application definitions:

```yaml
non-interactive: true
applications:
  - ripgrep
  - name: jq
    description: Command-line JSON processor
    category: Utilities
    install:
      - provider: apt
        platforms: [debian, ubuntu]
        apt:
          packages: [jq]
```

A file chosen with `--config` or `DEVEX_CONFIG` must include an `applications`
list unless you select apps by name or `--categories`, or install a
`--template`; otherwise `install`, `update`, and `upgrade` fail before
installing or updating any packages (`applications: []` selects nothing). In
the standard config file, `applications` is optional, but an `applications:`
key with no value fails under the same conditions; remove the key to use the
catalog defaults.

Explicit app arguments select from known apps and inline definitions; categories
use `--categories`. `--dry-run` previews the selection. Installation continues
after individual failures, prints a final count, and exits unsuccessfully if any
apps failed. Successful applications appear in `devex list installed` and can be
uninstalled using `devex remove jq --force`.

`devex setup --non-interactive` uses the same list when configured, including
from a file passed with `--config`. Without an `applications` key, setup keeps
its default selections; an `applications:` key with no value fails before
installing anything (also with `--config`), and `applications: []` selects no
applications from the list. To run a custom interactive setup workflow file, pass
`--setup-config`. For lifecycle templates, `--non-interactive` retains its
meaning of failing for missing input answers.

Without a terminal, in scripts, or in CI, DevEx never adds Homebrew on its own.
When a planned application uses `brew` and Homebrew is missing, `devex install`
and `devex setup --non-interactive` stop before changing anything and name
`devex install homebrew` and `https://brew.sh`. Name Homebrew explicitly
(`devex install homebrew <app>`) or confirm the plan digest from
`devex install --dry-run --format json` with `--expect-plan <digest>`.

An application taken out of the `applications:` list stays installed. When run
without names, `--categories`, or `--template`, `devex install`, `devex setup --non-interactive`,
and their dry runs name each application that DevEx installed while that file
listed it, on every run until it is uninstalled or listed again, without
changing the exit code. One that a listed application still needs is not named.
