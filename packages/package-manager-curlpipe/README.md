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

## Catalog items

Catalog `curlpipe` entries put `url`, `verification`, `installed_binary`, `destination`, and `extract_path` directly under `curlpipe:` (not under `options:`). `options:` holds keys such as `uninstall_command`.

- `url`: vendor script or release archive URL
- `verification`: integrity metadata (`policy`, `sha256`, `signature_url`, `public_key`, `fingerprint`)
- `installed_binary`: executable name (or an absolute path inside `destination`)
- `destination`: target directory for release archives or installed binaries
- `extract_path`: optional path inside a release archive to extract from
- `options.uninstall_command`: command used to uninstall the application

```yaml
install:
  - provider: curlpipe
    platforms: [linux/amd64]
    official: true
    curlpipe:
      url: https://github.com/jesseduffield/lazygit/releases/download/v0.66.3/lazygit_0.66.3_linux_x86_64.tar.gz
      destination: /usr/local/bin
      verification:
        sha256: 0a23f429a95f0d09db298b3c291536d818de066aa5a85c255806f0490ff6656b
      installed_binary: lazygit
```

For release archives, when the archive holds `installed_binary` at its top level (or under `extract_path`), only that executable is installed into `destination`; otherwise the archive (or its `extract_path` directory) is extracted into `destination`. `extract_path` must stay inside the archive, and `installed_binary` must be a file name (or an absolute path inside `destination`).

On `devex upgrade`, pinned items (those with `sha256` or `signature_url`) reinstall when the catalog's `url`, `sha256`, or `signature_url` differs from the recorded pin, skip when they match, and reinstall once when an installed item has no recorded pin. Unpinned items reinstall on every upgrade, re-running the vendor install script to fetch its latest release. Organization `sources` policy is checked against the new URL.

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
