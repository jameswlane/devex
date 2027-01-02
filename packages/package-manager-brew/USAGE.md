# Homebrew Package Manager Plugin - Usage Guide

The Homebrew (`package-manager-brew`) plugin manages Homebrew formulae, Casks, third-party taps, ownership-aware tap cleanup, and plugin-wide Homebrew settings on macOS and Linux.

## Table of Contents

- [Overview](#overview)
- [Catalog Item Schema](#catalog-item-schema)
- [Plugin Settings](#plugin-settings)
- [Tap Lifecycle and Ownership](#tap-lifecycle-and-ownership)
- [Commands](#commands)
- [Troubleshooting](#troubleshooting)

## Overview

DevEx communicates with `devex-plugin-package-manager-brew` over the v2 JSON request/response protocol. The CLI forwards each Homebrew application's `brew:` section directly to the plugin along with user settings from `plugins.package-manager-brew`.

Inspect the live schema and plugin info at any time:

```bash
devex plugin schema package-manager-brew
devex-plugin-package-manager-brew --plugin-info
devex-plugin-package-manager-brew --schema
```

## Catalog Item Schema

Every `brew` install option in an application YAML file follows the plugin's `item` schema:

```yaml
name: Orca
description: Multi-agent development workspace
category: AI Agent Harnesses
install:
  - provider: brew
    platforms: [macos]
    official: true
    brew:
      packages: [stablyai/orca/orca]
      cask: true
      tap:
        name: stablyai/orca
```

Field rules:

- `packages`: required list of formula or Cask tokens (`git`, `python@3.12`, or tap-qualified `user/repo/name`).
- `cask`: optional boolean (`true` passes `--cask` to install, status check, upgrade, and uninstall). Mutually exclusive with `formula`.
- `formula`: optional boolean (`true` passes `--formula`). Mutually exclusive with `cask`.
- `tap`: optional object declaring a tap required by this item:
  - `tap.name`: required `user/repo` tap identifier with the `homebrew-` repository prefix stripped (annotated `x-devex-source: tap`).
  - `tap.url`: optional custom `https://` Git repository URL (annotated `x-devex-source: url`).
- Tap-qualified packages (`user/repo/name`) must declare a matching `tap.name`. Missing or mismatched taps are rejected before Homebrew runs, preventing silent auto-taps that would bypass organization policy.
- `options`: must not contain unknown keys. Use the top-level `cask`, `formula`, and `tap` fields instead.

## Plugin Settings

Configure persistent Homebrew defaults under `plugins.package-manager-brew` in `~/.config/devex/config/plugins.yaml`:

```yaml
plugins:
  package-manager-brew:
    taps:
      - name: corp/tools
        url: https://git.corp.example/homebrew-tools.git
    analytics: false
    no_auto_update: true
    cask_options:
      - "--appdir=/Applications"
      - "--fontdir=~/Library/Fonts"
      - "--language=en"
      - "--require-sha"
```

Settings reference:

- `taps`: list of `{name, url}` tap objects (same validation and `x-devex-source` annotations as item `tap`). Tapped before the first install on every `install` and `ensure-installed` call (adds the repository only; see [Tap Lifecycle and Ownership](#tap-lifecycle-and-ownership)). Taps listed here are never untapped when individual applications are removed.
- `analytics`: when `false`, runs Homebrew commands with `HOMEBREW_NO_ANALYTICS=1`. The plugin never runs `brew analytics off` or mutates Homebrew's global configuration.
- `no_auto_update`: when `true`, runs Homebrew commands with `HOMEBREW_NO_AUTO_UPDATE=1`.
- `cask_options`: list of allowlisted Cask options passed via `HOMEBREW_CASK_OPTS` on every operation that can act on Casks (`install`, `ensure-installed` installs, `uninstall`, and `upgrade` for any selector except `--formula`). Allowed flags:
  - Directory options (`--<x>dir=PATH` with no whitespace, shell characters, or `..` traversal): `--appdir=`, `--colorpickerdir=`, `--prefpanedir=`, `--qlplugindir=`, `--mdimporterdir=`, `--dictionarydir=`, `--fontdir=`, `--servicedir=`, `--input-methoddir=`/`--input_methoddir=`, `--internet-plugindir=`/`--internet_plugindir=`, `--audio-unit-plugindir=`/`--audio_unit_plugindir=`, `--vst-plugindir=`/`--vst_plugindir=`, `--vst3-plugindir=`/`--vst3_plugindir=`, `--screen-saverdir=`/`--screen_saverdir=`, `--keyboard-layoutdir=`/`--keyboard_layoutdir=`.
  - `--language=LANGS` (comma-separated language tags).
  - `--require-sha`, `--no-binaries`, `--binaries`.
  - Security-weakening or arbitrary flags (such as `--no-quarantine`, `--force`, `--adopt`) are rejected before Homebrew runs.
- `enabled`: handled by the CLI (`enabled: false` disables the plugin).

Settings are validated against the plugin's `settings` schema during `devex config validate`, `devex install --dry-run`, and before dispatch. Unknown keys (such as `tapss`) fail validation before any command runs.

## Tap Lifecycle and Ownership

- **Single tap check per call**: On `install` and `ensure-installed`, the plugin collects all unique taps from `settings.taps` and all items (deduplicated case-insensitively), runs `brew tap` once to inspect already-present taps, and runs `brew tap <name> [url]` once per missing tap with `NONINTERACTIVE=1`.
- **Tap trust**: `settings.taps` only adds the tap repositories; DevEx never trusts a whole tap for you. Under Homebrew's [tap trust](https://github.com/Homebrew/brew/blob/main/docs/Tap-Trust.md) model, Homebrew ignores formulae, Casks, and commands from an untrusted tap when referenced by short name. Catalog and custom apps from a third-party tap should name the package tap-qualified (`user/tap/package`) with a matching item `tap`, which is what trusts that package on install. To use short names from a tap you trust, run `brew trust <user>/<tap>` yourself.
- **Ownership state**: Only taps newly added by DevEx are recorded in `<data-dir>/package-manager-brew/ownership.json` (normally `~/.local/share/devex/package-manager-brew/ownership.json`), protected by an exclusive file lock (`ownership.json.lock`) and atomic rename writes. Before running `brew tap`, the plugin saves ownership intent to `ownership.json` (dropping it if `brew tap` fails or is cancelled and the tap is absent, rechecked with a bounded listing that ignores the cancellation); once the tap succeeds, it records the tap's live remote from `brew tap-info --json`. An install holds that lock from its tap check until `brew install` finishes, so a DevEx uninstall running at the same time waits before it decides whether to untap a tap the install needs. Pre-existing taps are never recorded.
- **Dry-run and describe**: `dry_run: true` and `describe` report planned `repository` tap actions and `package` actions without invoking Homebrew.
- **Safe uninstall cleanup**: Before calling `brew uninstall`, the plugin probes each package with `brew list --versions` (querying the bare Cask token for tap-qualified Casks) and skips packages already absent on the host. For each DevEx-owned tap referenced by the uninstalled items, the plugin untaps it (`brew untap <name>`, never `--force`) only when:
  1. the tap is not listed in `settings.taps`,
  2. no installed formula or Cask still comes from that tap (checked via `brew list --full-name`), and
  3. the tap's live remote (from `brew tap-info --json`) still matches the recorded remote — falling back to the configured `url` or Homebrew's default `https://github.com/<user>/homebrew-<repo>` when only intent was saved (ignoring trailing `/` and `.git`, and comparing GitHub remotes case-insensitively).
  If the remote changed, DevEx leaves the tap untouched, reports it skipped (`tap remote changed; not DevEx's tap`), and removes it from `ownership.json`. If the remote cannot be read, uninstall fails and keeps both the tap and its ownership record. On success, the tap is removed from `ownership.json`. Taps added by the user outside DevEx are never modified.

## Commands

Run directly through the CLI or `devex plugin run`:

```bash
# Inspect plugin schema
devex plugin schema package-manager-brew

# Check whether a formula or Cask is installed
devex plugin run package-manager-brew is-installed git
devex plugin run package-manager-brew is-installed --cask ghostty

# Install or upgrade directly with flags
devex plugin run package-manager-brew install --cask ghostty
devex plugin run package-manager-brew upgrade --formula ripgrep
```

## Troubleshooting

### Homebrew not found on PATH

Non-interactive shells on macOS and Linux often omit Homebrew from `PATH`. The plugin checks `PATH`, then `/opt/homebrew/bin/brew`, `/usr/local/bin/brew`, and `/home/linuxbrew/.linuxbrew/bin/brew`. When a chosen application needs Homebrew and `brew` is missing, the CLI offers to install Homebrew in a terminal and stops before changing anything without one. You can also run `devex install homebrew`, or install it from https://brew.sh and run `eval "$(<prefix>/bin/brew shellenv)"`. See [Installing Homebrew](../../apps/docs/content/docs/platforms/macos.mdx#installing-homebrew).

### Tap-qualified package rejected

If an item specifies `user/repo/name` without a matching `tap` object, add `tap: { name: user/repo }` to the `brew:` section. Remove the `homebrew-` prefix from the repository name (use `user/repo`, not `user/homebrew-repo`).
