# DevEx Curlpipe Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![Curl](https://img.shields.io/badge/Curl-Direct%20Install-073551?logo=curl)](https://curl.se/)

Direct download installation plugin for DevEx. Downloads vendor install scripts and pinned release archives with `curl`, verifies checksums or signatures, and runs Bash scripts on Linux and macOS or PowerShell scripts on Windows.

## 🚀 Features

- **🌐 Universal Downloads**: Install from GitHub releases, official sites, and CDNs
- **🔒 Security Validation**: SHA256 checksums and signature verification
- **⚡ Fast Installation**: Direct downloads without package manager overhead
- **🚀 Latest Versions**: Always get the newest releases automatically
- **📦 Binary Detection**: Smart architecture and OS detection for downloads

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
- **Windows:** downloads the script with System32 `curl.exe` to a `.ps1` temp file, holds a read-only share lock (`FILE_SHARE_READ`) on that file from before verification until `powershell.exe` exits so another process cannot overwrite, delete, or rename it in between, and runs `powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File <script>`. Catalog `uninstall_command` entries run with `powershell.exe -NoProfile -NonInteractive -Command`. When a user-scope (`scope: user`) PowerShell install script adds entries to the user `PATH`, the plugin records them (one per line) in `<DevEx state dir>\user-path\<item>.txt` (default state dir `%LOCALAPPDATA%\DevEx`, override `DEVEX_STATE_DIR`) so an `uninstall_command` can remove only entries the installer added (for example, `devex uninstall --app mise` takes `~\.local\bin` off the user `PATH` when it is recorded and the folder is empty; installs made before this version have no record, so their entry stays).
- **Platform separation:** catalog `curlpipe` options must declare explicit `platforms` and cannot mix `windows` with POSIX platforms, so POSIX scripts never reach PowerShell and PowerShell scripts never reach `bash`. The plugin also rejects `.sh` URLs on Windows and `.ps1` URLs on Linux/macOS.

## Catalog items

Catalog `curlpipe` entries put these fields directly under `curlpipe:`, not under `options:`:

