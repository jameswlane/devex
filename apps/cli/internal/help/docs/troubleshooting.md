# Troubleshooting

Common issues and solutions for DevEx users.

## Installation Issues

### DevEx Installation Problems

#### Binary Not Found After Installation
**Problem**: `devex: command not found` after installation.

**Solutions**:
```bash
# Check if binary exists
ls -la ~/.local/bin/devex ~/.local/share/devex/bin/devex

# Add ~/.local/bin to PATH (or ~/.local/share/devex/bin for manual tarball installs)
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.bashrc
source ~/.bashrc

# Verify PATH
echo "$PATH" | grep -E "(\.local/bin|\.local/share/devex/bin)"
```

#### Permission Denied During Installation
**Problem**: Permission errors when installing or running DevEx.

**Solutions**:
```bash
# The one-line installer installs to ~/.local/bin without sudo
curl -fsSL https://get.devex.sh/install | bash -s -- --no-setup

# If an older sudo run left root-owned files in DevEx directories, repair ownership
sudo chown -R "$USER": ~/.config/devex ~/.local/share/devex ~/.local/state/devex ~/.cache/devex
chmod +x ~/.local/bin/devex
```

#### Download Failures
**Problem**: Network issues during installation.

**Solutions**:
```bash
# Download a pinned release archive and checksums manually
VERSION=0.3.0
curl -fsSLO "https://github.com/jameswlane/devex/releases/download/v${VERSION}/devex_${VERSION}_linux_amd64.tar.gz"
curl -fsSLO "https://github.com/jameswlane/devex/releases/download/v${VERSION}/devex_checksums.txt"
sha256sum -c --ignore-missing devex_checksums.txt

# Check network connectivity
curl -I https://github.com
```

### Application Installation Problems

#### Package Manager Not Found
**Problem**: DevEx cannot find a package manager (`apt`, `brew`, etc.).

**Solutions**:
```bash
# Check system package manager
which apt || which dnf || which pacman || which brew

# Inspect detected platform and installed plugins
devex platform
devex plugin list

# Choose an alternative install channel (when supported by the app)
devex install neovim --channel flatpak
```

#### Package Not Found
**Problem**: Application not available in package manager.

**Solutions**:
```bash
# Refresh package lists
devex update

# Try an alternative install channel
devex install neovim --channel snap
devex install neovim --channel flatpak

# Search available catalog applications
devex list available --search neovim
```

#### Installation Permissions
**Problem**: Permission errors during package installation.

**Solutions**:
System package managers (`apt`, `dnf`, `pacman`) require `sudo`. User-scoped channels (`mise`, `npm`, `pnpm`, user-scope scripts) install into your home directory without `sudo`.

```bash
# Verify sudo access before unattended runs
sudo -v
```

#### Docker Installation Issues
**Problem**: Docker installation fails or service won't start.

**Solutions**:
```bash
# Check Docker service status
systemctl status docker

# Start Docker service
sudo systemctl start docker
sudo systemctl enable docker

# Add user to docker group
sudo usermod -aG docker "$USER"
newgrp docker

# Test Docker
docker run hello-world
```

## Configuration Issues

### Configuration File Errors

#### YAML Syntax Errors
**Problem**: Invalid YAML syntax in configuration files.

**Solutions**:
```bash
# Validate configuration
devex config validate

# Check YAML syntax with yamllint
yamllint ~/.config/devex/config/

# Common YAML issues:
# - Incorrect indentation (use spaces, not tabs)
# - Missing quotes around special characters
# - Incorrect list formatting
```

**Example fixes**:
```text
# Wrong
name: git
install:
- provider: apt
apt:
packages: [git]
```

```yaml
# Correct
name: git
description: A distributed version control system
category: Dependency
install:
  - provider: apt
    platforms: [debian, ubuntu]
    apt:
      packages: [git]
```

#### Configuration Not Loading
**Problem**: DevEx ignores configuration changes.

**Solutions**:
```bash
# Check resolved DevEx paths
devex paths

# Inspect configuration files and validation status
devex config show --detailed

# Validate configuration
devex config validate

# Check file permissions
chmod 644 ~/.config/devex/config.yaml
```

#### Conflicting Configurations
**Problem**: Multiple configuration tiers conflict.

