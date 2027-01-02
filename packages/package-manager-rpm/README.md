# DevEx RPM Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![RPM](https://img.shields.io/badge/RPM-Package%20Manager-EE0000?logo=redhat)](https://rpm.org/)

Red Hat Package Manager (RPM) plugin for DevEx. Provides low-level package management for RPM-based distributions with direct package installation, verification, and system maintenance capabilities.

## 🚀 Features

- **📦 Direct RPM Management**: Install, remove, query RPM packages directly
- **🔍 Package Verification**: Integrity and authenticity checking with GPG
- **📊 Dependency Analysis**: Query package dependencies and conflicts
- **🛡️ Database Management**: RPM database maintenance and repair
- **🚀 Scriptlet Execution**: Pre/post installation script handling
- **🔧 Package Building**: Support for .spec files and source RPMs

## 🚀 Quick Start

Run plugin operations through `devex plugin run`; the [Operations](#operations) table lists the native command behind each one. Native manager flags are not passed through.

```bash
# Install signed local or HTTPS package files (dependencies are not resolved)
devex plugin run package-manager-rpm install ./example-1.0-1.x86_64.rpm

# Check, uninstall, and list installed packages
devex plugin run package-manager-rpm is-installed example
devex plugin run package-manager-rpm uninstall example
devex plugin run package-manager-rpm list
```

## Operations

Low-level RPM operations on signed package files and the local database. RPM has no repositories, so repository operations are rejected with guidance to use the dnf or zypper plugin.

| Command | Native command | Privilege |
| --- | --- | --- |
| `install` | Verify each private copy with `rpmkeys --checksig` and configured checks, then `rpm --install --nomanifest <staged-files>`; dependencies are not resolved | system |
| `ensure-installed` | Verify each private copy, skip packages already present in the RPM database, then `rpm --install --nomanifest <staged-files>` | system |
| `upgrade` | Verify each private copy, then `rpm --upgrade --nomanifest <staged-files>` | system |
| `is-installed` | `rpm --query <package>` for each package name; reports missing packages with `not_installed` result status | user |
| `uninstall` | `rpm --erase <packages>` | system |
| `update` | Unsupported: rpm has no repositories to refresh | n/a (no native call) |
| `search` | Unsupported: rpm has no repository search; use `list` for installed packages | n/a (no native call) |
| `list` | `rpm --query --all` | user |

Package arguments that are empty or start with `-` are rejected before any native command runs. Install and upgrade accept existing, regular local `.rpm` files (case-insensitive) or HTTPS URLs (in `url` or `packages`). Non-HTTPS URLs such as `http://` and `file://` are rejected, and redirects must stay on HTTPS (up to 10 hops) and public addresses.

Before elevation, DevEx copies local files or downloads HTTPS URLs into a private temporary directory, checks the RPM file header so manifests are never passed to `rpmkeys`, applies any configured `verification` checks (`sha256`, `checksum_url`, `signature_url`, `public_key`, `fingerprint`), and requires `rpmkeys --checksig` to confirm a trusted RPM signature. Digests alone do not satisfy this check. Use one file or URL per item when setting `verification`.

DevEx never imports signing keys automatically. Import the publisher's public key into RPM first with `sudo rpmkeys --import <key>`. Verified HTTPS downloads with a configured `sha256` or SHA-256 `checksum_url` are cached only after all checks pass; cache hits and `--offline` runs re-check the private copy with `rpmkeys --checksig` before installation.

The plugin declares `item` and `settings` schemas. Use this plugin for direct RPM files on openSUSE as well, because the zypper plugin accepts repository selections only. If RPM reports `Failed dependencies`, install dependencies with dnf or zypper instead (for example, `dnf install ./file.rpm`); RPM's native diagnostic is preserved.

For `is-installed`, a native `package <name> is not installed` answer produces a per-item `not_installed` result (which `devex plugin run` exits nonzero on). Missing RPM executables, database failures, cancellation, and other native errors remain query failures rather than being treated as absence.

## 🚀 Platform Support

- **Red Hat Enterprise Linux**: 7+, 8+, 9+
- **CentOS**: 7+, 8+, Stream 8+, Stream 9+
- **Fedora**: 35+, 36+, 37+, 38+, 39+, 40+
- **Rocky Linux**: 8+, 9+
- **AlmaLinux**: 8+, 9+
- **openSUSE**: Leap 15+, Tumbleweed

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

---

<div align="center">

**[DevEx CLI](../../apps/cli)** • **[Plugin Registry](https://registry.devex.sh)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>

For `is-installed` and `uninstall`, the plugin reads the NAME tag of a local RPM file without elevation. Set `uninstall_command` to the package name if the file will be deleted.
