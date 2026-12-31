# DevEx Pip Package Manager Plugin

[![Plugin Version](https://img.shields.io/badge/Version-1.0.0-green)](../../CHANGELOG.md)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![Python](https://img.shields.io/badge/Python-Package%20Installer-3776AB?logo=python)](https://pip.pypa.io/)

Python package management plugin for DevEx. Provides comprehensive Python package installation, virtual environment management, and dependency resolution using pip and the Python Package Index (PyPI).

## 🚀 Features

- **🐍 Python Packages**: Install from PyPI and private repositories
- **🌐 Virtual Environments**: Isolated Python environments with venv/virtualenv
- **📋 Requirements Management**: Handle requirements.txt and setup.py files
- **🔒 Security Scanning**: Vulnerability detection with pip-audit integration
- **📦 Wheel Support**: Fast binary package installation when available
- **🚀 Development Tools**: Install development dependencies and tools

## 🚀 Quick Start

```bash
# Install Python packages
devex install jupyter pandas numpy

# Create a virtual environment
devex plugin run package-manager-pip create-venv --name=myproject --scope=user

# Install from a requirements file
devex plugin run package-manager-pip install --requirements=requirements.txt

# List installed packages
devex plugin run package-manager-pip list
```

## 📋 Requirements Files

An application can install from a requirements file instead of listing packages inline:

```yaml
install:
  - provider: pip
    pip:
      requirements: reqs.txt
```

- When a run includes several requirements files and package lists (or an item with both), all of them are installed in a single `pip install` command and each item receives its own result.
- Uninstalling an app configured with `requirements` removes the packages listed in that file (`pip uninstall -y -r <file>`).
- Checking whether a requirements file is already installed (`is-installed`) uses `pip install --dry-run --no-index --report -` and requires pip 22.2 or newer.

## 📌 Versions, extras, status and updates

- Before installing (without `--upgrade`), uninstalling, or upgrading named packages, the plugin queries `pip list --format=json` (or `pip list --user --format=json` for user scope outside a virtual environment or mise Python) using the same interpreter and scope, normalizing package names per PEP 503.
  - `uninstall` returns `not_installed` with no changes when nothing in the item is installed, and `removed` listing only the packages that were really removed when an item has several. If `pip list` fails, the command fails instead of guessing.
  - `upgrade` / `update` with named packages returns `not_installed` with no changes for absent items instead of installing them, and only upgrades installed packages.
  - `install` / `ensure-installed` (without `--upgrade`) returns `already_installed` with no changes for items already satisfied, and lists only newly installed packages in its changes.
- A package can carry extras and version clauses: `six==1.16.0`, `six!=1.16`,
  `six~=1.16`, `six>=1.16`, or `requests[socks]==2.32.3`. DevEx looks the package up by name and
  compares the installed version, so another version counts as not installed and
  a repeated install only runs pip when something is missing. For extras, pip
  22.2 or newer says whether the packages they need are there. With an older
  pip, a package with extras counts as not installed.
- `update` upgrades pip itself. When that fails, the command fails. With named
  packages it is only a warning, and each package has its own result.
- `update --all` also upgrades every outdated package. It reports one result for
  each, tries all of them, and fails when any of them failed.

## 🐍 Which Python is used

- The `pip` on `PATH` is used when there is one. Otherwise the plugin uses the
  `pip` that mise's shims provide, so an application can install with pip in the
  same run in which mise installs its Python.
- System packages are installed with `sudo`. A virtual environment that is
  active and a Python that mise manages belong to you, so they are changed
  without it. With `--scope=system`, `sudo` always runs the system's pip.
- Under `sudo devex`, packages for the user (`--user`, `--scope=user`) and
  packages for your mise's Python or your virtual environment are installed as
  your account, not as root.

## 🚀 Platform Support

- **Cross-Platform**: Linux, macOS, Windows
- **Python Versions**: 3.8+, 3.9+, 3.10+, 3.11+, 3.12+
- **Ubuntu**: 18.04+, 20.04+, 22.04+, 24.04+
- **Debian**: 10+, 11+, 12+
- **Fedora**: 35+, 36+, 37+, 38+, 39+, 40+
- **macOS**: 10.15+, 11+, 12+, 13+, 14+

## 📄 License

Licensed under the [Apache-2.0 License](../../LICENSE).

---

<div align="center">

**[DevEx CLI](../../apps/cli)** • **[Plugin Registry](https://registry.devex.sh)** • **[Report Issues](https://github.com/jameswlane/devex/issues)**

</div>
