# DevEx AppImage Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![AppImage](https://img.shields.io/badge/AppImage-Portable%20Apps-326CE5?logo=appimage)](https://appimage.org/)

Portable AppImage application management plugin for DevEx. Provides distribution-agnostic application delivery with self-contained executables, automatic updates, and seamless desktop integration across Linux distributions.

## 🚀 Features

- **📦 Portable Applications**: Run anywhere without installation dependencies
- **🔄 Automatic Updates**: Built-in update mechanisms with AppImageUpdate
- **🖥️ Desktop Integration**: Menu entries, file associations, and system tray
- **🚀 Instant Deployment**: Single file download and execution
- **🛡️ Sandboxing Support**: Optional Firejail integration for security
- **📊 Version Management**: Multiple versions side-by-side support

## 🚀 Quick Start

```bash
# Install an AppImage directly (GUI apps install to ~/Applications by default; add --cli for ~/.local/bin)
devex plugin run package-manager-appimage install nvim --url=https://example.com/nvim.appimage --cli

# Check whether an AppImage is installed
devex plugin run package-manager-appimage is-installed nvim

# Upgrade or uninstall an AppImage
devex plugin run package-manager-appimage upgrade nvim --url=https://example.com/nvim.appimage --cli
devex plugin run package-manager-appimage uninstall nvim

# List installed AppImages
devex plugin run package-manager-appimage list

# Validate a download URL
devex plugin run package-manager-appimage validate-url https://example.com/nvim.appimage
```

## Catalog items

Catalog `appimage` entries put `url`, `installed_binary` and `verification` (`policy`, `sha256`, `signature_url`, `public_key`, `fingerprint`) directly under `appimage:`, not under `options:`. Set `installed_binary` to the file name the AppImage is installed as; without it, the plugin uses the first `packages` entry, then the item ID (the application name). The name must start with a letter or digit and contain only letters, digits, `.`, `_` and `-`, so an application name with spaces fails; set `installed_binary` explicitly.

On `devex upgrade`, an AppImage that is not installed stays uninstalled. An installed unpinned one is downloaded again, and replaced only when the file differs. A failed upgrade leaves the installed one in place. An installed pinned one is reinstalled only when its catalog pin changed or was never recorded. The shared fields, cache and upgrade rules are in the [applications guide](https://docs.devex.sh/configuration/applications) and the SDK's [DOWNLOAD_VERIFICATION.md](../plugin-sdk/DOWNLOAD_VERIFICATION.md).

Config validation requires `appimage.url` — a package name alone is rejected because it cannot supply the download URL. In `--plugin-info`, this plugin declares the `downloads-artifacts` capability, so on Linux (where this plugin runs) `devex add --custom` rejects `appimage` and directs you to write the YAML entry directly with `url` and `verification` settings. AppImage is installed on first use rather than pre-downloaded at startup.

## Download URL policy

`validate-url` and `install` accept HTTPS URLs only. Plain HTTP and other
schemes fail before any request. HTTPS redirects across hosts and relative
redirects are allowed, with at most 10 requests per redirect chain. HTTP
downgrades are rejected before contacting the target.

Loopback, private, link-local, and unspecified addresses are refused in the URL
and again when connecting, on the first request and on every redirect, so a
host name that resolves to such an address is refused. When a proxy from the
environment is used, the proxy resolves the host, so only the URL check
applies; the proxy itself may be on a private address.

Validation sends HEAD and requires a final 2xx response. Only HEAD 405 or 501
falls back to GET with `Range: bytes=0-0` at the final URL. A 2xx fallback is
accepted even when the server ignores Range; the probe body is closed without
being read. Other error statuses and unresolved redirects fail without fallback.
A successful probe confirms HTTPS accessibility at that time. It does not
verify content type, size, AppImage format, checksum, signature, safety, or
whether the subsequent download will succeed.

The caller context cancels probes, fallback requests, redirects, and the actual
install download. Probes have a 30-second client timeout; the full download has
a five-minute timeout and independently enforces the same redirect policy.
Installation requires a final HTTP 200 download response.

## ⚠️ Error Handling

- `list` shows both `~/Applications` and `~/.local/bin` even if one cannot be read, then fails with every read error. A directory that does not exist is listed as empty.
- `uninstall` attempts every requested AppImage and logs each failed removal, then fails if any binary or desktop entry could not be removed. Only AppImages confirmed absent are skipped.
- `validate-url` checks every URL, then fails with every inaccessible one.
- Filesystem errors stay wrapped, so callers can match them with `errors.Is` and `errors.As`.

## 🚀 Platform Support

- **Universal Linux**: All distributions with glibc 2.17+ (2012+)
- **Ubuntu**: 16.04+, 18.04+, 20.04+, 22.04+, 24.04+
- **Debian**: 9+, 10+, 11+, 12+
- **Fedora**: 28+, 35+, 36+, 37+, 38+, 39+, 40+
- **Arch Linux**: Rolling release
- **openSUSE**: Leap 15+, Tumbleweed

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

---

<div align="center">

**[DevEx CLI](../../apps/cli)** • **[Plugin Registry](https://registry.devex.sh)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>
