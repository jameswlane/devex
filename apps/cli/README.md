# DevEx CLI

[![Go Version](https://img.shields.io/github/go-mod/go-version/jameswlane/devex/apps/cli)](https://golang.org/)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![Build Status](https://img.shields.io/github/actions/workflow/status/jameswlane/devex/ci.yml?branch=main)](https://github.com/jameswlane/devex/actions)

Enterprise-grade CLI tool for streamlined development environment setup and management across Linux, macOS, and Windows. Built with modern Go patterns using Cobra + Viper architecture.

## 🚀 Features

- **🔌 Plugin Architecture**: 42 specialized plugins for package managers, desktop environments, system setup, and tools
- **⚡ Cross-Platform**: Native support for Linux distributions, macOS, and Windows
- **🏢 Enterprise Patterns**: Cobra CLI framework with Viper configuration management
- **🎯 Smart Detection**: Automatic platform, distribution, and desktop environment detection
- **📋 12-Factor Config**: Hierarchical configuration (flags > env > config > defaults)
- **🛡️ Quality Gates**: Comprehensive testing with Ginkgo BDD and security scanning

## 📦 Supported Package Managers

### Linux Package Managers
- **Debian/Ubuntu**: apt, deb
- **Fedora/RHEL**: dnf, rpm  
- **Arch Linux**: pacman, yay
- **openSUSE**: zypper
- **Gentoo**: emerge
- **Void Linux**: xbps
- **Solus**: eopkg
- **Alpine**: apk

### Universal Package Managers
- **flatpak**: Cross-distribution app distribution
- **snap**: Ubuntu's universal packages
- **appimage**: Portable application format
- **docker**: Containerized applications
- **pip**: Python package manager
- **mise**: Multi-language version manager

### Cross-Platform
- **brew**: macOS and Linux package manager
- **curlpipe**: Direct download installer

### Nix Ecosystem
- **nixpkgs**: Nix package manager
- **nixflake**: Nix flakes for reproducible builds

## 🖥️ Desktop Environment Support

- **GNOME**: Extensions, themes, and configuration
- **KDE Plasma**: Widgets, themes, and settings
- **XFCE**: Lightweight desktop customization
- **MATE**: Traditional desktop environment
- **Cinnamon**: Modern desktop with classic paradigms
- **LXQt**: Lightweight Qt desktop
- **Budgie**: Modern, elegant desktop
- **Pantheon**: Elementary OS desktop
- **COSMIC**: System76's new Rust-based desktop

## 🏗️ Architecture

### CLI Framework
```
apps/cli/
├── cmd/                # CLI entry point (main.go)
├── internal/           # Application code
│   ├── commands/       # Cobra command implementations
│   ├── config/         # Configuration loading and validation
│   ├── installers/     # Package manager and plugin orchestration
│   ├── bootstrap/      # Plugin discovery, download, and execution
│   ├── datastore/      # SQLite datastore and repositories
│   ├── tui/            # Interactive terminal UI
│   └── types/          # Core data structures
├── config/             # Embedded default YAML configurations
│   ├── applications/
│   ├── environments/
│   ├── desktop/
│   └── system/
├── migrations/         # SQLite database migrations
└── Taskfile.yml        # Development automation
```

### Configuration System
DevEx follows 12-Factor App configuration principles:

1. **Command-line flags** (highest precedence)
2. **Environment variables** (`DEVEX_*`)
3. **Configuration files** (`~/.config/devex/config.yaml`)
4. **Default values** (lowest precedence)

### Running under sudo

Under `sudo` on Linux or macOS, DevEx uses the invoking user's (`SUDO_USER`)
config, data, state, and cache directories, and everything it creates in them
belongs to that user. `~` and `$HOME` in `config_files` and dotfiles mean that
user's home, and `devex undo` restores that user's files. Install hooks'
`systemd_user` units belong to that user too, and
`shell_init`, `alias` and `path` entries go into the startup file of that user's login
shell, which is also the default for `devex setup`. On uninstall, DevEx also
restores that user's backed-up configuration files and removes the app's
`shell_init`, `alias` and `path` entries from their startup files as that user. mise,
the tools it installs, its settings, its `mise activate` shell line, global
npm apps using Node.js from that user's mise, and AppImages (with their desktop
entries) on Linux also install in that user's home and belong to that user,
while `runtime_deps` still install as root. Copies
that an earlier `sudo devex` run left in `/root` are not moved or removed and
can be deleted by hand. A later `sudo devex` run also
repairs root-owned DevEx directories left by an older version, except symlinked
ones, which need `sudo chown -RH`.

### Automated setup shell

Automated setup uses the basename of `$SHELL` (under `sudo`, the invoking user's login shell), falling back to `bash` when it is unset or unsupported. Override it with `devex setup --non-interactive --shell=fish`, or set the following in `~/.config/devex/config.yaml`:

```yaml
setup:
  shell: fish
```

The supported values are `bash`, `zsh`, `fish`, and `powershell` on Windows. `--shell` takes precedence over `DEVEX_SETUP_SHELL` and the `setup.shell` configuration key. For install hooks (`shell_init`, `alias`, and `path`), leaving `SHELL` unset on Windows targets PowerShell (each installed edition's profile).

## 🚀 Quick Start

### Installation
```bash
# One-line installation
curl -fsSL https://get.devex.sh/install | bash

# Or install locally for development
cd apps/cli
task install
```

### Bare command behavior

Running `devex` starts guided setup only when stdin and stdout are terminals,
interactive mode is enabled, and the DevEx datastore has no tracked applications.
An environment with tracked applications is treated as already set up. Otherwise,
including `devex </dev/null`, pipes, CI, `TERM=dumb`, or non-interactive configuration,
it prints short next steps and exits successfully without prompting or downloading
plugins. Run `devex setup` explicitly to repeat setup; use
`devex install --non-interactive` for automated installation.

### Basic Usage
```bash
# Install development environment
devex install

# Install specific categories
devex install --categories "Development Tools","Databases"

# List available applications
devex list available

# Inspect detected platform and package managers
devex platform

# Show current configuration
devex config show
```

## Datastore compatibility

Startup validates and applies embedded SQLite migrations before commands run. See
[datastore schema compatibility and recovery](migrations/README.md) for supported
versions, legacy upgrades, and recovery after a failed migration.

## 💻 Development

### Prerequisites
[mise](https://mise.jdx.dev) installs Go, Task, golangci-lint, Ginkgo and the other tools at the versions in `.mise.toml`. From the repository root:

```bash
mise trust
mise install
cd apps/cli
```

If mise isn't activated in your shell, put `mise exec --` in front of the commands below, for example `mise exec -- task test`.

### Development Workflow
```bash
# Default workflow (lint + test)
task

# Development commands
task build:local    # Build for local testing
task test          # Run every test except the end-to-end ones
task lint          # Run golangci-lint
task lint:fix      # Auto-fix linting issues
task vulncheck     # Security vulnerability check

# Install locally
task install
```

On Linux and macOS, `task lint` runs `golangci-lint run --build-tags=e2e` (and `task lint:fix` adds `--fix`). Because `test/e2e` uses Unix system calls, on Windows `task lint` runs native `golangci-lint run`, then `golangci-lint run --build-tags=e2e ./test/e2e-native ./test/e2e-try`, then `GOOS=linux golangci-lint run --build-tags=e2e` (and `task lint:fix` adds `--fix` to all three).

### Testing Framework
DevEx uses **Ginkgo BDD** exclusively for testing:

```go
var _ = Describe("Install Command", func() {
    var (
        installer *mocks.MockInstaller
        cmd       *cobra.Command
    )
    
    BeforeEach(func() {
        installer = mocks.NewMockInstaller()
        cmd = NewInstallCommand(installer)
    })
    
    Context("when installing applications", func() {
        It("should install default applications", func() {
            err := cmd.Execute()
            Expect(err).ToNot(HaveOccurred())
            Expect(installer.InstallCalls).To(HaveLen(3))
        })
    })
})
```

### Adding New Commands
Use cobra-cli for consistent command generation:

```bash
# Install cobra-cli
go install github.com/spf13/cobra-cli@latest

# Generate new command
cobra-cli add [command]

# Generate child command
cobra-cli add [child] -p [parent]
```

## 🔌 Plugin Development

DevEx uses a modular plugin system with 42 specialized plugins:

### Plugin Interface
```go
type Installer interface {
    Install(ctx context.Context, app types.CrossPlatformApp) error
    Uninstall(ctx context.Context, app types.CrossPlatformApp) error
    IsInstalled(ctx context.Context, app types.CrossPlatformApp) (bool, error)
    GetName() string
    GetPriority() int
    CanInstall(app types.CrossPlatformApp) bool
}
```

### Plugin Commands
```bash
# Check plugin changes
lefthook run plugin-check

# Build all changed plugins
lefthook run plugin-build

# Test specific plugin
lefthook run plugin-test [plugin-name]
```

## 🛡️ Quality & Security

### Quality Gates
- **golangci-lint**: Comprehensive Go linting
- **Ginkgo BDD**: Behavior-driven testing
- **govulncheck**: Security vulnerability scanning
- **lefthook**: Git hooks for quality enforcement

### Security Best Practices
- Context-aware command execution
- Input validation for shell commands
- Minimal but essential security patterns
- Secure configuration file handling

## 📚 Configuration Examples

### Application Configuration (`~/.config/devex/config/applications/development/vscode.yaml`)
```yaml
name: Visual Studio Code
description: Source-code editor developed by Microsoft
category: Development Tools
role: desktop-apps
default: false
verify:
  binary: code
install:
  - provider: apt
    platforms: [debian, ubuntu]
    official: true
    apt:
      packages: [code]
      sources:
        - name: vscode
          uri: https://packages.microsoft.com/repos/code
          suites: [stable]
          components: [main]
          key_url: https://packages.microsoft.com/keys/microsoft.asc
          key_fingerprint: BC528686B50D79E339D3721CEB3E94ADBE1229CF
  - provider: brew
    platforms: [macos]
    official: true
    brew:
      packages: [visual-studio-code]
      cask: true
  - provider: winget
    platforms: [windows]
    official: true
    winget:
      packages: [Microsoft.VisualStudioCode]
```

### System Configuration (`~/.config/devex/config/system/git.yaml`)
```yaml
name: "Your Name"
email: "your.email@example.com"
aliases:
  co: "checkout"
  br: "branch"
  st: "status"
settings:
  init.defaultBranch: main
  pull.rebase: true
```

## 🚀 Release Management

DevEx uses automated releases with semantic versioning:

- **GoReleaser**: Multi-platform binary builds
- **GitHub Actions**: Automated testing and deployment
- **Semantic Commits**: Conventional commit-based versioning

### Commit Conventions
```bash
# Feature (minor version)
git commit -m "feat: add new package manager support"

# Bug fix (patch version)
git commit -m "fix: resolve installation issue on Ubuntu"

# Breaking change (major version)
git commit -m "feat!: redesign configuration system"
```

## 📖 Documentation

- **[Main Documentation](https://docs.devex.sh)**: Comprehensive user guides
- **[API Reference](https://pkg.go.dev/github.com/jameswlane/devex/apps/cli)**: Go package documentation
- **[Plugin Development](https://docs.devex.sh/docs/guides/plugin-authoring)**: Plugin creation guide
- **[Contributing](../../.github/CONTRIBUTING.md)**: Development guidelines

## 🤝 Contributing

1. Fork the repository
2. Create a feature branch: `git checkout -b feat/your-feature`
3. Make your changes following our coding standards
4. Run tests: `task test && task lint`
5. Commit with conventional commits: `git commit -m "feat: your feature"`
6. Push and create a Pull Request

## Agent skill

`internal/agentskills/devex/SKILL.md` is the canonical [Agent Skill](https://agentskills.io)
for coding agents using DevEx. It's tested against the real Cobra tree
(`internal/agentskills`): every `devex ...` example must resolve to a real
command with valid flags and arguments, installs and removals must be previewed
with `--dry-run`, and examples must never use `--force` or `sudo`.

**When you add, rename or remove a command or flag, or change help text the
skill relies on, update `SKILL.md` in the same pull request.** `task test` fails
if an example no longer matches the CLI.

## CLI self-update

Run `devex self-update --check` to check for a release or `devex self-update` to
install it. See the [self-update reference](https://docs.devex.sh/docs/cli-reference/self-update)
for notification settings, verification, and rollback.

## 📄 License

This project is licensed under the [Apache-2.0 License](../../LICENSE).

---

<div align="center">

**[Install DevEx](https://devex.sh)** • **[Documentation](https://docs.devex.sh)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>

## Package metadata refresh and upgrades

Use `devex update [apps...]` to refresh repository metadata once per selected
manager, and `devex upgrade [apps...]` to upgrade only selected application
packages. Use `--categories "Development Tools","Databases"` instead of names. Without a selection,
these commands use configured applications (catalog defaults if no configuration
exists). Repeated managers and packages are deduplicated. An application that a
saved `conflict_choices:` entry leaves out is skipped, unless it is already
installed.

An application the catalog pins is reinstalled when the installed version differs
from the pin, with the same checks as an install. This includes entries that
install hooks set up, such as Antigravity and amux: they declare the version in
`curlpipe.options.version`. If the upgrade fails, the old version is kept.
An unpinned `.deb` or AppImage that is byte for byte the installed one is not
reinstalled.

```sh
devex update git
devex upgrade git curl --dry-run
devex upgrade --categories "Development Tools" --non-interactive
CI=true devex upgrade git
```

`--dry-run` prints the planned plugin command, operands, and corresponding
native commands without downloading plugins or running the maintenance
operation; execution sends a protocol v2 request. Both commands, dry runs
included, first check `plugins.yaml` and each catalog provider section against
the installed plugins' schemas, as `devex install` does, and stop on an unknown
or invalid key. Reading a schema can query an installed plugin. APT upgrades include a metadata
refresh, then `apt-get install --only-upgrade -y` for the selected packages.
Native argv excludes the platform-dependent elevation wrapper. System managers
request elevation through the SDK; Nix runs as the user. Unattended execution
uses non-prompting elevation and closes stdin. The existing `--non-interactive`,
`DEVEX_NONINTERACTIVE=1`, and CI policies apply.

| Manager | `update` (metadata only) | `upgrade` (selected packages) |
| --- | --- | --- |
| APT | Yes | Yes, with `--only-upgrade` after metadata refresh |
| DNF | Yes, `makecache` | Yes |
| Zypper | Yes, `refresh` | Yes, native `update` |
| XBPS | Yes, `--sync` | Yes |
| Eopkg | Yes, `update-repo` | Yes |
| Emerge | Yes, `--sync` | Unsupported: plugin upgrades all of `@world` |
| APK | Yes | Unsupported: plugin ignores selected package arguments |
| Snap | Unsupported: plugin `update` upgrades packages | Yes, `refresh` |
| Nixpkgs | Unsupported by plugin | Yes, `nix-env --upgrade` |
| Other managers | Unsupported through these commands | Unsupported through these commands |

Unsupported operations fail explicitly; no system-wide upgrade is substituted.
Other supported managers continue after failures. Each manager's result is
reported and any failure produces a nonzero exit, including unsupported dry-run
selections. A failed transaction may have partially completed; no rollback is
claimed. These commands do not run install hooks, add dependencies, or apply
shell/desktop configuration.

APT targeted upgrades use the standard protocol v2 `upgrade` command with
explicit package items (`apt-get install --only-upgrade -y`). Plugins speaking
an older protocol API version are automatically updated from the registry when
online, or rejected with an outdated protocol API version error offline.

## Runtime logging

`--log-level debug|info|warn|error` controls runtime log severity (default:
`info`). Flags override `DEVEX_LOG_LEVEL`, which overrides `log-level` in
`config.yaml`. Logs normally go to the DevEx log directory; `debug` also
mirrors diagnostics to stderr. `--verbose` (`-v`, or `DEVEX_VERBOSE=true`)
selects debug logging when no explicit log level is configured. Legacy
`DEVEX_DEBUG=true` and `DEBUG=true` remain supported as lower priority
aliases for `DEVEX_VERBOSE`.

`--quiet` (`-q`, `DEVEX_QUIET=true`, or `quiet: true` in configuration) takes
precedence over verbosity. It keeps error logs while suppressing routine log
messages, progress emitted through the logging helpers, and update notifications.
Command results (including JSON), consent previews and prompts remain visible;
quiet does not grant consent or enable unattended installation. Actionable
errors remain on stderr and in the log file. Diagnostic helpers write warnings
and errors to stderr so they do not corrupt `--format json` stdout.

### Validate shipped configurations

From `apps/cli`, run `go run ./internal/tools/configcheck` to reproduce CI's
whole-catalog check. It walks every YAML file in `config/` and
`assets/templates/`, uses the runtime configuration and template loaders and
validators, and checks catalog app references, declared install methods,
manifest files, and local config/theme assets. Errors include the source file
and field and return a nonzero exit status. Native package dependencies remain
native packages; any provider not declared by a plugin manifest is reported as an unknown-provider error.

This command is read-only: it does not install packages, execute template
steps, generate SSH keys, or apply user configuration. Missing optional asset
references have been removed from the shipped catalog; existing user files
are unaffected. Remote URLs and native package availability are not tested.
Schema validation follows runtime types, including intentionally open maps in
legacy environment, system, and desktop templates. Debian/Ubuntu is the CI
execution target; installation checks for other platforms remain deferred.
