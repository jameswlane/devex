# DevEx DEB Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![Debian](https://img.shields.io/badge/Debian-Package%20Format-A81D33?logo=debian)](https://www.debian.org/doc/debian-policy/)

Debian package (.deb) management plugin for DevEx. Provides direct installation and management of Debian binary packages with dpkg integration for fine-grained control over package operations.

## 🚀 Features

- **📦 Direct DEB Installation**: Install .deb files without repository dependencies
- **🔍 Package Analysis**: Extract metadata, dependencies, and file listings
- **🛡️ Integrity Verification**: Package signature and checksum validation
- **📊 Dependency Resolution**: Manual dependency checking and conflict detection
- **🚀 Bulk Operations**: Install multiple .deb packages simultaneously
- **🔧 Package Repair**: Fix broken package installations and configurations

## 🚀 Quick Start

```bash
# Install local .deb packages
devex plugin run package-manager-deb install package.deb

# Install from URL
devex plugin run package-manager-deb install https://example.com/package.deb

# Show package information
devex plugin run package-manager-deb info package.deb

# List package files
devex plugin run package-manager-deb list-files package.deb
```

## Catalog items

Catalog `deb` entries put `packages`, `url` and `verification` (`policy`, `sha256`, `checksum_url`, `signature_url`, `public_key`, `fingerprint`) directly under `deb:`, not under `options:`. `uninstall` removes the `packages` names with `dpkg`. `checksum_url` is the address of the vendor's checksum file; see [Checksum files](../plugin-sdk/DOWNLOAD_VERIFICATION.md#checksum-files).

```yaml
install:
  - provider: deb
    platforms: [debian/amd64, ubuntu/amd64]
    deb:
      packages: [glab]
      url: https://example.com/glab_amd64.deb
      verification:
        sha256: <64 hexadecimal characters>
```

On `devex upgrade`, for an item with a `url`, a package that is not installed stays uninstalled (an item without a `url`, such as a local `.deb` named on the command line, is installed as asked). An installed unpinned `.deb` is downloaded again, since its URL may point at the latest release, and installed only when it differs from the one installed last (the first upgrade after an install by an older DevEx installs it once). When the new package's dependencies can't be installed, nothing changes; when `dpkg` fails partway, the plugin installs the previous `.deb` again from the artifact cache. An installed pinned one is reinstalled only when its catalog pin changed or was never recorded. With a `checksum_url`, only the checksum file is fetched, and the `.deb` is downloaded when that file lists another checksum than the recorded one. The shared fields, cache and upgrade rules are in the [applications guide](https://docs.devex.sh/configuration/applications) and the SDK's [DOWNLOAD_VERIFICATION.md](../plugin-sdk/DOWNLOAD_VERIFICATION.md).

## ⚠️ Error Handling

- Native failures keep their exit status. `dpkg-query` exit status 1 means the package is unknown to dpkg and is reported as not installed; any other failure is an error, never absence.
- `uninstall` skips only packages dpkg confirms are absent, and validates every name before removing any.
- `info` and `list-files` report an unknown installed package (exit status 1) differently from a failed query.
- `verify` fails if dependencies cannot be checked. Missing dependencies are reported as warnings, since `install` can resolve them.
- `install` checks and installs dependencies on a best-effort basis: failures there are warnings, because `dpkg -i` is the authoritative check. If `dpkg -i` fails, `apt-get install -f -y` runs to repair the dpkg state, and the install failure is still returned, since the repair may remove the package rather than complete it. If the repair also fails, both errors are returned. Downloaded packages are removed on every return path.

## Dependency preflight policy

The comma-separated `Depends` entries are checked independently. Within each
entry, `|` alternatives are checked in order. For each alternative, the plugin
reads installed status, architecture, version, and `Multi-Arch` with
`dpkg-query` and compares version constraints with `dpkg --compare-versions`. A
group is treated as met only when an installed package satisfies both the
version constraint and the architecture qualifier. Packages that are only
provided virtually still count as unmet.

When every group is met, no `apt-get` command runs. When any group is unmet,
the plugin runs `apt-get update` (skipped with `--offline`) and asks
`apt-get satisfy -y --no-remove` to resolve the original dependency expressions.
If `apt-get satisfy` fails (for example on APT older than 2.0), or for any
group whose expression could not be parsed, it falls back to
`apt-get install -y --no-remove` with each group's first alternative name.
`dpkg -i` remains the final check, with the repair and error handling described
above.

## Download URL policy

Downloads accept HTTP and HTTPS URLs; HTTPS downgrades to HTTP are refused. Loopback, private, link-local, and unspecified
addresses are refused in the URL and again when connecting, on the first
request and on every redirect, so a host name that resolves to such an address
is refused. When a proxy from the environment is used, the proxy resolves the
host, so only the URL check applies; the proxy itself may be on a private
address.

## Organization policy

`url`, `checksum_url`, `signature_url`, and the `packages` and `id` an item
without a `url` installs, are annotated `x-devex-source: url`, so DevEx checks
every one of those URLs against organization `sources` policy. Package names and local `.deb` paths have no
scheme and are not checked.

## 🚀 Platform Support

- **Ubuntu**: 18.04+, 20.04+, 22.04+, 24.04+
- **Debian**: 10+, 11+, 12+
- **Linux Mint**: 19+, 20+, 21+, 22+
- **Pop!_OS**: 20.04+, 22.04+
- **Elementary OS**: 6+, 7+
- **Zorin OS**: 16+, 17+

DevEx detects DEB support via `dpkg` on `PATH` and pre-downloads this plugin at startup on supported distributions when found.

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

---

<div align="center">

**[DevEx CLI](../../apps/cli)** • **[Plugin Registry](https://registry.devex.sh)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>

Inventory reads the installed version from a single-package `is-installed` result.
