# APT Package Manager Plugin - Usage Guide

The APT (`package-manager-apt`) plugin manages APT packages, deb822 third-party repositories, pinned GPG keyrings, APT preferences pins, debconf preseeds, and batched installations on Debian, Ubuntu, and derivative distributions.

## Table of Contents

- [Overview](#overview)
- [Catalog Item Schema](#catalog-item-schema)
- [Plugin Settings](#plugin-settings)
- [Batching and Package List Freshness](#batching-and-package-list-freshness)
- [Repository Management and Ownership](#repository-management-and-ownership)
- [Commands](#commands)
- [Troubleshooting](#troubleshooting)

## Overview

DevEx communicates with `devex-plugin-package-manager-apt` over the v2 JSON request/response protocol. The CLI forwards each APT application's `apt:` section directly to the plugin along with user settings from `plugins.package-manager-apt`.

Inspect the live schema and plugin info at any time:

```bash
devex plugin schema package-manager-apt
devex-plugin-package-manager-apt --plugin-info
devex-plugin-package-manager-apt --schema
```

## Catalog Item Schema

Every `apt` install option in an application YAML file follows the plugin's `item` schema:

```yaml
name: Cursor
description: AI-powered code editor
category: AI Code Editors
install:
  - provider: apt
    platforms: [debian, ubuntu]
    official: true
    apt:
      packages: [cursor]
      sources:
        - name: cursor
          uri: https://downloads.cursor.com/aptrepo
          suites: [stable]
          components: [main]
          arch: [amd64, arm64] # optional; defaults to host dpkg architecture
          key_url: https://downloads.cursor.com/keys/anysphere.asc
          key_fingerprint: 380FF4BCDC34A4BD92A3565342A1772E62E492D6
          pin:
            origin: downloads.cursor.com
            priority: 1000
      debconf:
        - "cursor cursor/add-cursor-repo boolean false"
```

Field rules:

- `sources[*].name`: required plain file-name token (no `/`, no `..`). Within one app's `sources`, or within `settings.sources`, two entries with the same `name` must be identical: identical duplicates are merged, and different definitions under one name fail that app (or, for settings, the whole request) before any file is written. Writes `/etc/apt/sources.list.d/<name>.sources`, `/etc/apt/keyrings/<name>.gpg`, and (when `pin` is set) `/etc/apt/preferences.d/<name>.pref`.
- `sources[*].uri`: required repository URL (`x-devex-source: repository`).
- `sources[*].suites`: required non-empty list of suites (flat repositories end every suite in `/`, such as `["./"]`, and must leave `components` empty; cannot mix flat and non-flat suites). Suites support the `{codename}` token, which the plugin resolves from `/etc/os-release` (with `/usr/lib/os-release` fallback) using `UBUNTU_CODENAME` first and `VERSION_CODENAME` second, before validation, deduplication, overlap checks, rendering, index verification, and `describe` output. If neither field is set, the source fails with an error naming the file.
- `sources[*].components`: required list of components (e.g. `[main]`) for non-flat suites; must be empty when suites specify a flat repository ending in `/`.
- `sources[*].arch`: optional list of dpkg architectures; when omitted, defaults to the host's `dpkg --print-architecture`.
- `sources[*].key_url`, `key_data`, `key_file`: the signing key. Exactly one of the three is required; see [Keys in the configuration](#keys-in-the-configuration) for the last two.
- `sources[*].key_url`: `https://` signing key URL without userinfo, control characters, or whitespace (`x-devex-source: key`; query strings such as keyserver `op=get&search=...` are accepted).
- `sources[*].key_fingerprint`: required 40-hex-char primary OpenPGP fingerprint, also for `key_data` and `key_file`. Keys (armored or binary, up to 1 MiB) are filtered so only the key matching `key_fingerprint` is written as a binary keyring (`0644`).
- `sources[*].pin`: optional `{ origin, priority }` or `{ package, release, priority }` object written to `/etc/apt/preferences.d/<name>.pref`.
- `debconf`: optional list of `owner question type value` lines applied with `debconf-set-selections` before installation. `type` must be one that `debconf-set-selections` accepts (`string`, `boolean`, `select`, `multiselect`, `note`, `text`, `password`, `title`, or the `seen` flag), and `boolean`/`seen` take exactly `true` or `false`. An invalid line fails that app before any of its sources are written.

### Keys in the configuration

Some vendors publish no address for their key and only ship it inside their package. Put such a key in the configuration:

```yaml
name: Claude Desktop
description: Desktop app for Claude
category: Optional Apps
install:
  - provider: apt
    platforms: [debian, ubuntu]
    official: true
    apt:
      packages: [claude-desktop]
      sources:
        - name: claude-desktop
          uri: https://downloads.claude.ai/claude-desktop/apt/stable
          suites: [stable]
          components: [main]
          key_file: files/keys/claude-desktop.asc
          key_fingerprint: 31DDDE24DDFAB679F42D7BD2BAA929FF1A7ECACE
```

```yaml
name: ChatGPT
description: Desktop app for ChatGPT
category: Optional Apps
install:
  - provider: apt
    platforms: [debian, ubuntu]
    official: true
    apt:
      packages: [chatgpt]
      sources:
        - name: chatgpt # the package adds its own repository unless chatgpt.sources exists
          uri: https://persistent.oaistatic.com/codex-app-prod/linux/deb
          suites: [stable]
          components: [main]
          key_data: |
            -----BEGIN PGP PUBLIC KEY BLOCK-----

            mQINBGpypFUBEACi1Vvzq9pIpA6lj7chbqELuxJtVuzUzxrasa6ZU0yF4yhq7jf8
            # … the rest of the key
            -----END PGP PUBLIC KEY BLOCK-----
          key_fingerprint: 3BFA0E4AE8B8CC16A2D9BA684A3B4A566C4660E4
```

Both complete keys are in [`testdata/keys`](testdata/keys). Get a key from a place you trust, and compare its fingerprint with one the vendor publishes before you pin it: `gpg --show-keys <file>`.

- `key_data` holds the armored public key. Use a YAML block (`|`), so that its lines stay as they are.
- `key_file` names an armored or binary public key file, up to 1 MiB. The path is relative to the configuration that defines the application: the shipped, team or user configuration folder (`~/.config/devex/config`), also for an application of a profile. It must not be absolute or lead outside that folder, not through a link either. DevEx passes the folder to the plugin as `key_file_root`; a value for it in the configuration is ignored.
- A private key is refused, and the error does not show it.
- The key is checked before anything is written. If it is missing, unreadable or has another fingerprint, the item fails.
- When the key changes, the next `install`, `add-repository` or `upgrade` replaces the keyring, but only if DevEx wrote it and nobody changed it since. If the new key has expired, the plugin warns and keeps the old one. Apps that share a source by `name` should use the same key.

## Plugin Settings

Configure persistent plugin defaults under `plugins.package-manager-apt` in `~/.config/devex/config/plugins.yaml`:

```yaml
plugins:
  package-manager-apt:
    lists_max_age: 15m # duration string; "0" always refreshes /var/lib/apt/lists
    get_options:
      - "-o"
      - "Acquire::ForceIPv4=true"
    sources:
      - name: internal-repo
        uri: https://apt.example.com/ubuntu
        suites: ["{codename}"]
        components: [main]
        key_url: https://apt.example.com/archive.gpg
        key_fingerprint: 0123456789ABCDEF0123456789ABCDEF01234567
    yes: true
    fix_broken: false
    purge: false
    autoremove: false
```

- `lists_max_age`: controls how long populated `/var/lib/apt/lists` metadata is reused before running `apt-get update` (default `15m`; `"0"` or `"0s"` forces an update every run). Any source file written or changed always triggers an update regardless of list age.
- `get_options`: validated against a strict allowlist of `-o Key=Value` pairs and forwarded to `apt-get update` and `apt-get install`.
- `sources`: standalone repositories applied on every `install` and `add-repository` call.

## Batching and Package List Freshness

When every APT app in a run can join the combined install (no pre-install hooks, no conflicts with apps in the run, and every in-run dependency already installed), that `install` request is the run's only APT plugin call: the plugin writes the sources, keys and pins, applies the freshness rule once, verifies the indexes and installs, with no `skip_update`. If it fails without results, each app installs on its own.

When the run also has APT apps that must install on their own (including apps whose in-run prerequisites aren't installed yet; they install after their prerequisites succeed), DevEx first sends one `add-repository` preparation call carrying every APT app in the run (batch-eligible and per-app, with or without sources). The plugin merges `settings.sources`, writes effective sources/keys/pins, applies the list freshness rule once, verifies package indexes for DevEx-configured sources, and reports explicit list state (`{"lists":"refreshed"|"fresh"|"skipped"|"failed"}`) in each result's `data` payload.

After a successful preparation, the combined batch and per-app APT installs without `pre_install` hooks send `skip_update: true`. An app with `pre_install` hooks gets its own `apt-get update` (`update: true`, `skip_update: false`) after its hooks and before its install, even if the run already refreshed the lists or they are younger than `lists_max_age`, because a hook may add a repository; hooks do not need to run `apt-get update` themselves. As a safety guard for all callers, `install` and `add-repository` ignore `skip_update: true` (whether sent in the request or configured under `plugins.package-manager-apt`) whenever that call itself creates or updates a source, keyring, or pin file, or a DevEx-configured source has no package index yet, so package lists are never older than a source write.

When `install` receives multiple items in a single request:

1. Sources, keys, and pins from settings and all items are applied idempotently (matching files are left untouched).
2. `apt-get update` runs **at most once** per call, only if `update: true` is set, a source changed, a DevEx-configured source has no downloaded package index, `lists_max_age` is `0`, or the lists are unpopulated or older than `lists_max_age`. A missing package index forces the refresh, so re-running DevEx after a mirror recovers fetches it instead of waiting for the lists to age. Updates exceeding 20 seconds log mirror and `Acquire::ForceIPv4=true` advice.
3. After a refresh in a call that applied sources, the plugin asks apt which package indexes each DevEx-configured source configures: `apt-get indextargets --no-release-info` restricted to that source's `.sources` file and the lists directory, so apt computes the list file names itself. Each suite needs its downloaded `InRelease`/`Release` file, and every configured component needs every non-empty `Packages` index that Release file publishes for a configured architecture (apt may keep it compressed; an architecture the repository doesn't publish is skipped, as is `binary-all` when the Release file's `No-Support-for-Architecture-all` lists `Packages` or its non-empty `Architectures` field omits `all`, unless the source's `arch` lists `all` explicitly, exactly as apt decides). Otherwise only that item fails (`APT has no package index for <uri> <suite> [<component>]; check the repository or your network`), so its package is never installed from the distribution instead. This catches a `Release` file that apt kept while a `Packages` index failed to download (`apt-get update` exits 0 in that case), a component the repository doesn't publish, and a `Packages` index left behind without its `Release` file. Failures for other repositories on the system are tolerated, as `apt-get update` itself tolerates them.
4. `dpkg-query` checks all requested packages in one call; `debconf` preseeds are applied via `debconf-set-selections` for surviving items that need installation, and missing packages are installed in a single `apt-get install -y` invocation.
5. If the combined `apt-get install` fails, the plugin retries each item individually (without re-running `apt-get update`) so one bad package does not block unrelated items.
6. Each item returns its own result and `changes` (`apt-keyring`, `apt-source`, `apt-pin`, `package`).

## Repository Management and Ownership

- **Pre-existing source and keyring protection**: Before creating a repository file, the plugin scans `/etc/apt/sources.list` and `/etc/apt/sources.list.d/*.{list,sources}` (ignoring `Enabled: no` stanzas). If an unmanaged source already configures the same URI, the plugin skips writing the source and keyring rather than creating a conflicting `Signed-By` entry. Pre-existing unmanaged keyrings are left untouched and unowned, but still verified against `key_fingerprint` before writing a source that trusts them. Duplicate DevEx-owned sources sharing the same normalized URI and an overlapping suite under different `name`s fail that item before writing.
- **Ownership state and locking**: Files created by DevEx are recorded per item ID with their SHA-256 hash (and pinned GPG fingerprint for keyrings) in `<data-dir>/package-manager-apt/ownership.json` (normally `~/.local/share/devex/package-manager-apt/ownership.json`), serialized across concurrent runs with an exclusive `flock` on `ownership.json.lock`. Multiple items can share ownership of the same repository file with identical content; differing source definitions or keyring fingerprints under the same `name` fail even when the file on disk is missing or modified. User-edited files (whose on-disk hash differs from the recorded hash) are never overwritten or adopted and are reported with a `skipped` (`modified`) change.
- **Safe removal**: On `uninstall` or `remove-repository`, the plugin deletes a file only when:
  - no other owner remains,
  - the file on disk still matches its recorded SHA-256 hash, and
  - for keyrings, no remaining `.list` (`signed-by=`, including single/double-quoted and comma-separated paths) or `.sources` (`Signed-By:`, including multiple space-separated paths) file references its cleaned path (inline armored PGP key blocks are ignored).
  If removing a `.sources` file fails, its keyring and owner entry are kept untouched so a retry can remove both. Pre-existing or user-modified files are never deleted.

## Commands

Run commands through DevEx:

```bash
# Install applications (automatically batches eligible APT apps)
devex install git gh eza

# Uninstall an application (removes packages and unshared, unchanged DevEx-owned APT files)
devex uninstall --app "GitHub CLI" --force

# Run plugin commands directly
devex plugin run package-manager-apt update
devex plugin run package-manager-apt upgrade
devex plugin run package-manager-apt search ripgrep
devex plugin run package-manager-apt info git
devex plugin run package-manager-apt list --installed
devex plugin run package-manager-apt clean
devex plugin run package-manager-apt autoremove
devex plugin run package-manager-apt validate-repository
```

`add-repository`, `remove-repository`, and `validate-repository` accept structured v2 items carrying `sources` (and/or `settings.sources`), sharing the same validation, deb822 rendering, key pinning, index verification, and ownership logic as `install` and `uninstall`. `add-repository` validates each item's `sources` and `debconf` lines before writing any file for that item, and also accepts requests with no sources at all (applying the normal list freshness rule once and returning `{"lists":"refreshed"|"fresh"|"skipped"|"failed"}` in result `data`).

## Troubleshooting

### Slow `apt-get update`

If `apt-get update` stalls on IPv6 mirrors, force IPv4 in `~/.config/devex/config/plugins.yaml`:

```yaml
plugins:
  package-manager-apt:
    get_options:
      - "-o"
      - "Acquire::ForceIPv4=true"
```

### Conflicting `Signed-By` errors

If a host already has an unmanaged `.list` or `.sources` file for the same repository URI, `package-manager-apt` skips writing a duplicate source file automatically. Inspect existing sources with:

```bash
cat /etc/apt/sources.list
ls -la /etc/apt/sources.list.d/
```

### No trusted CA certificates

`package-manager-apt` downloads each source's `key_url` over HTTPS and checks the server against the host's CA certificates. If the host has none (the `ca-certificates` package is missing or its bundle is empty), the plugin stops before it writes any source, key, or pin, with:

```text
cannot download APT repository keys: no trusted CA certificates on this host; install them with 'sudo apt-get install ca-certificates' and retry
```

Install `ca-certificates`, then run the command again. If the host has CA certificates but does not trust a key server's certificate, the key download fails with the TLS error and the same `ca-certificates` hint.

### Force a package list refresh

Set `lists_max_age: "0"` in `plugins.package-manager-apt` or run `devex plugin run package-manager-apt update`.
