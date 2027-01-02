# Installation Guide

Get DevEx up and running on your system in just a few steps.

## Quick Installation

### Linux and macOS (Recommended)

The installer script downloads the latest release archive for your platform, verifies its SHA-256 checksum against `devex_checksums.txt`, installs the binary to `~/.local/bin/devex`, copies bundled resources to `~/.local/share/devex/`, updates your shell PATH, and offers to run `devex setup`:

```bash
curl -fsSL https://get.devex.sh/install | bash
```

Prerequisites: `curl`, `git`, and `unzip`. On a fresh Mac, DevEx offers to install Git with `xcode-select --install` when a command needs it, and offers Homebrew as its own item when a chosen application needs it (never without asking).

To install without running interactive setup, pass `--no-setup`:

```bash
curl -fsSL https://get.devex.sh/install | bash -s -- --no-setup
```

### Windows (Experimental)

DevEx offers to install Git with winget when a command needs it. During the download, DevEx shows progress in the terminal and reports when it is still waiting. If the install fails, the next step appears above winget's messages.

The installer saves DevEx as `%LOCALAPPDATA%\Programs\DevEx\bin\devex.exe` and adds it to your user `PATH`:

```powershell
irm https://get.devex.sh/install.ps1 | iex
```

## Manual Installation

Release archives are published on the [GitHub releases page](https://github.com/jameswlane/devex/releases) as `devex_<VERSION>_<OS>_<ARCH>.tar.gz` (archive names omit the leading `v`), alongside `devex_checksums.txt` and `devex_checksums.txt.sigstore.json`. Supported targets are `linux`, `darwin`, and `windows` on `amd64` and `arm64`.

### Linux and macOS

1. **Download and verify the release archive** (replace `VERSION`, OS, and architecture as needed):
   ```bash
   VERSION=0.3.0
   curl -fsSLO "https://github.com/jameswlane/devex/releases/download/v${VERSION}/devex_${VERSION}_linux_amd64.tar.gz"
   curl -fsSLO "https://github.com/jameswlane/devex/releases/download/v${VERSION}/devex_checksums.txt"
   sha256sum -c --ignore-missing devex_checksums.txt
   ```
   (On macOS, use `darwin_arm64` or `darwin_amd64` and `shasum -a 256 -c --ignore-missing devex_checksums.txt`.)

2. **Extract into `~/.local/share/devex`** (the archive contains `bin/devex` plus `assets/`, `config/`, and `help/`):
   ```bash
   mkdir -p ~/.local/share/devex
   tar -xzf "devex_${VERSION}_linux_amd64.tar.gz" -C ~/.local/share/devex
   ```

3. **Add `~/.local/share/devex/bin` to your PATH**:
   ```bash
   export PATH="$HOME/.local/share/devex/bin:$PATH"
   echo 'export PATH="$HOME/.local/share/devex/bin:$PATH"' >> ~/.bashrc
   ```
   (Use `~/.zshrc` for Zsh, or `set -gx PATH "$HOME/.local/share/devex/bin" $PATH` in `~/.config/fish/config.fish` for Fish.)

### Windows

1. Download `devex_<VERSION>_windows_amd64.tar.gz` (or `arm64`) and `devex_checksums.txt` from the [releases page](https://github.com/jameswlane/devex/releases)
2. Verify the SHA-256 hash with `Get-FileHash`
3. Extract with `tar -xzf` and add the extracted `bin` directory (containing `devex.exe`) to your user `PATH`

## Build from Source

### Prerequisites

- Go 1.27.5 or later (see `apps/cli/go.mod`)
- Git

### Build Steps

1. **Clone the repository**:
   ```bash
   git clone https://github.com/jameswlane/devex.git
   cd devex/apps/cli
   ```

2. **Build the binary**:
   ```bash
   go build -o devex ./cmd/main.go
   ```

3. **Install to a directory on your PATH**:
   ```bash
   mkdir -p ~/.local/bin
   mv devex ~/.local/bin/
   ```

## Post-Installation Setup

### Verify Installation

```bash
devex --version
devex paths
```

### Initialize DevEx

```bash
devex init
```

This creates the DevEx configuration directories (`~/.config/devex/` and `~/.local/share/devex/config/`) and writes your initial configuration.

### Test Installation

```bash
devex config validate
devex status --all
```

## System Requirements

### Minimum Requirements
- **OS**: Linux, macOS, or Windows 10/11 (experimental)
- **RAM**: 512 MB
- **Disk**: 100 MB for DevEx + space for applications
- **Network**: Internet connection for plugin and package downloads

### Supported Package Managers

DevEx uses package-manager plugins based on your platform and channel preferences:

- **Linux**: apt (stable), dnf, yum, pacman, yay, zypper, apk, emerge, eopkg, xbps, deb, rpm, flatpak, snap, appimage, brew, nixpkgs, nixflake
- **macOS**: brew, mas (Mac App Store), macports, vendor, nixpkgs, nixflake
- **Windows**: winget, chocolatey, scoop, vendor, windows-feature
- **Cross-platform**: mise, npm, pnpm, pip, docker, curlpipe

## Troubleshooting Installation

### Permission Issues

The installer installs to `~/.local/bin/devex` without `sudo`. If an older `sudo devex` run left root-owned files in your DevEx directories, repair ownership:

```bash
sudo chown -R "$USER": ~/.config/devex ~/.local/share/devex ~/.local/state/devex ~/.cache/devex
chmod +x ~/.local/bin/devex
```

### Network Issues

If downloads fail behind a proxy, export `https_proxy` / `http_proxy` before running the installer:

```bash
export https_proxy=http://your-proxy:port
export http_proxy=http://your-proxy:port
curl -fsSL https://get.devex.sh/install | bash
```

### PATH Issues

If `devex` is not found after installation:

```bash
# Check where the binary is installed
ls -la ~/.local/bin/devex ~/.local/share/devex/bin/devex

# Add ~/.local/bin to PATH (or ~/.local/share/devex/bin for manual tarball installs)
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.bashrc
source ~/.bashrc
```

## Updating DevEx

### Automatic Update

```bash
devex self-update
```

`devex self-update` downloads the release archive, verifies its SHA-256 checksum (and Cosign Sigstore bundle when `cosign` is installed), and replaces the binary. Use `devex self-update --check` to inspect available updates or `--rollback` to restore `devex.previous`.

### Manual Update

Follow the same manual installation steps with the newer release version.

## Uninstalling DevEx

### Remove Binary

```bash
rm -f ~/.local/bin/devex
```

### Remove Configuration, Data, State, and Cache

```bash
rm -rf ~/.config/devex/ ~/.local/share/devex/ ~/.local/state/devex/ ~/.cache/devex/
```

## Next Steps

- Read the [Quick Start Guide](quick-start) to begin using DevEx
- Explore [Command Reference](commands) for all available commands
- Join our [community](https://github.com/jameswlane/devex/discussions) for support

---

*Need help? Check our [Troubleshooting Guide](troubleshooting) or open an issue on GitHub.*
