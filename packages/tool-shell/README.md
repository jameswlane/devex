# DevEx Shell Tool Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![Shell](https://img.shields.io/badge/Shell-Configuration-4EAA25?logo=gnubash)](https://www.gnu.org/software/bash/)

Shell configuration and management plugin for DevEx. Provides comprehensive setup for Bash, Zsh, Fish, and other shells with framework integration and optimization.

## 🚀 Features

- **🐚 Multi-Shell Support**: Bash, Zsh, Fish, and PowerShell configuration
- **🎨 Framework Integration**: Oh My Zsh, Prezto, Fish frameworks
- **⚡ Performance Optimization**: Fast startup and efficient configurations
- **🔧 Plugin Management**: Shell plugin installation and management
- **🎯 Prompt Customization**: Modern, informative shell prompts
- **🔄 Environment Management**: PATH, aliases, and environment variables

## 📦 Supported Shells

### Shell Types
- **Bash**: Traditional Unix shell with modern enhancements
- **Zsh**: Extended shell with powerful features and plugins  
- **Fish**: User-friendly shell with smart defaults
- **PowerShell**: Cross-platform PowerShell Core
- **Dash**: Lightweight POSIX shell for scripts

### Framework Support
- **Oh My Zsh**: Popular Zsh framework with plugins and themes
- **Prezto**: Fast Zsh configuration framework
- **Oh My Fish**: Fish shell framework
- **Starship**: Cross-shell prompt customization

## 🚀 Quick Start

```bash
# Set up a specific shell
devex plugin run tool-shell setup --shell=zsh

# Change your login shell
devex plugin run tool-shell switch --shell=zsh

# View shell configuration status
devex plugin run tool-shell config

# Back up shell configuration files
devex plugin run tool-shell backup
```

## Backup

`devex plugin run tool-shell backup` copies your shell configuration into a
timestamped directory under `$DEVEX_DATA_DIR/backups/shell/<timestamp>`
(defaulting to `~/.local/share/devex/backups/shell/<timestamp>` on Linux and
macOS):

- **Bash**: `~/.bashrc`, `~/.bash_profile`, `~/.profile`
- **Zsh**: `~/.zshrc`, `~/.zprofile`, `~/.zshenv`
- **Fish**: `~/.config/fish/config.fish` and `~/.config/fish/functions` (copied recursively)

Each backup gets its own directory: a second one made in the same second is
named `<timestamp>-2`. If `$DEVEX_DATA_DIR` is inside the fish functions
directory, its `backups` directory is left out of the copy.

Copied files keep their original permissions. Anything that can't be copied, such
as a broken link, is skipped with a warning.

## Oh My Zsh

`devex setup` runs this command when you choose Zsh and opt in to Oh My Zsh:

```bash
devex plugin run tool-shell oh-my-zsh install --theme=robbyrussell --plugins=git,docker
```

It clones Oh My Zsh at a pinned commit into `~/.oh-my-zsh` if it isn't there,
creates the bundled Zsh defaults (`rc`, `shell`, `aliases`, `init`) under
`$DEVEX_DATA_DIR/defaults/zsh` if they are missing, and loads both from the DevEx
block in `~/.zshrc`. It never runs the Oh My Zsh install script and never
changes your login shell. When your own `~/.zshrc` lines already load Oh My Zsh,
it leaves the file alone. It refuses to run when `~/.zshrc` sets `ZSH` to another
directory.

Under organization `sources` rules, the clone needs
`https://github.com/ohmyzsh/ohmyzsh.git`. Once `~/.oh-my-zsh` exists, the command
downloads nothing and passes any allow list.

`devex plugin run tool-shell describe oh-my-zsh install ...` prints the same
changes as JSON without making them, and setup shows them on its Confirmation
screen. On success the command emits a protocol v2 result whose `data.undo`
lists the clone and files it created. `devex setup` records those with its rc
snapshot, so `devex undo` can remove exactly those; running the plugin directly
records nothing to undo.

Under `sudo`, the plugin's `setup`, `backup`, and `oh-my-zsh` commands run as
the invoking user (`SUDO_USER`), so that user owns the files they write. Running
as root without an invoking user sets up root's own home directory.

`switch` uses `sudo` to run `chsh` for the invoking user (`SUDO_USER` when run
under `sudo`). Running as root without an invoking user changes root's own
login shell.

## 🚀 Platform Support

- **Linux**: All distributions
- **macOS**: 10.15+, 11+, 12+, 13+, 14+  
- **Windows**: PowerShell Core, WSL

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).