**Solutions**:
```bash
# Check configuration inheritance across default, team, user, environment, and machine tiers,
# and the machine name that DevEx looks for in machines/
devex config inheritance

# Preview an import before applying
devex config import new-config.yaml --merge --dry-run

# Restore from a backup or reinitialize defaults
devex config backup list
devex config backup restore <backup-id>
```

### Backup and Recovery Issues

#### Backup Corruption
**Problem**: Cannot restore from a backup.

**Solutions**:
```bash
# List available backups
devex config backup list

# Try an older backup
devex config backup restore <older-backup-id>

# Manual recovery: use a backup ID from the list above
backup_dir=~/.local/share/devex/backups/"backup-id"
mkdir -p ~/.config/devex/config
tar -xzf "$backup_dir/config.tar.gz" -C ~/.config/devex/config   # compressed backup
cp -r "$backup_dir/config/." ~/.config/devex/config/             # uncompressed backup
```

#### No Backups Available
**Problem**: No backups when needed.

**Solutions**:
```bash
# Create a manual backup
devex config backup create --no-tui --description "Manual backup"

# Export current config as a compressed tar bundle
devex config export --no-tui --bundle --compress --output emergency-backup.tar.gz
```

## Runtime Issues

### Command Execution Problems

#### Commands Hang or Freeze
**Problem**: DevEx commands don't respond.

**Solutions**:
```bash
# Use timeout
timeout 30 devex install --non-interactive

# Check for background processes
ps aux | grep devex

# Use verbose mode to debug
devex install --verbose --dry-run
```

#### TUI Display Issues
**Problem**: Terminal UI looks broken or garbled.

**Solutions**:
```bash
# Run without the TUI
devex install --non-interactive

# Check terminal capabilities
echo "$TERM"
tput colors

# Set explicit TERM
export TERM=xterm-256color
```

#### Network Connectivity Issues
**Problem**: Downloads fail due to network problems.

**Solutions**:
```bash
# Test connectivity
curl -I https://github.com

# Use proxy if needed
export HTTP_PROXY=http://proxy:8080
export HTTPS_PROXY=http://proxy:8080

# Configure git proxy
git config --global http.proxy http://proxy:8080

# Use installed plugins and cached pinned artifacts only
devex install --offline
```

### Performance Issues

#### Slow Installation
**Problem**: Installations take too long.

**Solutions**:
```bash
# Increase concurrent installations (default is 1)
devex install --install-concurrency 4

# Clean cache to free space
devex cache cleanup --no-tui

# Check disk space
df -h ~/.cache/devex
```

#### High Memory Usage
**Problem**: DevEx uses too much memory.

**Solutions**:
```bash
# Limit to one installation at a time
devex install --install-concurrency 1

# Clear cache
devex cache cleanup --no-tui --max-size 100MB
```

## System-Specific Issues

### Linux Issues

#### Snap Package Problems
**Problem**: Snap packages don't install or run.

**Solutions**:
```bash
# Check snapd service
sudo systemctl status snapd
sudo systemctl start snapd

# Update snapd
sudo apt update && sudo apt install snapd

# Use an alternative install channel
devex install neovim --channel flatpak
```

#### Flatpak Issues
**Problem**: Flatpak applications have problems.

**Solutions**:
```bash
# Add Flathub repository
flatpak remote-add --if-not-exists --system flathub https://dl.flathub.org/repo/flathub.flatpakrepo

# Update Flatpak
sudo apt update && sudo apt install flatpak

# Check Flatpak installation
flatpak list
flatpak update
```

#### AppImage Problems
**Problem**: AppImage files don't execute.

**Solutions**:
```bash
# Make executable
chmod +x app.AppImage

# Install FUSE if needed
sudo apt install fuse

# Run with --appimage-extract-and-run
./app.AppImage --appimage-extract-and-run
```

### macOS Issues

#### Homebrew Problems
**Problem**: Homebrew is missing, or `brew` commands fail or packages conflict.

DevEx checks `PATH` and then `/opt/homebrew/bin/brew`, `/usr/local/bin/brew`, and `/home/linuxbrew/.linuxbrew/bin/brew`, so it finds `brew` even before a new terminal picks it up. When a chosen application needs Homebrew and it is missing, DevEx asks before installing it in a terminal. You can also run `devex install homebrew` (macOS 15+ on Apple silicon, or Linux `amd64`/`arm64` glibc) or install it from https://brew.sh.

