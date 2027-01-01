# DevEx AppImage Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![AppImage](https://img.shields.io/badge/AppImage-Portable%20Apps-326CE5?logo=appimage)](https://appimage.org/)

AppImage package manager plugin for DevEx on Linux. It downloads AppImages over HTTPS, verifies checksums or signatures, installs them into the user's home directory, and creates desktop entries for GUI apps.

## Features

- Installs GUI AppImages to `~/Applications` and CLI AppImages to `~/.local/bin` (with `--cli`).
- Writes a `.desktop` menu entry for GUI AppImages in `$XDG_DATA_HOME/applications` when that variable is set to an absolute path, otherwise in `~/.local/share/applications`. With `sudo` and `scope: system`, `XDG_DATA_HOME` is ignored. The `Exec` line is quoted when the path needs it, and the entry uses the generic `application-x-executable` icon (no icon file is written).
- Downloads over HTTPS only, refusing private or loopback addresses, and verifies SHA-256 checksums or signatures when configured.
- Replaces files atomically on upgrade, so a failed download leaves the installed AppImage working.
- Checks installation status (`is-installed`), lists installed executables (`list`), upgrades (`upgrade`), uninstalls (`uninstall`), and checks URL reachability (`validate-url`).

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

Catalog `appimage` entries put `url`, `installed_binary` and `verification` (`policy`, `sha256`, `checksum_url`, `signature_url`, `public_key`, `fingerprint`) directly under `appimage:`, not under `options:`. Set `installed_binary` to the file name the AppImage is installed as; without it, the plugin uses the first `packages` entry, then the item ID (the application name). The name must start with a letter or digit and contain only letters, digits, `.`, `_` and `-`, so an application name with spaces fails; set `installed_binary` explicitly. `checksum_url` is the address of the vendor's checksum file; see [Checksum files](../plugin-sdk/DOWNLOAD_VERIFICATION.md#checksum-files).

On `devex upgrade`, an AppImage that is not installed stays uninstalled. An installed unpinned one is downloaded again, and replaced only when the file differs. A failed upgrade leaves the installed one in place. An installed pinned one is reinstalled only when its catalog pin changed or was never recorded. With a `checksum_url`, only the checksum file is fetched, and the AppImage is downloaded when that file lists another checksum than the recorded one. The shared fields, cache and upgrade rules are in the [applications guide](https://docs.devex.sh/configuration/applications) and the SDK's [DOWNLOAD_VERIFICATION.md](../plugin-sdk/DOWNLOAD_VERIFICATION.md).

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

## Running under sudo

Under `sudo` on Linux, the plugin uses the home directory of the user who ran `sudo` (`SUDO_USER`), and created files belong to that user. This applies to `install`, `ensure-installed`, `is-installed`, `upgrade`, `uninstall`, and `list`, including the desktop entry. Running as root without `SUDO_USER`, or with `scope: system`, keeps files in root's home. Copies that an earlier `sudo devex` run left in `/root` are not moved or removed.

## ⚠️ Error Handling

- `list` shows both `~/Applications` and `~/.local/bin` even if one cannot be read, then fails with every read error. A directory that does not exist is listed as empty.
- `uninstall` tries every requested AppImage and logs each failed removal, then fails if any binary or desktop entry could not be removed. It removes desktop entries from both `$XDG_DATA_HOME/applications` (when absolute) and `~/.local/share/applications`. An entry with the same name that starts another program stays, and `install` does not overwrite it. When an AppImage is absent, it returns `not_installed` with no changes (one result per name); if only a leftover desktop entry exists, it removes that entry and reports `removed`. A successful uninstall also forgets the recorded download pin, so a file placed there by hand later is not treated as the pinned download. `devex uninstall` still clears its own record of an application whose files are already gone.
- A directory with the same name as an AppImage does not count as an installed AppImage.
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
