# DevEx Shell Tool Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![Shell](https://img.shields.io/badge/Shell-Configuration-4EAA25?logo=gnubash)](https://www.gnu.org/software/bash/)

Shell configuration and management plugin for DevEx. Supports Bash, Zsh (with optional Oh My Zsh), Fish, and Windows PowerShell / PowerShell 7 profiles and modules.

## 🚀 Features

- **🐚 Multi-Shell Support**: Bash, Zsh, Fish, and PowerShell (Windows PowerShell 5.1 and PowerShell 7+)
- **🎨 Framework Integration**: Optional Oh My Zsh setup for Zsh
- **📦 PowerShell Modules**: `CurrentUser` module management on Windows from a trusted gallery
- **🔄 Managed Blocks**: Safe `# >>> devex >>>` startup blocks, backups, and undo support

## 📦 Supported Shells

### Shell Types
- **Bash**: `~/.bashrc`
- **Zsh**: `~/.zshrc` (with optional Oh My Zsh)
- **Fish**: `~/.config/fish/config.fish`
- **PowerShell** (Windows): PowerShell 7 or later and Windows PowerShell 5.1 (`$PROFILE.CurrentUserCurrentHost`)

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

# PowerShell on Windows (pass --shell=powershell when SHELL is unset)
devex plugin run tool-shell setup --shell=powershell
devex plugin run tool-shell config --shell=powershell
devex plugin run tool-shell backup --shell=powershell
devex plugin run tool-shell powershell-modules apply
devex plugin run tool-shell powershell-modules remove
```

## Backup

`devex plugin run tool-shell backup` copies your shell configuration into a
timestamped directory under `$DEVEX_DATA_DIR/backups/shell/<timestamp>`
(defaulting to `~/.local/share/devex/backups/shell/<timestamp>` on Linux and
macOS, and `%LOCALAPPDATA%\DevEx\backups\shell\<timestamp>` on Windows):

- **Bash**: `~/.bashrc`, `~/.bash_profile`, `~/.profile`
- **Zsh**: `~/.zshrc`, `~/.zprofile`, `~/.zshenv`
- **Fish**: `~/.config/fish/config.fish` and `~/.config/fish/functions` (copied recursively)
- **PowerShell** (Windows): each installed edition's `Microsoft.PowerShell_profile.ps1` copied into `powershell-7/` and `windows-powershell-5.1/`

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
login shell. `switch` does not support `powershell` on Windows.

## PowerShell (Windows)

PowerShell support covers Windows PowerShell 5.1 and PowerShell 7 or later on
Windows. DevEx asks each installed edition for `$PROFILE.CurrentUserCurrentHost`
so redirected OneDrive `Documents` folders are handled accurately.

- **`setup --shell=powershell`**: Writes default aliases (`ll`, `la`, `..`,
  `...`) and PSReadLine history deduplication into the `# >>> devex >>>` block
  of each installed edition's profile, preserving encoding and line endings and
  creating a one-time `.devex-bak-*` backup. Fails if the execution policy
  blocks profiles (`Restricted`, `AllSigned`, unreadable) or if the profile is a
  downloaded file with a Mark of the Web. Open a new PowerShell window to load
  the updated profile.
- **`config --shell=powershell`**: Prints each edition's profile path, whether
  DevEx entries are present, and any execution policy block. Fails when an
  edition is blocked.
- **`backup --shell=powershell`**: Copies each edition's profile into
  `powershell-7/` and `windows-powershell-5.1/` under the timestamped backup
  directory. Fails if it can't copy one of them.

### PowerShell modules

Configure modules under `plugins.tool-shell`:

```yaml
plugins:
  tool-shell:
    powershell_repository: PSGallery
    powershell_modules:
      - Terminal-Icons
      - name: PSFzf
        version: "2.5.22"
```

- **`powershell-modules apply`**: Installs listed modules for `CurrentUser` from
  `powershell_repository` (default `PSGallery`) across installed editions, and
  uninstalls DevEx-managed modules that were removed from `powershell_modules`
  or replaced by a newly pinned version (in reverse installation order). Skips
  editions whose PowerShell version is below a module's `PowerShellVersion`
  requirement, and fails if no installed edition satisfies it. During `describe`
  previews (such as `devex install --dry-run` and `devex setup`), edition discovery and
  gallery lookups share a 15-second limit. A partial preview keeps known changes and lists
  each unresolved module with a note that the lookup did not finish in time
  and asks you to try again, without promising versions. Source policy checks require a complete description.
- **`powershell-modules remove [module...]`**: Uninstalls DevEx-managed modules
  (all of them, or the named ones) in reverse installation order. Modules not
  installed by DevEx are left alone. If the same version is also installed outside
  the `CurrentUser` module folder, DevEx uninstalls neither copy.
  A module folder with `[`, `]` or a backtick in its path is refused, because
  PowerShellGet reads those as a pattern.

Refusal rules (things you must do by hand):

- **Execution policy**: DevEx never changes execution policy. If blocked, review
  `Get-ExecutionPolicy -List` and run
  `Set-ExecutionPolicy -Scope CurrentUser RemoteSigned`.
- **Untrusted repository**: DevEx never changes repository trust. Run
  `Set-PSRepository -Name <repo> -InstallationPolicy Trusted`.
- **NuGet provider**: DevEx never installs the NuGet package provider. If
  missing, run
  `Install-PackageProvider -Name NuGet -MinimumVersion 2.8.5.201 -Scope CurrentUser`.
- **Dependencies**: Every dependency must already be installed or listed in
  `powershell_modules` in the exact version the gallery resolves; otherwise the
  module is refused and the error names the version to list.

Ownership state is stored in `tool-shell/powershell-modules.json` under the
DevEx state directory. After an interrupted install, DevEx can't tell who
installed a module that is there, so the next run says so and leaves it alone.

You can also run module reconciliation from `devex install` with an optional
`provider: plugin` catalog entry:

```yaml
name: powershell-modules
description: Managed CurrentUser PowerShell modules
category: Development Tools
install:
  - provider: plugin
    platforms: [windows]
    plugin:
      packages: [tool-shell@0.4.0, powershell-modules, apply]
      options:
        uninstall_command: tool-shell@0.4.0 powershell-modules remove
```

`devex install` skips an entry that is already installed, so run
`powershell-modules apply` after you change the list.

## 🚀 Platform Support

- **Linux**: All distributions
- **macOS**: 13+  
- **Windows**: Windows PowerShell 5.1, PowerShell 7+, WSL

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).
