# Quick Start Guide

Get up and running with DevEx in just a few minutes.

## Prerequisites

- Linux, macOS, or Windows 10/11 (experimental)
- `curl`, `git`, and `unzip` on Linux/macOS (`git` on Windows)
- Internet connection for plugin and package downloads

## Step 1: Install DevEx

### Linux and macOS (Recommended)

```bash
curl -fsSL https://get.devex.sh/install | bash
```

### Windows (Experimental)

```powershell
irm https://get.devex.sh/install.ps1 | iex
```

### Verify Installation

```bash
devex --version
```

## Step 2: Initialize Your Configuration

Create a new development environment configuration:

```bash
devex init
```

The interactive wizard detects your platform, lets you select a profile (`full-stack`, `backend`, `frontend`, `minimal`, `data-science`, `devops`, `game-development`, `mobile`, or `custom`), configures your shell, editor, Git/SSH, and desktop preferences, and creates configuration files under `~/.local/share/devex/config/` and `~/.config/devex/`.

To initialize a minimal configuration without prompts:

```bash
devex init --profile minimal
```

## Step 3: Install Your Development Tools

Preview what will be installed, then install your default applications:

```bash
devex install --dry-run
devex install
```

DevEx selects the configured install channels for your platform, resolves dependencies, installs packages, copies any managed configuration files, and runs hooks.

## Step 4: Check Your Environment

Verify installed applications:

```bash
devex status --all
```

## Common Next Steps

### Add More Applications

```bash
devex add
```

Opens an interactive browser to search and add applications to your configuration, or add a specific application by name (`devex add git`).

### Manage Configuration

```bash
# View current configuration summary
devex config show

# Create a backup
devex config backup create --no-tui --description "Before major changes"

# Export configuration to YAML
devex config export --no-tui --format yaml
```

### Use Templates

```bash
# Browse available templates
devex template list

# Install a lifecycle template
devex install --template devops

# Create a custom template from your current configuration
devex template custom create my-stack
```

## Pro Tips

### Stay Updated
```bash
# Update DevEx itself
devex self-update

# Refresh package metadata and upgrade configured applications
devex update
devex upgrade
```

### Backup Before Changes
```bash
# DevEx creates automatic backups before major changes, or create one manually
devex config backup create --no-tui --description "Before team template"
```

### Explore Commands
```bash
# Get help for any command
devex help install
devex install --help

# Interactive help viewer
devex help
```

### Team Collaboration
```bash
# Export your configuration as a compressed tar bundle
devex config export --no-tui --bundle --compress --output my-devenv.tar.gz

# Import a team configuration bundle
devex config import my-devenv.tar.gz
```

### Cache Management
```bash
# Clean old cached files
devex cache cleanup --no-tui

# Inspect cache usage and installation metrics
devex cache stats
devex cache metrics --no-tui
```

## Common Workflows

### Setting Up a New Machine

1. Install DevEx
2. Import existing configuration: `devex config import team-config.yaml`
3. Install applications: `devex install`
4. Verify: `devex status --all`

### Starting a New Project

1. `devex template list` - Browse available templates
2. `devex install --template <template-id>` - Install a lifecycle template
3. `devex add` - Add any additional tools needed
4. `devex install` - Install new additions

### Team Onboarding

1. Team lead exports config: `devex config export --no-tui --bundle --compress --output team-config.tar.gz`
2. New team member imports: `devex config import team-config.tar.gz`
3. Install: `devex install`
4. Customize: `devex add` (for personal preferences)

## Troubleshooting

### Installation Issues

If installations fail:
```bash
# Check detected platform
devex platform

# Retry with verbose output
devex install --verbose

# Try another install channel (when the app offers one)
devex install neovim --channel snap
```

### PATH Problems

If `devex` is not found after installation:
```bash
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.bashrc
source ~/.bashrc
```

### Configuration Issues

```bash
# Validate configuration
devex config validate

# List and restore a backup
devex config backup list
devex config backup restore <backup-id>
```

## What's Next?

- Read the [Command Reference](commands) for detailed usage
- Learn about [Templates](templates) for lifecycle automation
- Explore [Configuration](commands/config) for advanced customization
- Check [Troubleshooting](troubleshooting) if you run into issues
- Join our [community](https://github.com/jameswlane/devex/discussions) for support
