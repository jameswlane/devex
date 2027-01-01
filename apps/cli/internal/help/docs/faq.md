# Frequently Asked Questions

Common questions and answers about DevEx.

## General Questions

### What is DevEx?

**DevEx** is a command-line tool that streamlines development environment setup and management. It automates the installation of applications, programming languages, and system configurations across Linux, macOS, and Windows.

### How is DevEx different from other tools?

DevEx combines:
- **Cross-platform support**: Works across Linux, macOS, and Windows
- **Unified configuration**: Handles applications, language runtimes, system configs, and desktop settings in YAML
- **Team-focused workflows**: Built-in config inheritance, team sync, bundles, and templates
- **Safe previews**: Dry-run planning, backups, and undo support
- **Plugin architecture**: Standalone checksum-verified plugins for package managers and tools

### Is DevEx free to use?

Yes, DevEx is completely free and open-source under the MIT license.

## Installation & Setup

### How do I install DevEx?

On Linux and macOS, run the one-line installer:
```bash
curl -fsSL https://get.devex.sh/install | bash
```

On Windows (experimental):
```powershell
irm https://get.devex.sh/install.ps1 | iex
```

For manual archive downloads and building from source, see the [Installation Guide](installation).

### Can I install DevEx without sudo access?

Yes. The installer puts the binary in `~/.local/bin/devex` and data in `~/.local/share/devex/` without requiring `sudo`:
```bash
curl -fsSL https://get.devex.sh/install | bash -s -- --no-setup
```

### What systems does DevEx support?

- **Linux**: Debian/Ubuntu (APT is stable); Fedora/RHEL, Arch, openSUSE, and other distributions (experimental)
- **macOS**: Experimental (Homebrew, Mac App Store, vendor downloads, mise)
- **Windows**: Windows 10 and 11 (experimental; winget, chocolatey, scoop, vendor downloads, Windows features, PowerShell scripts, mise)

### Do I need to install package managers manually?

DevEx uses the package managers available on your platform through plugins:
- **Linux**: apt, dnf, yum, pacman, yay, zypper, apk, emerge, eopkg, xbps, deb, rpm, flatpak, snap, appimage, brew, nixpkgs, nixflake
- **macOS**: brew, mas, macports, vendor, nixpkgs, nixflake
- **Windows**: winget, chocolatey, scoop, vendor, windows-feature
- **Cross-platform**: mise, npm, pnpm, pip, docker, curlpipe

When a chosen application needs Homebrew and `brew` is missing, DevEx offers to install Homebrew in a terminal (explaining what it changes and asking first), and stops before changing anything without a terminal. On macOS, DevEx installs Homebrew's `.pkg` on Apple silicon with macOS 15 or later; on Linux, it runs Homebrew's official install script on `amd64` and `arm64` glibc systems. Elsewhere, install Homebrew yourself from https://brew.sh.

## Configuration

### Where are DevEx configurations stored?

DevEx stores user configuration in `~/.config/devex/`, data and backups in `~/.local/share/devex/`, state in `~/.local/state/devex/`, and cache in `~/.cache/devex/`. Run `devex paths` to print your resolved paths:
```
~/.config/devex/
├── config.yaml          # CLI settings
├── config/              # User overrides of shipped config
├── environments/        # Environment-specific overrides
└── templates/           # User templates

~/.local/share/devex/
├── config/              # Shipped default configuration and custom templates (templates/custom/)
├── plugins/             # Installed plugins
└── backups/             # Configuration backups

~/.local/state/devex/    # Databases (datastore.db, state.db), undo, logs
~/.cache/devex/          # Installation and registry cache
```

### Can I use DevEx with existing configurations?

Yes. DevEx can:
- Import existing YAML, JSON, or tar bundle configurations from local files
- Merge with your current setup (`devex config import <file> --merge`)
- Detect already-installed applications
- Sync shared team configs from Git (`devex config team sync <repo-url>`)

### How do I share configurations with my team?

```bash
# Export configuration as a compressed tar bundle
devex config export --no-tui --bundle --compress --output team-config.tar.gz

# Team members import it
devex config import team-config.tar.gz --merge
```

