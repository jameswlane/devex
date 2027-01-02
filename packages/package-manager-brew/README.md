# DevEx Homebrew Package Manager Plugin

[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![Homebrew](https://img.shields.io/badge/Homebrew-Package%20Manager-FBB040?logo=homebrew)](https://brew.sh/)

Homebrew package manager plugin for DevEx. Manages Homebrew formulae, Casks, third-party taps, tap ownership, and plugin-wide Homebrew settings on macOS and Linux.

## Features

- **Formula and Cask selection**: Typed `cask: true` and `formula: true` item fields select `--cask` or `--formula` consistently across install, status checks, upgrades, and uninstall.
- **Explicit tap management**: Declares third-party taps in `tap` (per item) or `taps` (plugin-wide), taps each missing tap once per call with `NONINTERACTIVE=1`, and rejects tap-qualified packages (`user/repo/name`) without a matching `tap` so every tap is visible to DevEx organization policy.
- **Tap ownership tracking**: Saves tap intent in `<data-dir>/package-manager-brew/ownership.json` before `brew tap` runs (dropping it if the tap fails or is cancelled and is absent) and records the tap's live remote from `brew tap-info --json` (serialized with an exclusive lock, held across each install so a concurrent uninstall cannot untap a tap the install needs, and atomic writes). Pre-existing taps are never recorded or removed; on uninstall, DevEx-owned taps are untapped (without `--force`) only when not listed in `settings.taps`, no installed formula or Cask still comes from them, and the tap's live remote still matches what DevEx recorded (if the remote changed, the tap is left alone, skipped, and forgotten; if the remote cannot be read, uninstall fails and keeps both the tap and its record).
- **Plugin-wide settings**: Configure default `taps`, `analytics: false` (`HOMEBREW_NO_ANALYTICS=1`, never global `brew analytics off`), `no_auto_update: true` (`HOMEBREW_NO_AUTO_UPDATE=1`), and allowlisted `cask_options` (`HOMEBREW_CASK_OPTS`).
- **User-scoped execution**: Runs Homebrew as the invoking user (never as root), switching back to `SUDO_USER` when DevEx itself is elevated.

## Configuration

This plugin owns both its `item` schema (used under `brew:` in catalog YAML) and its `settings` schema (used under `plugins.package-manager-brew` in `~/.config/devex/config/plugins.yaml`). Inspect the live JSON Schema with:

```bash
devex plugin schema package-manager-brew
# or directly from the binary:
./devex-plugin-package-manager-brew --schema
```

### Catalog `brew:` section (`item` schema)

Formulae need only `packages`:

```yaml
install:
  - provider: brew
    platforms: [macos]
    brew:
      packages: [git]
```

Casks set `cask: true` (use `formula: true` to disambiguate a formula that shares a name with a Cask):

```yaml
install:
  - provider: brew
    platforms: [macos]
    brew:
      packages: [ghostty]
      cask: true
```

Third-party taps declare `tap` (`name` in `user/repo` form with `homebrew-` stripped, optional `https://` `url`). Any tap-qualified package (`user/repo/name`) must declare a matching `tap`:

```yaml
install:
  - provider: brew
    platforms: [macos]
    brew:
      packages: [stablyai/orca/orca]
      cask: true
      tap:
        name: stablyai/orca
        # url: https://github.com/stablyai/homebrew-orca.git # optional https:// custom URL
```

Uninstall uses `packages` and the item's `cask`/`formula` selector directly; `options` accepts no unknown keys and no `uninstall_command` is needed.

### Plugin settings (`settings` schema)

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
      - "--require-sha"
```

- `taps`: added before the first install on every `install` and `ensure-installed` call, and preserved on item uninstall.
- `analytics`: when `false`, runs Homebrew with `HOMEBREW_NO_ANALYTICS=1` (never modifies global Homebrew analytics config).
- `no_auto_update`: when `true`, runs Homebrew with `HOMEBREW_NO_AUTO_UPDATE=1`.
- `cask_options`: forwarded via `HOMEBREW_CASK_OPTS` on every operation that can act on Casks (`install`, `ensure-installed` installs, `uninstall`, and `upgrade` for any selector except `--formula`); each entry is validated against an allowlist of Homebrew directory flags (`--appdir=`, `--fontdir=`, and the other `--<x>dir=PATH` options), `--language=LANGS`, `--require-sha`, `--no-binaries`, and `--binaries`.

`tap.name` and `taps[*].name` are annotated `x-devex-source: tap`, and `tap.url` and `taps[*].url` are annotated `x-devex-source: url`, so organization `sources` policy can allow or block a tap by name or URL, in a catalog item or in `plugins.package-manager-brew.taps`. The item schema also declares `x-devex-operand-sources` (`tap`) for `install`, `ensure-installed`, and `upgrade`, so `user/repo/formula` operands have their `user/repo` tap checked against `sources` policy while bare names are skipped.

**Homebrew tap trust:** `taps` only adds the tap repositories (`brew tap`); DevEx never trusts a whole tap for you. Under Homebrew's [tap trust](https://github.com/Homebrew/brew/blob/main/docs/Tap-Trust.md) model, untrusted taps are ignored when referenced by short name. Catalog and custom apps from a third-party tap should name the package tap-qualified (`user/tap/package`) with a matching item `tap`, which is what trusts that package on install. To use short names from a tap you trust, run `brew trust <user>/<tap>` yourself.

## Commands

| Command | Native call |
| --- | --- |
| `install` | `brew tap` (once when needed) + `brew tap NAME [URL]` + `brew install [--cask\|--formula] PACKAGE...` |
| `ensure-installed` | `brew list --versions`, then `install` for missing items (ensuring `settings.taps`) |
| `uninstall` | `brew list --versions` (skip absent packages) + `brew uninstall [--cask\|--formula] PACKAGE...`, then `brew untap NAME` for unused DevEx-owned item taps |
| `is-installed` | `brew list --versions --formula\|--cask PACKAGE`, one package at a time (queries the bare Cask token for tap-qualified Casks; reports the installed version on single-package items) |
| `update` | `brew update` (fails with `--offline`; dry runs still plan) |
| `upgrade` | `brew upgrade [--cask\|--formula] [PACKAGE...]` |
| `search` / `list` | `brew search TERM` / `brew list` |
| `item-from-operand` | Convert a `devex add --custom` package operand into a `brew:` catalog item (validating and adding `tap: {name: user/repo}` for `user/repo/formula`). Because `brew` runs on both Linux and macOS, `devex add --custom` consults this command on both OSes; on Windows, `devex add --custom` applies the declarative `item_from_operand` rules from `metadata.yaml` (served under `supports.item_from_operand` in the registry), which still add `tap: {name: user/repo}` for `user/repo/formula` and reject `homebrew-`-prefixed, `..`, `@` and `+` taps and any other slash-containing operand the plugin refuses |
| `describe` / `schema` | Plan repository/package actions without running Homebrew; emit item and settings JSON Schemas |

## Identity and executable discovery

Homebrew refuses to run as root, so every operation runs as the invoking user. When DevEx itself runs under `sudo`, the plugin switches back to `SUDO_USER`; without one it stops with an authorization error.

The plugin looks for `brew` on `PATH`, then in `/opt/homebrew/bin/brew` (Apple Silicon), `/usr/local/bin/brew` (Intel macOS), and `/home/linuxbrew/.linuxbrew/bin/brew` (Linux). If none exists, it fails with ``homebrew is not installed: brew was not found on PATH or in /opt/homebrew/bin/brew, /usr/local/bin/brew, /home/linuxbrew/.linuxbrew/bin/brew. Install it with 'devex install homebrew', or as https://brew.sh describes, then add it to your shell with `eval "$(<prefix>/bin/brew shellenv)"` `` (using the host's prefix).

Through the CLI, DevEx offers Homebrew as its own item when a chosen application needs it and `brew` is missing, asks before installing it in a terminal, and stops without changing anything when there is no terminal. See [Installing Homebrew](../../apps/docs/content/docs/platforms/macos.mdx#installing-homebrew).

During interactive `devex install` and `devex setup` runs on macOS, the CLI pauses its full-screen progress screen for each Homebrew install transaction, prints `Installing with Homebrew. If prompted, enter your password or press Ctrl+C to cancel.`, and streams Homebrew's output directly to the terminal so Cask `sudo` prompts receive input cleanly and `Ctrl+C` cancels the install. The progress screen resumes when Homebrew finishes.

## Testing

```bash
go test ./...
golangci-lint run ./...
```

See [USAGE.md](./USAGE.md) for detailed configuration rules, tap ownership semantics, and troubleshooting.

## Platform Support

- **macOS**: 13+ (Apple Silicon and Intel)
- **Linux**: Homebrew on Linux (`amd64` and `arm64`)

## License

Licensed under the [Apache-2.0 License](../../LICENSE).

## DevEx package queries

Read-only package queries include `repository-status`, which runs `brew info --json=v2` with `HOMEBREW_NO_AUTO_UPDATE=1` (and honors `analytics: false` with `HOMEBREW_NO_ANALYTICS=1`), passing `--cask` or `--formula` when set and checking only the installed formula or Cask when a bare name matches both. It reads the `tap` field and accepts `homebrew/core`, `homebrew/cask`, and any tap declared in the item's `tap` or in `settings.taps`. When a declared tap also sets `url`, it verifies the tap's live remote via `brew tap-info --json` against that URL and reports a mismatch as a third-party tap. A package with no tap (such as a local formula) or not in an installed tap is reported as not in an installed tap, not as a failure. Any other failure returns Homebrew's own message.
