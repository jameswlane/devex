# DevEx APT Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../../LICENSE)
[![APT](https://img.shields.io/badge/APT-Package%20Manager-e95420?logo=ubuntu)](https://wiki.debian.org/Apt)

Advanced Package Tool (APT) plugin for DevEx. Provides comprehensive package management for Debian, Ubuntu, and derivative distributions using the APT package management system.

## 🚀 Features

- **📦 Package Management**: Install, remove, update, and search packages
- **🔄 Repository Management**: Add, remove, and manage APT repositories  
- **🔑 GPG Key Management**: Handle repository signing keys automatically
- **🚀 Performance Optimization**: Parallel downloads and smart caching
- **🛡️ Security**: Verify package signatures and repository authenticity
- **📊 Dependency Resolution**: Smart dependency handling and conflict resolution

## 📦 Supported Operations

### Package Operations
- **Install**: Single and multi-package installation
- **Remove**: Safe package removal with dependency checking
- **Update**: Package list updates and system upgrades
- **Search**: Package search with detailed information
- **Hold**: Pin package versions to prevent updates
- **Purge**: Complete package removal including configuration files

### Repository Management
- **PPA Support**: Ubuntu Personal Package Archive integration
- **Third-party Repos**: Add external repositories with GPG verification
- **Repository Priority**: Configure repository preferences and priorities
- **Mirror Management**: Configure and optimize repository mirrors

## 🚀 Quick Start

```bash
# Install packages via DevEx
devex install firefox git code

# Update package lists
devex package-manager apt update

# Upgrade system packages
devex package-manager apt upgrade

# Search for packages
devex package-manager apt search "text editor"
```

## 🔧 Configuration

This plugin owns its configuration schema. Read it with:

```bash
devex plugin schema package-manager-apt
```

Settings go in the plugin's block in `~/.config/devex/config/plugins.yaml`, and DevEx
validates the block against the schema before anything runs:

```yaml
plugins:
  package-manager-apt:
    install_recommends: false   # error: unknown field "install_recommends"
    fix_broken: true
    autoremove: true
```

`key_url` is annotated `x-devex-source: key` and `source_line`
`x-devex-source: repository`, so a configuration's trusted signing keys
and repositories can be listed whatever the plugin is.

## 🧪 Testing

```bash
# Test package operations
go test -run TestAPTInstall
go test -run TestRepositoryManagement
```

## 🚀 Platform Support

- **Ubuntu**: 18.04+, 20.04+, 22.04+, 24.04+
- **Debian**: 10+, 11+, 12+
- **Linux Mint**: 19+, 20+, 21+
- **Pop!_OS**: 20.04+, 22.04+
- **Elementary OS**: 6+, 7+

## 📄 License

Licensed under the [Apache-2.0 License](../../../LICENSE).

---

<div align="center">

**[DevEx CLI](../../cli)** • **[Plugin Registry](https://registry.devex.sh)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>
