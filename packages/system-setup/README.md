# DevEx System Setup Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../../LICENSE)
[![System](https://img.shields.io/badge/System-Setup-28A745?logo=linux)](https://github.com/jameswlane/devex)

Core system configuration and optimization plugin for DevEx. Provides essential system setup, security hardening, and performance optimization for development environments.

## 🚀 Features

- **⚙️ System Configuration**: Essential system settings and optimizations
- **🛡️ Security Hardening**: Firewall, user permissions, and security policies
- **🚀 Performance Tuning**: Memory management, I/O optimization, and caching
- **🔧 Development Tools**: Core development utilities and dependencies
- **📊 System Monitoring**: Health checks and performance monitoring
- **🔄 Service Management**: System service configuration and management

## 📦 System Components

### Core Configuration
- **User Management**: Developer user setup with appropriate permissions
- **System Limits**: File descriptors, process limits, and memory settings
- **File System**: Mount points, permissions, and directory structure
- **Network**: DNS, hosts file, and network optimization
- **Time & Locale**: Timezone, locale, and system clock configuration

### Security Features
- **Firewall Setup**: UFW, iptables configuration for development
- **SSH Hardening**: Secure SSH configuration and key management
- **User Permissions**: Sudo configuration and group memberships
- **Service Security**: Disable unnecessary services and ports

### Performance Optimization
- **Memory Management**: Swap configuration and memory optimization
- **I/O Performance**: Disk scheduling and file system tuning
- **CPU Scaling**: Power management and performance governors
- **Cache Optimization**: System and application cache tuning

## 🚀 Quick Start

```bash
# Run complete system setup
devex system-setup configure

# Security hardening
devex system-setup security --enable-firewall --harden-ssh

# Performance optimization
devex system-setup performance --optimize-memory --tune-io

# Install development essentials
devex system-setup essentials --build-tools --version-control
```

## 🔧 Configuration

```yaml
# ~/.devex/system-setup.yaml
system:
  user:
    groups: ["docker", "sudo", "wheel"]
    shell: "/bin/zsh"
    
  security:
    firewall: true
    ssh_hardening: true
    fail2ban: true
    
  performance:
    swappiness: 10
    vm_dirty_ratio: 15
    io_scheduler: "mq-deadline"
    
  services:
    enable: ["docker", "ssh"]
    disable: ["cups", "bluetooth"]
```

## 🧭 macOS Dock

`devex plugin run system-setup dock` orders and removes Dock items from the `dock:`
section of `system/macos/config.yaml`. DevEx reads
`~/.config/devex/config/system/macos/config.yaml` first, then the shipped
defaults; `--config FILE` reads another file.

```yaml
dock:
  replace: false          # true: the Dock holds only the listed items
  apps:                   # ordered; absolute paths or ~/
    - /Applications/Safari.app
    - /System/Applications/Utilities/Terminal.app
  folders:                # ordered; shown right of the divider
    - ~/Downloads
  remove:
    - /System/Applications/Music.app
```

- Listed apps and folders come first, in the given order. Other items keep
  their current order after them, except those under `remove`. Spacers and
  other tiles without a path are kept unless `replace` is true.
- A listed path that does not exist is skipped with a warning.
- Without `--apply` the command only prints the current and planned Dock.
  `--dry-run` (or `DEVEX_DRY_RUN=true`) does the same with `--apply`.
- `devex --dry-run plugin run system-setup dock --apply` also previews:
  DevEx passes its dry-run setting to the plugin as `DEVEX_DRY_RUN=true`.
- Paths are matched by file identity, so `/Applications/Safari.app` matches
  the Cryptex path macOS stores for Safari.
- Unknown keys under `dock:` are rejected, so a typo cannot empty the Dock.
- When the Dock already matches, nothing is written and the Dock is not
  restarted, so reruns are safe.
- Before each change the command saves `defaults export com.apple.dock` to
  `~/.local/share/devex/backups/system/com.apple.dock-<time>.plist`, writes
  the new preferences with `defaults import com.apple.dock`, and runs
  `killall Dock`. Restore a backup with
  `devex plugin run system-setup dock --restore <backup.plist>`.
- It uses only the `defaults` and `killall` commands that ship with macOS
  (no dockutil), in the user's session, without administrator rights.
  Verified on macOS 26 (Apple silicon).

## 🚀 Platform Support

- **Linux**: Ubuntu, Debian, Fedora, Arch, openSUSE, CentOS
- **macOS**: System preferences and Homebrew integration
- **Container**: Docker and Podman environment setup

## 📄 License

Licensed under the [Apache-2.0 License](../../../LICENSE).