You can also use `devex config team` or custom templates (`devex template custom`).

### Can I customize which applications get installed?

Yes. You can:
- Use `devex add` to browse, search, or define custom applications
- Edit configuration files directly under `~/.config/devex/config/`
- Create custom templates with `devex template custom create`
- Install specific categories with `devex install --categories`
- Override install channels with `stack:` / `channels:` in `config.yaml` or `--channel`

## Usage

### Do I need to run DevEx as root/administrator?

Do not run DevEx as root unnecessarily. Whether `sudo` is needed depends on what you install:
- **User-scoped installers** (`mise`, `npm`, `pnpm`, user-scope `curlpipe` scripts): install to your home directory without `sudo`
- **System package managers** (`apt`, `dnf`, `pacman`): require `sudo`

### Can I run DevEx in automated scripts?

Yes. DevEx supports non-interactive mode:
```bash
# Non-interactive installation
devex install --non-interactive

# Dry-run for testing
devex install --dry-run

# JSON output for parsing
devex status --all --format json
```

### How do I update applications installed by DevEx?

```bash
# Refresh package metadata
devex update

# Upgrade configured applications
devex upgrade

# Upgrade specific applications
devex upgrade Docker "Visual Studio Code"

# Update DevEx itself
devex self-update
```

### Can I undo changes made by DevEx?

Yes. DevEx includes backups, undo, rollback, and uninstall:
```bash
# Create backup before changes
devex config backup create --no-tui --description "Before experiment"

# Restore from backup
devex config backup restore <backup-id>

# Undo recent configuration changes
devex undo

# Uninstall an application
devex uninstall --app <app-name>
```

## Templates

### What templates are available?

Built-in templates include `ai-assisted`, `backend`, `data-science`, `databases`, `devops`, `factorio-server`, `full-stack`, `game-development`, `mobile`, `server-stack`, and `web-development`.

See all templates with `devex template list`.

### Can I create custom templates?

Yes:
```bash
# Create from current configuration
devex template custom create my-stack

# Export for sharing
devex template custom export my-stack --output my-stack.zip
```

### How do I update templates?

Built-in templates are part of the DevEx binary, so updating DevEx updates them:

```bash
# Get newer built-in templates (or update DevEx with your package manager)
devex self-update

# Record the built-in template versions shipped with this release
devex template update --all
```

`devex template update` never downloads or replaces template files. Custom templates are managed with `devex template custom`.

## Troubleshooting

### DevEx command not found after installation

Add `~/.local/bin` (or `~/.local/share/devex/bin` for manual tarball installs) to your PATH:
```bash
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.bashrc
source ~/.bashrc
```

### Package installation fails

Try these solutions:
```bash
# Refresh package metadata
devex update

# Try a different install channel (when the app offers one)
devex install neovim --channel flatpak

# Install with verbose output
devex install Docker --verbose

# Inspect platform and status
devex platform
devex status --all --verbose
```

### Configuration validation errors

```bash
# Get detailed error information
devex config validate --verbose

# Restore from a backup or reinitialize defaults
devex config backup list
devex config backup restore <backup-id>
```

### TUI looks broken or garbled

```bash
# Use non-interactive mode (disables the TUI)
devex install --non-interactive

# Check terminal capabilities
echo $TERM
tput colors
```

## Performance

### How can I speed up installations?

```bash
# Increase concurrent installations (default is 1)
devex install --install-concurrency 4

# Check cache stats
devex cache stats

# Clean old cache files
devex cache cleanup --no-tui --max-age 720h
```

### DevEx is using too much disk space

```bash
# Check cache usage
devex cache stats

# Clean cache by size or age
devex cache cleanup --no-tui --max-size 500MB --max-age 336h

# Remove unused applications
devex uninstall --app <app-name>
```

## Security

### Is DevEx safe to use?

DevEx follows security best practices:
- **Checksum and signature verification**: CLI and plugin downloads are verified with SHA-256 checksums (and Cosign Sigstore bundles when `cosign` is available)
- **Preview before changes**: `--dry-run` plans packages, hooks, and config file copies before applying
- **Open source**: All code is public and reviewable
- **Local-first**: No personal data or usage telemetry is collected

