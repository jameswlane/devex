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

- For `install`, `ensure-installed` (when pip runs), `uninstall`, and `upgrade`/`update` with targets, the plugin compares `pip list -v --format=json` (without `--user`) before and after the pip command in the same interpreter and privilege scope, normalizing package names per PEP 503.
  - `uninstall` reports `not_installed` with no changes when nothing disappeared, and `removed` listing only packages that disappeared. A removed copy counts even when another one remains, such as the system's.
  - `install` and `ensure-installed` report `installed` with packages that appeared or changed version, and `already_installed` with no changes when nothing changed. `ensure-installed` first checks named packages with `pip show` (which also sees system site-packages) and skips pip when everything is already satisfied.
  - `upgrade` / `update` with targets reports `upgraded` when a version changed, `installed` when a missing package was installed, and `already_installed` with no changes when nothing changed. Upgrading pip itself or `--all` packages reports the same way.
  - Named items report only their own package names (not transitive dependencies); requirements-file items report the rest. With several files, each one gets the packages it names, including through `-r` lines, even if an item names the package too. Every file that isn't empty gets a package that no file and no item names, such as a dependency. A file from the settings gets its own result.
  - If `pip list` fails before the command, the command fails without changing anything. If it fails after the command, the error says the command ran but its result could not be checked, without claiming a removal or install.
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
