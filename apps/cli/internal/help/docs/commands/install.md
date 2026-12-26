# devex install

Install applications and packages defined in your DevEx configuration.

## Synopsis

```bash
devex install [applications...] [flags]
```

## Description

The `install` command installs applications defined in your DevEx configuration files. It automatically selects the best package manager for your system and handles dependencies, version management, and error recovery.

DevEx supports multiple package managers and can install:
- System packages (apt, dnf, pacman, brew)
- Universal packages (flatpak, snap, AppImage)
- Programming language tools (mise, pip, npm, pnpm)
- Container applications (Docker)
- Development tools and IDEs

## Options

```
      --all                 Install all configured applications
      --category string     Install applications from specific category
      --installer string    Force specific installer (apt, brew, flatpak, etc.)
      --parallel int        Number of parallel installations (default 3)
      --user                Install to user directory when possible
      --update             Update existing packages during installation
      --skip-dependencies   Skip dependency installation
      --force              Force installation even if already installed
  -h, --help               help for install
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

### Install All Applications
```bash
devex install --all
```
Installs every application defined in your configuration files.

### Install Specific Applications
```bash
devex install docker code python3
```
Install only the specified applications.

### Install by Category
```bash
devex install --category development
```
Install all applications in the "development" category.

### Force Specific Installer
```bash
devex install docker --installer snap
```
Use Snap to install Docker instead of the default installer.

### User Installation
```bash
devex install --user --all
```
Install applications to user directories when possible (no sudo required).

### Update During Install
```bash
devex install --all --update
```
Update existing packages to their latest versions during installation.

## Supported Package Managers

DevEx automatically detects and uses the best available package manager:

### Linux
- **apt** (Debian, Ubuntu) - `sudo apt install`
- **dnf** / **yum** (Fedora, RHEL, CentOS) - `sudo dnf install` / `sudo yum install`
- **pacman** / **yay** (Arch Linux) - `sudo pacman -S` / `yay -S`
- **zypper** (openSUSE) - `sudo zypper install`
- **apk**, **emerge**, **eopkg**, **xbps** - Alpine, Gentoo, Solus, and Void package managers
- **deb**, **rpm** - Direct package files
- **flatpak**, **snap**, **appimage** - Universal Linux desktop packages
- **brew**, **nixpkgs**, **nixflake** - Homebrew on Linux and Nix

### macOS
- **brew** (Homebrew) - Primary package manager
- **mas** (Mac App Store) - App Store applications
- **nixpkgs**, **nixflake** - Nix packages and flakes

### Windows
- **winget** - Windows Package Manager

### Cross-platform
- **mise** - Language runtime manager
- **npm**, **pnpm** - Global JavaScript packages
- **pip** - Python packages
- **docker** - Container applications
- **curlpipe** - Verified install scripts (Bash on Linux/macOS, PowerShell on Windows)

## Installation Process

### 1. Planning Phase
DevEx analyzes your configuration and creates an installation plan:
```
📋 Installation Plan
├── System Packages (apt): 5 packages
├── Development Tools: 3 packages  
├── Language Runtimes (mise): 2 runtimes
└── Container Apps (docker): 1 container

Total: 11 packages to install
Estimated time: 5-8 minutes
```

### 2. Dependency Resolution
Automatically handles dependencies and installation order:
```
🔗 Resolving Dependencies
✓ git → Required by development workflow
✓ curl → Required by mise installer
✓ docker → Requires containerd service
```

### 3. Installation Execution
Installs packages with progress tracking:
```
📦 Installing Applications

🐧 System Packages (apt)
  ✓ git (2.34.1)
  ✓ curl (7.81.0)
  → docker.io (installing...)

🛠️  Development Tools
  → Visual Studio Code (downloading...)

🐍 Language Runtimes (mise)
  → python@3.11.0 (installing...)

Installation Progress: 6/11 packages (55%)
```

### 4. Verification
Verifies installations completed successfully:
```
✅ Installation Complete

Installed: 11/11 packages
Failed: 0 packages
Time: 4m 23s

All applications are ready to use!
```

## Examples

### Basic Installation
```bash
# Install everything in configuration
devex install --all

# Install specific applications
devex install git docker code
```

### Category-Based Installation
```bash
# Install development tools only
devex install --category development

# Install system utilities
devex install --category system

# Install optional applications
devex install --category optional
```

### Advanced Installation Options
```bash
# Parallel installation for speed
devex install --all --parallel 5

# Force reinstallation
devex install docker --force

# Install without sudo (where possible)
devex install --all --user

# Update existing packages
devex install --all --update
```

### Installer Selection
```bash
# Use specific installer
devex install firefox --installer flatpak

# Prefer snap packages
devex install --all --installer snap

# Use Homebrew on macOS
devex install --all --installer brew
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
# Retry failed installations
devex install --all --verbose

# Skip failing packages
devex install --all --continue-on-error

# Install with alternative installer
devex install failed-package --installer flatpak
```

### Permission Issues
```bash
# Install to user directory
devex install --user

# Fix Docker permissions (Linux)
sudo usermod -aG docker $USER
newgrp docker
```

### Network Issues
```bash
# Use cached packages when available
devex install --offline

# Retry with different mirror
devex install --mirror alternate
```

## Performance Optimization

### Parallel Installation
```bash
# Increase parallel jobs (use with caution)
devex install --all --parallel 8
```

### Caching
DevEx automatically caches downloads:
```bash
# View cache usage
devex cache stats

# Clean old cache files
devex cache cleanup --max-age 30d
```

### Installation Analytics
```bash
# View installation performance
devex cache analyze

# See installation history
devex status --detailed
```

## Troubleshooting

### Common Issues

**Package Not Found**
```bash
# Update package lists
sudo apt update  # on Debian/Ubuntu
brew update       # on macOS

# Try alternative installer
devex install package --installer snap
```

**Permission Denied**
```bash
# Use --user flag
devex install --user package

# Fix sudo permissions
sudo visudo  # add user to sudo group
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
devex cache cleanup

# Check available space
df -h ~/.cache/devex
```

## Related Commands

- `devex status` - Check installation status
- `devex uninstall` - Remove applications
- `devex add` - Add new applications to configuration
- `devex config` - Manage configuration files
- `devex cache` - Manage installation cache

## See Also

- [Application Configuration](../config) - Configuring applications
- [Package Managers](../installers) - Supported installers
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