### Does DevEx collect any data?

No. DevEx does not collect or transmit personal data or usage statistics.

### Can I verify DevEx downloads?

Yes. Releases include `devex_checksums.txt` (SHA-256) and `devex_checksums.txt.sigstore.json` (Cosign Sigstore bundle), built on GitHub Actions.

## Advanced Usage

### Can I use DevEx in Docker containers?

Yes:
```dockerfile
# Install DevEx in container
RUN curl -fsSL https://get.devex.sh/install | bash -s -- --no-setup

# Initialize a profile and install non-interactively
RUN ~/.local/bin/devex init --profile backend
RUN ~/.local/bin/devex install --non-interactive
```

### Can I integrate DevEx with CI/CD?

Yes:
```yaml
# GitHub Actions example
- name: Setup development environment
  run: |
    curl -fsSL https://get.devex.sh/install | bash -s -- --no-setup
    export PATH="$HOME/.local/bin:$PATH"
    devex config import .devex-config.yaml
    devex install --non-interactive
```

### Can I extend DevEx with plugins?

Yes. DevEx uses standalone checksum-verified plugins managed with `devex plugin`:
```bash
devex plugin list
devex plugin search
devex plugin install tool-stackdetector
```
Plugins are built with `packages/plugin-sdk` and declare their metadata in `metadata.yaml`.

### How do I contribute to DevEx?

- **Report bugs**: GitHub Issues
- **Suggest features**: GitHub Discussions
- **Contribute code**: Pull Requests welcome
- **Improve docs**: Documentation contributions
- **Share templates**: Community template sharing

## Comparison with Other Tools

### DevEx vs Homebrew

| Feature | DevEx | Homebrew |
|---------|-------|----------|
| Platforms | Linux, macOS, Windows | macOS, Linux |
| Package Managers | Multiple (apt, brew, mise, snap, flatpak, etc.) | Homebrew only |
| Configuration | YAML files | Brewfile |
| Templates | Built-in + custom | Manual |
| Team Sharing | Built-in | Manual scripts |
| TUI | Yes | No |

### DevEx vs Ansible

| Feature | DevEx | Ansible |
|---------|-------|---------|
| Focus | Development environments | General automation |
| Complexity | Simple YAML | Complex playbooks |
| Learning Curve | Low | High |
| Desktop Apps | Built-in | Custom playbooks |
| Team Onboarding | Built-in | Custom playbooks |

### DevEx vs dotfiles

| Feature | DevEx | dotfiles |
|---------|-------|----------|
| Applications | Automated installation | Manual management |
| Cross-platform | Built-in | Custom scripting |
| Team Sharing | Templates + bundles | Git repositories |
| Maintenance | `devex update` / `upgrade` | Manual scripts |
| New Machine Setup | Guided `devex setup` | Custom bootstrap |

## Getting More Help

### Where can I find more information?

- **Documentation**: https://docs.devex.sh
- **Command help**: `devex help` or `devex <command> --help`
- **GitHub Issues**: https://github.com/jameswlane/devex/issues
- **GitHub Discussions**: https://github.com/jameswlane/devex/discussions

### How do I report bugs?

1. Check existing issues: https://github.com/jameswlane/devex/issues
2. Gather platform information: `devex platform`
3. Include steps to reproduce
4. Add relevant configuration files
5. Mention your DevEx version: `devex --version`

### How do I request features?

Start a discussion: https://github.com/jameswlane/devex/discussions
- Describe the use case
- Explain current limitations
- Suggest possible solutions

## Can coding agents use DevEx?

Yes. DevEx ships an Agent Skill (`apps/cli/internal/agentskills/devex/SKILL.md`
in the source tree) that teaches agents to discover applications, preview with
`--dry-run`, ask the user for approval, and only then run
`devex install APP --non-interactive`. It never runs `sudo` or `--force` on the
user's behalf.

---

*Don't see your question here? Check the [full documentation](overview) or ask in our [community discussions](https://github.com/jameswlane/devex/discussions).*
