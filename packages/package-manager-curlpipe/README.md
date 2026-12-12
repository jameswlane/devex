# DevEx Curlpipe Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../../LICENSE)
[![Curl](https://img.shields.io/badge/Curl-Direct%20Install-073551?logo=curl)](https://curl.se/)

Direct download installation plugin for DevEx. Downloads vendor install scripts and pinned release archives with `curl`, verifies checksums or signatures, and runs Bash scripts on Linux and macOS or PowerShell scripts on Windows.

## 🚀 Features

- **🌐 Universal Downloads**: Install from GitHub releases, official sites, and CDNs
- **🔒 Security Validation**: SHA256 checksums and signature verification
- **⚡ Fast Installation**: Direct downloads without package manager overhead
- **🚀 Latest Versions**: Always get the newest releases automatically
- **📦 Binary Detection**: Smart architecture and OS detection for downloads
- **🛡️ Script Analysis**: Basic safety checks for installation scripts

## 🚀 Quick Start

```bash
# Install a catalog app that uses a vendor install script
devex install mise

# Preview a script from a trusted domain before running it
devex plugin run package-manager-curlpipe preview https://mise.run/powershell

# List trusted domains
devex plugin run package-manager-curlpipe list-trusted

# Validate a script URL against the trusted-domain allowlist
devex plugin run package-manager-curlpipe validate-url https://mise.run/powershell
```

## Script Execution by Platform

- **Linux and macOS:** downloads the script with `curl` to a `.sh` temp file and runs `bash <script>`. Catalog `uninstall_command` entries run with `sh -c`.
- **Windows:** downloads the script with System32 `curl.exe` to a `.ps1` temp file and runs `powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File <script>`. Catalog `uninstall_command` entries run with `powershell.exe -NoProfile -NonInteractive -Command`.
- **Platform separation:** catalog `curlpipe` options must declare explicit `platforms` and cannot mix `windows` with POSIX platforms, so POSIX scripts never reach PowerShell and PowerShell scripts never reach `bash`. The plugin also rejects `.sh` URLs on Windows and `.ps1` URLs on Linux/macOS.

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

- **Linux**: All distributions with `curl` and `bash`
- **macOS**: 10.15+ with `curl` and `bash`
- **Windows**: Windows 10 (1803+) and Windows 11 with System32 `curl.exe` and Windows PowerShell 5.1+

## 📄 License

Licensed under the [Apache-2.0 License](../../../LICENSE).

---

<div align="center">

**[DevEx CLI](../../cli)** • **[Plugin Registry](https://registry.devex.sh)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>