- `url`: vendor install script, or a GitHub release archive
- `verification`: `policy`, `sha256`, `checksum_url` (see [Checksum files](../plugin-sdk/DOWNLOAD_VERIFICATION.md#checksum-files)), `signature_url`, `public_key`, `fingerprint`
- `installed_binary`: the executable the install provides; `is-installed` and `upgrade` look for it
- `destination`: for a script, where to look for `installed_binary`; for an archive, where to install
- `extract_path`: for an archive, the directory inside it that holds what is installed
- `install_env`: environment variables passed to a vendor install script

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

A release archive can come from any HTTPS host. It needs an absolute `destination`, and a `sha256`, `checksum_url` or `signature_url`, in both user and system scope. When `installed_binary` is a file name at the archive's top level (or under `extract_path`), only that executable is installed into `destination`. Otherwise the archive, or the contents of its `extract_path` directory, is extracted into `destination`; `installed_binary` can then be an absolute path inside `destination`. `extract_path` must stay inside the archive.

Before anything is installed, an archive is refused when a member has a path outside it, when it holds a hard link, device or pipe, when the download is larger than 4 GiB, or when it unpacks to more than 20 GiB. Symbolic links are installed when they point to something inside the archive, or inside `extract_path` when that is set; any other link stops the install.

`install_env` takes string values, so quote booleans and numbers in YAML (for example `CONFIGURE: 'false'`). Only the vendor install script sees these variables, not DevEx, `curl`, or other items; do not put secrets in `install_env` because values appear in the install plan, and do not use it on release archives.

On `devex upgrade`, an unpinned script is re-run, whether or not its binary is present. A script with neither `sha256` nor `checksum_url` whose `signature_url` points at GitHub's moving `/releases/latest/download/` path (such as the Windows `mise` entry) is also re-run on every upgrade, because a signature proves who made the file rather than pinning a single release; if `mise.run` and the newest GitHub release briefly disagree during a release, the install stops, changes nothing, and can be retried a few minutes later (on Windows, `winget` is the alternative channel). A release archive with only a moving `signature_url` is upgraded when installed and reported as not installed otherwise. An item pinned by `sha256` or by a signature at a fixed address is reinstalled only when its catalog pin changed or was never recorded. With a `checksum_url`, only the checksum file is fetched, and the item is installed again when that file lists another checksum than the recorded one. Without `installed_binary`, a pinned item counts as installed only when DevEx recorded its pin. Files from a release archive are unpacked next to their destination first and then moved into place, so a failed upgrade keeps the installed files; a vendor script's changes can't be undone. The shared fields, cache and upgrade rules are in the [applications guide](https://docs.devex.sh/configuration/applications) and the SDK's [DOWNLOAD_VERIFICATION.md](../plugin-sdk/DOWNLOAD_VERIFICATION.md).

In `--plugin-info`, this plugin declares the `downloads-artifacts` and `requires-installed-binary` capabilities: `devex add --custom` rejects `curlpipe` (write the YAML entry directly so URL and verification settings are explicit), and `devex status` only runs `is-installed` on items that set `installed_binary` (reporting `unknown` otherwise).

The plugin's manifest declares `requires: [curl]`, so DevEx plans the `curl` catalog entry before any `provider: curlpipe` option and skips it when `curl` is already on `PATH`. Don't list `curl` in `depends_on` on a `curlpipe` option: `devex config validate` rejects it. macOS and Windows ship with `curl` and have no `curl` catalog option, so DevEx skips it there.

## Download URL policy

Downloads accept HTTPS URLs only and refuse loopback, private, link-local, and
unspecified addresses in the URL and after DNS resolution. `curl` is used for
each transfer, but it does not follow redirects itself (`--no-location`). On
the first request and on every redirect (at most 10 redirects), the plugin
checks the URL, resolves the host, refuses the host if any of its addresses is
loopback, private, link-local, or unspecified, and pins `curl` to the checked
addresses with `--resolve`. When a proxy from the environment is used, no local
lookup or `--resolve` pinning happens, so only the URL check applies; the proxy
resolves the host and may itself be on a private address. `HTTPS_PROXY`,
`ALL_PROXY` and `NO_PROXY` are honoured. The `curlrc` file is not read, so
credentials in it never reach a host that a redirect names.

Checksum and signature files are fetched by DevEx itself, not by `curl`. For
those, only `HTTPS_PROXY` and `NO_PROXY` are honoured.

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
    dry_run: true
```

`scope: user` on the catalog install option runs the install as the invoking user without
`sudo`. It is the only way to choose user scope: DevEx runs the plugin with the privilege
that scope selects, and the plugin has no `user` setting or item field. Other installs run as root: on Linux, `devex install` in a terminal asks for your
`sudo` password once before it starts, and macOS shows its own administrator prompt. Under `sudo` on Linux or macOS, `is-installed` checks the invoking user's (`SUDO_USER`) home for `scope: user` items, root's environment for `scope: system` items, and both when no scope is set.

`url`, `checksum_url`, `signature_url`, and the `packages` and `id` an item without a `url` is
downloaded from are annotated `x-devex-source: url` and
`public_key` `x-devex-source: key`, so a configuration's trusted scripts and
signing keys are listed and checked against organization `sources` policy
whatever the plugin is.

## 🚀 Platform Support

- **Linux**: All distributions with `curl` and `bash`
- **macOS**: 13+ with `curl` and `bash`
- **Windows**: Windows 10 (1803+) and Windows 11 with System32 `curl.exe` and Windows PowerShell 5.1+

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

---

<div align="center">

**[DevEx CLI](../../apps/cli)** • **[Plugin Registry](https://registry.devex.sh)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>
