# DevEx Overview

Welcome to **DevEx** — a CLI tool for setting up, managing, and maintaining development environments consistently across machines and teams.

## What is DevEx?

DevEx helps developers quickly set up, manage, and maintain their development environments across different projects and teams. Whether you're onboarding new team members, switching between profiles, or setting up a fresh machine, DevEx provides declarative YAML configuration and automated installation.

## Key Features

### Quick Setup
- Guided setup (`devex setup`) and profile initialization (`devex init`)
- Built-in lifecycle templates for common tech stacks
- Automatic dependency resolution and channel selection

### Application Management
- Cross-platform package installation through standalone plugins
- Unified interface across multiple package managers
- Dry-run previews, status checks, inventory drift detection, and uninstall/rollback

### Configuration Management
- Canonical YAML configuration directories with default, team, user, environment, and machine tiers
- Validation, diffing, backups, undo, and version tracking
- Export and import for sharing configurations

### Team Collaboration
- Shared team configuration sync (`devex config team`)
- Custom templates (`devex template custom`)
- Organization policy and signed plan approvals (`devex policy`, `devex approval`)

## Core Concepts

### Applications
Applications are defined in YAML with ordered install options per platform and provider:
- **Stable**: `apt` (Debian/Ubuntu)
- **Experimental / available plugins**: `dnf`, `yum`, `pacman`, `yay`, `zypper`, `apk`, `emerge`, `eopkg`, `xbps`, `deb`, `rpm`, `flatpak`, `snap`, `appimage`, `brew`, `mas`, `macports`, `winget`, `chocolatey`, `scoop`, `vendor`, `windows-feature`, `nixpkgs`, `nixflake`, `mise`, `npm`, `pnpm`, `pip`, `docker`, `curlpipe`

### Templates
Built-in templates cover common stacks, including `full-stack`, `backend`, `web-development`, `mobile`, `data-science`, `devops`, `databases`, `ai-assisted`, `game-development`, `server-stack`, and `factorio-server`. Run `devex template list` to view all templates.

### Configuration Files
Shipped defaults live in `~/.local/share/devex/config/` and personal overrides live in `~/.config/devex/config/`:
- `applications/` - Per-application YAML definitions
- `environments/` - Programming languages, fonts, and shell settings
- `system/` - Git, global theme, SSH, and terminal settings
- `desktop/` - Desktop environment settings (optional)

CLI settings live in `~/.config/devex/config.yaml`.

## Getting Started

1. **Initialize configuration**:
   ```bash
   devex init
   ```

2. **Install applications**:
   ```bash
   devex install
   ```

3. **Check status**:
   ```bash
   devex status --all
   ```

4. **Review configuration**:
   ```bash
   devex config show
   ```

## Why Choose DevEx?

- **Cross-Platform**: Works on Linux, macOS, and Windows (experimental)
- **Predictable**: `--dry-run` plans, strict validation, and checksum-verified plugins
- **Reversible**: Backups, `devex undo`, `devex rollback`, and `devex uninstall`
- **Extensible**: Standalone plugin architecture via `devex plugin`
- **Team-Ready**: Config inheritance, profiles, team sync, and templates

## What's Next?

- Read the [Quick Start Guide](quick-start) to get up and running in minutes
- Explore [Command Reference](commands) for detailed usage
- Learn about [Templates](templates) to accelerate your setup
- Check out [Configuration](commands/config) for advanced customization

---

*DevEx - Because your development environment should just work.*
