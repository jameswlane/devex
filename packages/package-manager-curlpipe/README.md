# DevEx Curlpipe Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../../LICENSE)
[![Curl](https://img.shields.io/badge/Curl-Direct%20Install-073551?logo=curl)](https://curl.se/)

Direct download installation plugin for DevEx. Provides secure installation of applications via curl with automatic script execution, checksum verification, and cross-platform compatibility for tools with install scripts.

## 🚀 Features

- **🌐 Universal Downloads**: Install from GitHub releases, official sites, and CDNs
- **🔒 Security Validation**: SHA256 checksums and signature verification
- **⚡ Fast Installation**: Direct downloads without package manager overhead
- **🚀 Latest Versions**: Always get the newest releases automatically
- **📦 Binary Detection**: Smart architecture and OS detection for downloads
- **🛡️ Script Analysis**: Basic safety checks for installation scripts

## 🚀 Quick Start

```bash
# Install tools with installation scripts
devex install rustup nodejs deno

# Install specific binary releases
devex package-manager curlpipe install https://github.com/user/repo/releases/latest

# Install a user-scoped script without sudo
devex package-manager curlpipe install --user https://claude.ai/install.sh

# Verify download integrity
devex package-manager curlpipe verify checksum.sha256

# List installation methods
devex package-manager curlpipe list-methods
```

## 🔧 Configuration

This plugin owns its configuration schema. Read it with:

```bash
devex plugin schema package-manager-curlpipe
```

Settings go in the plugin's block in `~/.config/devex/config/plugins.yaml`, and DevEx
validates the block against the schema before anything runs:

```yaml
plugins:
  package-manager-curlpipe:
    verification_policy: required
    user: true
```

`url`, `signature_url`, and the `packages` and `id` an item without a `url` is
downloaded from are annotated `x-devex-source: url` and
`public_key` `x-devex-source: key`, so a configuration's trusted scripts and
signing keys are listed and checked against organization `sources` policy
whatever the plugin is.

## 🚀 Platform Support

- **Cross-Platform**: Linux, macOS, Windows (WSL)
- **Linux**: All distributions with curl and bash/sh
- **Ubuntu**: 18.04+, 20.04+, 22.04+, 24.04+
- **Debian**: 10+, 11+, 12+
- **Fedora**: 35+, 36+, 37+, 38+, 39+, 40+
- **macOS**: 10.15+, 11+, 12+, 13+, 14+

## 📄 License

Licensed under the [Apache-2.0 License](../../../LICENSE).

---

<div align="center">

**[DevEx CLI](../../cli)** • **[Plugin Registry](https://registry.devex.sh)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>