**Solutions**:
```bash
# Install Homebrew through DevEx
devex install homebrew

# Update Homebrew
brew update
brew upgrade

# Fix common issues
brew doctor

# Clean up
brew cleanup
brew autoremove
```

#### Mac App Store Issues
**Problem**: `mas` command doesn't work.

**Solutions**:
```bash
# Install mas
brew install mas

# Check signed-in account
mas account
```

### Windows Issues

#### Windows Package Manager (winget) Problems
If winget reports a certificate mismatch (`0x8A15005E`), update App Installer in the Microsoft Store and try again.

**Solutions**:
```powershell
# Update winget
winget upgrade --id Microsoft.AppInstaller --exact --source winget

# Check winget version
winget --version

# Reset winget source
winget source reset
```

#### PowerShell Execution Policy
**Problem**: Scripts blocked by execution policy.

**Solutions**:
```powershell
# Check current policy
Get-ExecutionPolicy

# Set policy for current user
Set-ExecutionPolicy -ExecutionPolicy RemoteSigned -Scope CurrentUser

# Bypass for single command
powershell -ExecutionPolicy Bypass -Command "command here"
```

## Error Messages

### Common Error Messages

#### "Configuration validation failed"
**Problem**: Configuration files have errors.

**Solutions**:
```bash
# Get detailed validation errors
devex config validate --verbose

# Restore from a backup or reinitialize defaults
devex config backup list
devex config backup restore <backup-id>
```

#### "Plugin or package manager unavailable"
**Problem**: Required package manager or plugin is missing.

**Solutions**:
```bash
# Check platform and installed plugins
devex platform
devex plugin list

# Choose a different install channel (when the app offers one)
devex install neovim --channel snap
```

#### "Package not found"
**Problem**: Application not available in repositories.

**Solutions**:
```bash
# Refresh package metadata
devex update

# Search available catalog apps
devex list available --search neovim

# Try a different install channel
devex install neovim --channel flatpak
```

#### "Permission denied"
**Problem**: Insufficient permissions.

**Solutions**:
```bash
# Fix DevEx directory permissions
chmod 755 ~/.config/devex ~/.local/share/devex
chmod 644 ~/.config/devex/config.yaml

# Verify sudo access for system package managers
sudo -v
```

## Getting Help

### Debug Information

#### Collect System Information
```bash
# Platform information
devex platform

# Resolved DevEx paths
devex paths

# Configuration summary
devex config show

# Installation status
devex status --all --format json

# Cache information
devex cache stats
```

#### Enable Verbose Logging
```bash
# Run with verbose output
devex --verbose install Docker

# Enable debug logging
export DEVEX_LOG_LEVEL=debug
devex install --dry-run
```

Logs are written under `~/.local/state/devex/logs/` as `devex-<date>-<time>.log`.

### Community Support

#### GitHub Issues
- Check existing issues: https://github.com/jameswlane/devex/issues
- Create a bug report with platform info, version, and error messages

#### Discussions
- Community Q&A: https://github.com/jameswlane/devex/discussions
- Share configurations and templates

#### Documentation
- Full documentation: https://docs.devex.sh
- Command reference: `devex help`

### Creating Bug Reports

Include this information:
```bash
# DevEx version
devex --version

# Platform information
devex platform

# Verbose reproduction of the failing command
devex install git --verbose --dry-run

# Configuration summary (if relevant)
devex config show --format yaml
```

## Prevention

### Best Practices

#### Regular Maintenance
```bash
# Weekly: Update DevEx and clean cache
devex self-update
devex cache cleanup --no-tui --max-age 168h

# Before major changes: Backup
devex config backup create --no-tui --description "Before update"

# After changes: Validate
devex config validate
devex status --all
```

#### Configuration Management
```bash
# Version control your user configurations
git init ~/.config/devex
git add ~/.config/devex/
git commit -m "DevEx configuration"

# Regular exports
devex config export --no-tui --bundle --compress --output "backup-$(date +%Y%m%d).tar.gz"
```

#### System Updates
- Keep system package managers updated
- Update DevEx regularly: `devex self-update`
- Monitor DevEx releases and changelog

---

*Still having issues? Check our [GitHub Issues](https://github.com/jameswlane/devex/issues) or start a [Discussion](https://github.com/jameswlane/devex/discussions).*
